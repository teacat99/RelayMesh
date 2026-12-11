package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// 专用升级器（updater）的作业参数与认领协议（#338 / M5 切片 B）。
//
// Linux 的升级进程靠 systemd-run 的命令行拿到全部参数；没有 systemd-run 的系统（Windows 的任务计划程序、
// macOS 的 launchd、OpenWrt 的 procd）只能启动一个「没有参数可传」的单元，所以参数放在作业单里：
// Agent 在交接前把执行所需的一切（暂存的新程序、数据目录、各映像与任务名）补写进 job.json 的 updater 小节，
// 然后让服务管理器启动升级器（relaymesh-agent updater run --data-dir D）。
//
// 认领协议——触发命令成功并不等于升级器真的起来了：
//  1. 升级器启动后第一件事是在升级目录里原子创建 claim.json（标识 + 自己的进程号 + 开机标识）；
//  2. 交接方（Agent）等看到属于这次作业的认领文件才算交接成功；等不到就撤销（删作业、删任务），旧程序一个字节没动；
//  3. 认领者死了（进程没了、或主机重启过）才允许别的升级器接手同一份作业（开机补跑）；认领者活着就拒绝。
//
// 作业单里的路径都由 Agent 按它自己的安装位置算好；升级器以 SYSTEM 或其他环境变量运行，不去重新「发现」。
// 因为升级器会据此做有特权的动作（停任务、替换程序），所以这里的校验宁严勿松。

const upgradeClaimFile = "claim.json"

// UpdaterSpec 是交给升级器的执行参数。
type UpdaterSpec struct {
	// Staged 是 Agent 已下载、校验好的新程序，必须在升级目录里。
	Staged string `json:"staged"`
	// RemoveSource 为真时升级结束后删除 Staged（它只是暂存文件）。
	RemoveSource bool `json:"remove_source,omitempty"`
	// DataDir 是 Agent 的数据目录（事务日志、上线标记、升级结果都在这里）。
	DataDir string `json:"data_dir"`
	// User 表示用户级安装（只影响提示文字与默认值，路径与任务名都以下面显式给出的为准）。
	User bool `json:"user,omitempty"`
	// Win 只有 Windows 的升级器用。
	Win *WinUpdaterSpec `json:"win,omitempty"`
	// Posix 只有 macOS（launchd）与 OpenWrt（procd）的升级器用；与 Win 互斥。
	Posix *PosixUpdaterSpec `json:"posix,omitempty"`
}

// 升级器的服务管理器标识（与 internal/agent/cli 里的 launchd / procd 一致）。
const (
	PosixManagerLaunchd = "launchd"
	PosixManagerProcd   = "procd"
	// PosixManagerUserland 是用户态看护（没有 systemd 的 Linux，#359）：升级器由看护按请求文件拉起，没有「单元」，
	// JobFile 记的是交接时写下的请求文件。
	PosixManagerUserland = "userland"
)

// PosixUserlandRequestBase 是用户态看护的升级器请求文件的文件名（状态目录里的 agent.updater-request）：
// 与 internal/agent/supervise 里 Ref.RequestPath 的文件名一致，internal/agent/cli 有测试把两处钉在一起
// （这个包不依赖 supervise，所以不能直接引用）。
const PosixUserlandRequestBase = "agent.updater-request"

// posixProcdInitDir 是 OpenWrt 上 init 脚本所在的目录；升级器的一次性服务脚本只允许放在这里。
const posixProcdInitDir = "/etc/init.d"

// PosixUpdaterSpec 是 launchd / procd 升级器要的一次性单元信息：升级结束时据此收拾自己的单元文件，
// 交接失败时据此撤销。升级本身的执行参数（暂存程序、数据目录、用户级与否）在 UpdaterSpec 的公共字段里。
type PosixUpdaterSpec struct {
	// Manager 是服务管理器：launchd 或 procd。
	Manager string `json:"manager"`
	// Job 是一次性单元的名字：launchd 的标签，procd 的服务名（也是 init 脚本的文件名）。
	Job string `json:"job"`
	// JobFile 是交接时写下的单元文件：launchd 是升级目录里的 <标签>.plist，procd 是 /etc/init.d/<服务名>。
	JobFile string `json:"job_file"`
}

// WinUpdaterSpec 是 Windows 升级器要的路径与任务名。
type WinUpdaterSpec struct {
	// AgentImage 是计划任务实际运行的无窗口版 <名>w.exe：被替换的程序，也是事务日志里的 BinPath。
	AgentImage string `json:"agent_image"`
	// ConsoleImage 是控制台版 <名>.exe（手动命令行用）；与 AgentImage 同目录。
	ConsoleImage string `json:"console_image"`
	// AgentTask 是 Agent 的计划任务。
	AgentTask string `json:"agent_task"`
	// UpdaterTask 是升级器自己的计划任务（交接时现建）：升级器结束时删除它。
	UpdaterTask string `json:"updater_task"`
	// UpdaterImage 是升级器运行的映像（交接时复制的旧程序），结束时改名挪开。
	UpdaterImage string `json:"updater_image"`
}

var updaterTaskNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// samePathFold 比较两个路径：Windows 上不区分大小写。
func samePathFold(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (s UpdaterSpec) validate() error {
	if !filepath.IsAbs(s.DataDir) {
		return errors.New("升级器参数：数据目录必须是绝对路径")
	}
	// 数据目录是绝对路径时，「直接放在升级目录里」就蕴含了暂存文件的路径也是绝对的。
	if !samePathFold(filepath.Dir(s.Staged), UpgradeDir(s.DataDir)) {
		return errors.New("升级器参数：暂存的新程序必须直接放在数据目录的升级目录里")
	}
	if s.Win != nil && s.Posix != nil {
		return errors.New("升级器参数：Windows 与 launchd / procd 的参数不能同时给出")
	}
	if s.Posix != nil {
		return s.Posix.validate(s.DataDir)
	}
	if s.Win == nil {
		return nil
	}
	w := s.Win
	for name, p := range map[string]string{
		"AgentImage": w.AgentImage, "ConsoleImage": w.ConsoleImage, "UpdaterImage": w.UpdaterImage,
	} {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("升级器参数：%s 必须是绝对路径", name)
		}
	}
	dir := filepath.Dir(w.AgentImage)
	for name, p := range map[string]string{
		"ConsoleImage": w.ConsoleImage, "UpdaterImage": w.UpdaterImage,
	} {
		if !samePathFold(filepath.Dir(p), dir) {
			return fmt.Errorf("升级器参数：%s 必须与 AgentImage 在同一个目录", name)
		}
	}
	// 几个映像必须互不相同：否则「换上新程序」可能覆盖到升级器自己。
	imgs := []string{w.AgentImage, w.ConsoleImage, w.UpdaterImage}
	for i := range imgs {
		for j := i + 1; j < len(imgs); j++ {
			if samePathFold(imgs[i], imgs[j]) {
				return errors.New("升级器参数：各个映像的路径必须互不相同")
			}
		}
	}
	for name, task := range map[string]string{"AgentTask": w.AgentTask, "UpdaterTask": w.UpdaterTask} {
		if !updaterTaskNameRe.MatchString(task) {
			return fmt.Errorf("升级器参数：%s 的任务名不合规", name)
		}
	}
	if w.AgentTask == w.UpdaterTask {
		return errors.New("升级器参数：升级器的任务不能与 Agent 的任务同名")
	}
	return nil
}

func (p PosixUpdaterSpec) validate(dataDir string) error {
	if !updaterTaskNameRe.MatchString(p.Job) {
		return errors.New("升级器参数：一次性单元的名字不合规")
	}
	// 单元文件是不是绝对路径不用单独查：下面按管理器要求它就在固定的绝对目录里（升级目录或 /etc/init.d），相对路径不可能满足。
	switch p.Manager {
	case PosixManagerLaunchd:
		// plist 写在升级目录里，不在 launchd 的自动加载目录：重启之后这个任务不会再被加载。
		if !samePathFold(filepath.Dir(p.JobFile), UpgradeDir(dataDir)) || filepath.Base(p.JobFile) != p.Job+".plist" {
			return errors.New("升级器参数：launchd 的单元文件必须是升级目录里的 <标签>.plist")
		}
	case PosixManagerProcd:
		if filepath.Dir(p.JobFile) != posixProcdInitDir || filepath.Base(p.JobFile) != p.Job {
			return errors.New("升级器参数：procd 的单元文件必须是 /etc/init.d/<服务名>")
		}
	case PosixManagerUserland:
		// 请求文件在看护的状态目录里（目录由 Agent 按自己的安装位置算好），这里只能核对它是绝对路径、文件名是约定的那个。
		if !filepath.IsAbs(p.JobFile) || filepath.Base(p.JobFile) != PosixUserlandRequestBase {
			return errors.New("升级器参数：用户态看护的请求文件必须是状态目录里的 " + PosixUserlandRequestBase)
		}
	default:
		return errors.New("升级器参数：不认识的服务管理器")
	}
	return nil
}

// AttachUpdaterSpec 把升级器的执行参数补写进已有的作业单（读改写；不动进度队列，不动已有的票据与截止时间）。
// 作业单不存在 / 已过期 / 参数不合规时返回错误，作业单保持原样。
func AttachUpdaterSpec(stageDir string, spec UpdaterSpec, now time.Time) error {
	if err := spec.validate(); err != nil {
		return err
	}
	j, ok := ReadUpgradeJob(stageDir, now)
	if !ok {
		return errors.New("没有有效的升级作业单，无法补写升级器参数")
	}
	j.Updater = &spec // 作业单的其余字段读出来时已经校验过，参数在上面校验过
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return writeFileAtomic(UpgradeJobPath(stageDir), append(data, '\n'), 0o600)
}

