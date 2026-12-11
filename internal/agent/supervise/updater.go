package supervise

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"
)

// 看护拉起升级器的通道（#359 第一期）。
//
// 背景：launchd / procd / 任务计划程序都能「在 Agent 之外另起一个一次性进程」来做升级（升级要替换 Agent 的程序、重启 Agent、
// 新版本起不来时还原，这些事不能由被替换的 Agent 自己来做）。用户态看护（没有 systemd 的 Linux，比如 Android 上的 proot）
// 没有这个能力：Agent 是看护的子进程，看护又不认识升级器，所以 Web 升级一直被拒绝（#347）。
//
// 做法：Agent 与看护之间走一条很窄的通道，升级器成为看护的「侧子进程」——
//   - Agent 把请求写进状态目录里的请求文件，再给看护发 SIGUSR2；看护校验请求（普通文件、本用户所有、别人不可写、
//     格式与时间都对得上）之后，按自己手里的清单推出升级器命令行并拉起它；
//   - 升级器自成进程组，不受 Agent 重启的牵连（Agent 被重启时只结束 Agent 自己的进程组）；看护不为它退避、不重拉；
//   - 升级器异常结束而事务没收尾时补跑一次；看护启动时若发现没收尾的事务也拉起一次（与 Agent 自己的启动恢复并行，
//     二者用的是同一套事务恢复逻辑，结论一致）；
//   - 能力用状态文件里的 Caps 亮出来：旧看护认不得 SIGUSR2（默认动作是退出进程），所以 Agent 在发信号之前必须确认看护亮了
//     CapUpdater，并且看护确实是自己的父进程。
//
// 看护对升级器一无所知：命令行怎么推、事务有没有没收尾，都由上层经 UpdaterHooks 提供；Hooks 为 nil 时整条通道关闭
// （SIGUSR2 被忽略，不亮能力，不给子进程设环境变量），与引入这条通道之前的行为一致。

const (
	// CapUpdater 是状态文件 Caps 里的一项：这个看护认得升级器请求，会按请求拉起升级器。
	CapUpdater = "updater-v1"

	// EnvStateDir 与 EnvName 由看护写进子进程的环境，让 Agent 知道自己是哪个看护实例的子进程（只在通道启用时才写）。
	EnvStateDir = "RELAYMESH_SUPERVISE_STATE_DIR"
	EnvName     = "RELAYMESH_SUPERVISE_NAME"

	updaterRequestProto   = 1
	updaterRequestMaxAge  = 2 * time.Minute  // 请求文件里的时间比现在早这么多就当作过期（旧请求不会被后来的信号重放）
	updaterRequestMaxSkew = 30 * time.Second // 请求文件里的时间比现在晚这么多就当作不可信（时钟被调过）
	updaterRequestMaxSize = 1024

	defaultUpdaterGrace      = 10 * time.Second
	defaultUpdaterMaxRuntime = 15 * time.Minute
)

// UpdaterHooks 把「怎么拉起升级器」交给上层；nil 表示不启用升级器通道。
type UpdaterHooks struct {
	// Argv 按清单推出升级器的完整命令行（第一项是程序）；ok=false 表示这份清单不支持（比如会话守护的清单）：
	// 这种看护不亮能力，也不接受请求。命令行只能从清单推出，不能另加清单字段：旧版本读清单时不认识的字段会报错，会让回滚后的旧程序读不了新清单。
	Argv func(m Manifest) (argv []string, ok bool)
	// Pending 报告数据目录里有没有没收尾的升级事务；nil 表示不做补跑。
	Pending func(dataDir string) bool
	// Grace 是停止看护时等升级器自己结束的上限（零值取 10 秒）；到点先 SIGTERM 它所在的进程组，再等 StopTimeout 后 SIGKILL。
	Grace time.Duration
	// MaxRuntime 是一次升级器最长能跑多久（零值取 15 分钟），超过就结束它：卡死的升级器不能一直挡着后面的请求。
	MaxRuntime time.Duration
}

func (h *UpdaterHooks) grace() time.Duration {
	if h != nil && h.Grace > 0 {
		return h.Grace
	}
	return defaultUpdaterGrace
}