// ---------- 认领 ----------

// UpgradeClaim 是升级器对一份作业的认领。
type UpgradeClaim struct {
	ID     string `json:"id"`
	PID    int    `json:"pid"`
	BootID string `json:"boot_id,omitempty"`
	At     int64  `json:"at"`
}

// ErrUpgradeClaimed 表示作业已被另一个仍然活着的升级器认领。
var ErrUpgradeClaimed = errors.New("升级作业已被另一个仍在运行的升级器认领")

// UpgradeClaimPath 是认领文件的路径。
func UpgradeClaimPath(stageDir string) string { return filepath.Join(stageDir, upgradeClaimFile) }

// ReadUpgradeClaim 读取认领文件；没有或读不懂时返回 false。
func ReadUpgradeClaim(stageDir string) (UpgradeClaim, bool) {
	data, err := os.ReadFile(UpgradeClaimPath(stageDir))
	if err != nil || len(data) > 4<<10 {
		return UpgradeClaim{}, false
	}
	var c UpgradeClaim
	if json.Unmarshal(data, &c) != nil || c.ID == "" || c.PID <= 0 {
		return UpgradeClaim{}, false
	}
	return c, true
}

// claimOwnerGone 判断认领者是否已经不在了：主机重启过，或进程不存在。
func claimOwnerGone(c UpgradeClaim, env TxnEnv) bool {
	if cur := env.bootID(); cur != "" && c.BootID != "" && cur != c.BootID {
		return true
	}
	return !env.pidAlive(c.PID)
}

// ClaimUpgradeJob 为本进程认领作业 jobID：
//   - 没有认领文件：原子创建（O_EXCL），先到先得；
//   - 已有认领文件且认领者就是本进程：幂等地成功；
//   - 认领者还活着：ErrUpgradeClaimed；
//   - 认领者已经不在（进程没了、主机重启过）或文件损坏：覆盖，由本进程接手。
func ClaimUpgradeJob(stageDir, jobID string, env TxnEnv) (UpgradeClaim, error) {
	if stageDir == "" || jobID == "" {
		return UpgradeClaim{}, errors.New("认领需要升级目录与作业标识")
	}
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return UpgradeClaim{}, err
	}
	me := UpgradeClaim{ID: jobID, PID: os.Getpid(), BootID: env.bootID(), At: env.now().Unix()}
	data, err := json.Marshal(me)
	if err != nil {
		return UpgradeClaim{}, err
	}
	data = append(data, '\n')
	path := UpgradeClaimPath(stageDir)

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, werr := f.Write(data)
		if werr == nil {
			werr = f.Sync()
		}
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			_ = os.Remove(path)
			return UpgradeClaim{}, werr
		}
		return me, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return UpgradeClaim{}, err
	}

	if cur, ok := ReadUpgradeClaim(stageDir); ok {
		if cur.ID == jobID && cur.PID == me.PID && cur.BootID == me.BootID {
			return cur, nil
		}
		if !claimOwnerGone(cur, env) {
			return UpgradeClaim{}, ErrUpgradeClaimed
		}
	}
	// 认领者已经不在，或文件读不懂：整体替换。
	if err := writeFileAtomic(path, data, 0o600); err != nil {
		return UpgradeClaim{}, err
	}
	return me, nil
}

// UpgradeClaimHeld 报告升级目录里是否有一份认领者仍然活着的认领：有就说明已经有一个升级器在干活，
// 交接方不能再起第二个（会互相覆盖事务日志与程序文件）。认领者已经不在的认领不算。
func UpgradeClaimHeld(stageDir string, env TxnEnv) (UpgradeClaim, bool) {
	c, ok := ReadUpgradeClaim(stageDir)
	if !ok || claimOwnerGone(c, env) {
		return UpgradeClaim{}, false
	}
	return c, true
}

// WaitUpgradeClaim 交接方等升级器认领作业 jobID，最多等 timeout；等到返回 true。
// now / sleep 供测试注入（零值用真实的）。
func WaitUpgradeClaim(stageDir, jobID string, timeout, poll time.Duration, now func() time.Time, sleep func(time.Duration)) bool {
	if now == nil {
		now = time.Now
	}
	if sleep == nil {
		sleep = time.Sleep
	}
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	deadline := now().Add(timeout)
	for {
		if c, ok := ReadUpgradeClaim(stageDir); ok && c.ID == jobID {
			return true
		}
		if !now().Before(deadline) {
			return false
		}
		sleep(poll)
	}
}

// RemoveUpgradeClaim 删除认领文件。
func RemoveUpgradeClaim(stageDir string) {
	if stageDir != "" {
		_ = os.Remove(UpgradeClaimPath(stageDir))
	}
}