func (h *UpdaterHooks) maxRuntime() time.Duration {
	if h != nil && h.MaxRuntime > 0 {
		return h.MaxRuntime
	}
	return defaultUpdaterMaxRuntime
}

// UpdaterRequest 是请求文件的内容。
type UpdaterRequest struct {
	V   int    `json:"v"`
	Job string `json:"job"`          // 作业标识（Agent 写在作业单里的那个）
	At  int64  `json:"at,omitempty"` // 写请求的时刻（Unix 秒）
}

var updaterJobRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ParseUpdaterRequest 解析并校验请求文件的内容：大小、格式、版本、作业标识，以及时间要落在 [now-2 分钟, now+30 秒] 内。
func ParseUpdaterRequest(data []byte, now time.Time) (UpdaterRequest, error) {
	var r UpdaterRequest
	if len(data) == 0 || len(data) > updaterRequestMaxSize {
		return r, fmt.Errorf("请求文件大小不对（%d 字节）", len(data))
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return UpdaterRequest{}, fmt.Errorf("请求文件不是有效的 JSON：%w", err)
	}
	if r.V != updaterRequestProto {
		return UpdaterRequest{}, fmt.Errorf("请求文件的版本 %d 不认识", r.V)
	}
	if !updaterJobRE.MatchString(r.Job) {
		return UpdaterRequest{}, fmt.Errorf("请求里的作业标识 %q 不合法", r.Job)
	}
	at := time.Unix(r.At, 0)
	switch {
	case r.At <= 0:
		return UpdaterRequest{}, errors.New("请求里没有写请求时间")
	case now.Sub(at) > updaterRequestMaxAge:
		return UpdaterRequest{}, fmt.Errorf("请求已经过期（写于 %s 前）", FormatDuration(now.Sub(at)))
	case at.Sub(now) > updaterRequestMaxSkew:
		return UpdaterRequest{}, errors.New("请求的时间在未来，不可信")
	}
	return r, nil
}

// WriteUpdaterRequest 把请求原子地写进 ref 的请求文件（权限 0600）。
func WriteUpdaterRequest(ref Ref, job string, now time.Time) error {
	if !updaterJobRE.MatchString(job) {
		return fmt.Errorf("作业标识 %q 不合法", job)
	}
	data, err := json.Marshal(UpdaterRequest{V: updaterRequestProto, Job: job, At: now.Unix()})
	if err != nil {
		return err
	}
	return writeFileAtomic(ref.RequestPath(), append(data, '\n'), 0o600)
}

// RemoveUpdaterRequest 删掉请求文件（撤销一次没有被接走的请求）。
func RemoveUpdaterRequest(ref Ref) { _ = os.Remove(ref.RequestPath()) }

// RefFromEnv 从环境里还原「我是哪个看护实例的子进程」；看护没有启用升级器通道时环境里没有这两项，返回 false。
func RefFromEnv(getenv func(string) string) (Ref, bool) {
	ref := Ref{Name: getenv(EnvName), StateDir: getenv(EnvStateDir)}
	if ref.Name == "" || ref.StateDir == "" || ref.Validate() != nil {
		return Ref{}, false
	}
	return ref, true
}

// HasCap 报告状态里有没有亮出某项能力。
func (s State) HasCap(c string) bool {
	for _, x := range s.Caps {
		if x == c {
			return true
		}
	}
	return false
}

// 升级器侧子进程的记录文件：与子进程记录同一个格式，看护被 kill -9 之后下一个看护靠它清掉孤儿升级器。
func readUpdater(ref Ref) (childRecord, bool) {
	data, err := os.ReadFile(ref.UpdaterPath())
	if err != nil {
		return childRecord{}, false
	}
	var c childRecord
	if json.Unmarshal(data, &c) != nil || c.PID <= 0 {
		return childRecord{}, false
	}
	return c, true
}

func writeUpdater(ref Ref, c childRecord) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeFileAtomic(ref.UpdaterPath(), append(data, '\n'), 0o600)
}

func removeUpdater(ref Ref) { _ = os.Remove(ref.UpdaterPath()) }
