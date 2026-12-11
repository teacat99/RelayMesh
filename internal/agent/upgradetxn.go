package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 升级事务：让一次「换程序 → 重启 → 等新版本上线」无论在哪一步被断电、关机、重启或崩溃打断，
// 下次启动之后都落到两个确定的状态之一——「新版本已确认」或「回到旧版本」——而不是停在半截。
//
// 「换文件」本身是原子的（见 fsync.go），「换进程」在所有平台上都不是：旧进程停、新进程起之间总有一个窗口，
// 而负责盯着这个窗口的升级进程（relaymesh-agent upgrade --auto-rollback）自己也可能死在窗口里。
// 所以可靠性不能靠「原子」，要靠一份事务日志：
//
//	<数据目录>/upgrade/txn.json    事务日志。升级进程每前进一步就先落盘（写临时文件 → fsync → 改名 → fsync 目录），再做下一步；
//	                               Agent 每次启动都读它，发现没有人负责的未完成事务就接手收尾（见 TxnRecovery）。
//
// 状态与转移（箭头旁是触发的动作）：
//
//	prepared ──备份旧程序──▶ backed_up ──换上新程序──▶ swapped ──重启服务──▶ restarted ──新版本上线──▶ confirmed（终态）
//	    │                       │                          └────────────┬──────────┘
//	    └──放弃（关机 / 信号）──▶ interrupted（终态）            没等到上线 / 无法重启
//	                                                                      ▼
//	                                              rolling_back ──还原并确认旧版本回来──▶ rolled_back（终态）
//	                                                      └─ 还原不了 ─▶ failed（终态，需要人工处理）
//
// 不变量：
//   - 日志里的状态永远不超前于磁盘上的事实：先完成动作（并 fsync），再记「已完成」；所以恢复时「日志说已换」一定已换，
//     「日志说备份好了」一定有一份完整的备份。唯一的不确定是「动作做了一半、日志还没来得及记」——恢复靠比对程序与备份的
//     SHA-256 来分辨，而不是相信日志；
//   - 终态之前，每个事务都有且只有一个「负责人」：升级进程（OwnerPID）。负责人还活着、事务也还在前进，别人不插手；
//     负责人死了（进程没了、或主机重启过）、或者事务停滞超过截止时间的跨度（日志的 Rev 一直没变，哪怕进程还在也是卡死了），
//     Agent 才接手。停滞用单调时钟计，不受刚开机时时钟校准的影响；
//   - 接手收尾的方向永远是「回到已知良好的状态」：旧版本在运行就把磁盘上的程序还原成旧版本；新版本在运行就先等它自己连上 Hub，
//     等不到再还原并让服务管理器重新拉起旧版本。从不「继续向前」去赌一个没被确认过的新版本；
//   - 诚实的边界：Agent 的恢复由「正在运行的程序」执行。新程序若连进程都起不来，Agent 恢复无从谈起——这一类由替换之前的
//     握手预演（M3）挡住大部分；剩下的，Windows 上由升级器任务的开机触发补上（升级器重新跑一遍恢复，见 cli 的
//     winUpdaterDriver.Rerun，#343 F4），其余平台（launchd / procd / Linux 的升级进程）目前仍没有这一层兜底。

// 事务状态。
const (
	TxnPrepared    = "prepared"     // 事务已建立，已安装的程序没有被改动
	TxnBackedUp    = "backed_up"    // 旧程序已备份（并落盘），已安装的程序仍然没有被改动
	TxnSwapped     = "swapped"      // 已安装的程序换成了新版本，服务还没有重启
	TxnRestarted   = "restarted"    // 已让服务管理器重启服务，等新版本连上 Hub
	TxnRollingBack = "rolling_back" // 已决定还原旧版本，正在还原
	TxnConfirmed   = "confirmed"    // 终态：新版本已连上 Hub
	TxnRolledBack  = "rolled_back"  // 终态：已还原为旧版本
	TxnInterrupted = "interrupted"  // 终态：在替换之前就被放弃，已安装的程序没有被改动
	TxnFailed      = "failed"       // 终态：没能完成、也没能还原，需要人工处理
)

const (
	upgradeTxnFile     = "txn.json"
	maxUpgradeTxnBytes = 16 << 10
	// txnDeadlineMargin 是截止时间在两个等待上限（等新版本上线 + 还原后等旧版本上线）之外再留的余量。
	txnDeadlineMargin = 60 * time.Second
	// DefaultTxnConfirmWindow 是 Agent 启动后接手一次已替换的事务时，等新版本自己连上 Hub 的上限。
	// 比升级进程平时的 90 秒宽得多：这种情形多半发生在主机重启之后，网络、时钟、DNS 还在陆续就绪。
	DefaultTxnConfirmWindow = 5 * time.Minute
)

// ErrUpgradeRestart 表示启动恢复已经把旧程序还原到位：当前进程必须退出，让服务管理器重新拉起（拉起的就是旧版本）。
var ErrUpgradeRestart = errors.New("升级恢复：已把程序还原为旧版本，退出当前进程以便服务管理器重新拉起它")

// UpgradeTxn 是一次升级事务的日志。
type UpgradeTxn struct {
	ID    string `json:"id"`
	Rev   int    `json:"rev"` // 每次写入加一
	State string `json:"state"`

	From string `json:"from"` // 升级前的版本
	To   string `json:"to"`   // 目标版本

	BinPath  string `json:"bin"`  // 被替换的已安装程序
	PrevPath string `json:"prev"` // 旧程序的备份
	PrevSHA  string `json:"prev_sha,omitempty"`
	NewSHA   string `json:"new_sha,omitempty"`

	StartedAt int64 `json:"started_at"`
	UpdatedAt int64 `json:"updated_at"`
	// Deadline 之后还没有终态，就当作被遗弃（Unix 秒）。
	Deadline int64 `json:"deadline"`

	// BootID 是写日志时的开机标识（只有 Linux 取得到）；OwnerPID 是负责这次事务的升级进程。
	BootID   string `json:"boot_id,omitempty"`
	OwnerPID int    `json:"owner_pid,omitempty"`

	// Reason 是当前状态的人话说明（终态时必有）。
	Reason string `json:"reason,omitempty"`

	// Updater 是专用升级器的执行参数副本（只有走专用升级器的升级会填；不含票据）。事务没走完、升级器没了（被杀、断电）、
	// 主机又重启过时，升级器任务的开机触发会再拉起一个升级器，它靠这份副本找到该停哪个任务、该还原哪个映像、该删哪个单元：
	// 作业单 15 分钟后就作废了，事务日志不会（#343 F4）。读出来时会校验，不合规的整份丢弃（升级器据此做有特权的动作，宁严勿松）。
	Updater *UpdaterSpec `json:"updater,omitempty"`
}

// Terminal 报告事务是否已经结束。
func (t UpgradeTxn) Terminal() bool {
	switch t.State {
	case TxnConfirmed, TxnRolledBack, TxnInterrupted, TxnFailed:
		return true
	}
	return false
}

// replaced 报告日志是否表明已安装的程序可能已经被换过：此时不能简单丢弃事务，必须先还原或确认。
func (t UpgradeTxn) replaced() bool {
	switch t.State {
	case TxnSwapped, TxnRestarted, TxnRollingBack:
		return true
	}
	return false
}

// FileSHA256 返回文件内容的 SHA-256（十六进制小写）。事务日志里的 PrevSHA / NewSHA 用它算。
func FileSHA256(path string) (string, error) { return sha256File(path) }

// UpgradeTxnPath 是事务日志的路径。
func UpgradeTxnPath(dataDir string) string {
	return filepath.Join(UpgradeDir(dataDir), upgradeTxnFile)
}

// ReadUpgradeTxn 读取事务日志。文件不存在返回 (_, false, nil)；存在但读不懂返回 (_, false, err)。
func ReadUpgradeTxn(dataDir string) (UpgradeTxn, bool, error) {
	if dataDir == "" {
		return UpgradeTxn{}, false, nil
	}
	path := UpgradeTxnPath(dataDir)
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return UpgradeTxn{}, false, nil
	}
	if err != nil {
		return UpgradeTxn{}, false, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxUpgradeTxnBytes {
		return UpgradeTxn{}, false, errors.New("事务日志不是合规的普通文件")
	}
	f, err := os.Open(path)
	if err != nil {
		return UpgradeTxn{}, false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUpgradeTxnBytes+1))
	if err != nil {
		return UpgradeTxn{}, false, err
	}
	var t UpgradeTxn
	if err := json.Unmarshal(data, &t); err != nil {
		return UpgradeTxn{}, false, fmt.Errorf("事务日志无法解析: %w", err)
	}
	if t.ID == "" || t.State == "" || !termproto.ValidAgentVersion(t.To) {
		return UpgradeTxn{}, false, errors.New("事务日志缺少必要字段")
	}
	if t.Updater != nil && t.Updater.validate() != nil {
		t.Updater = nil // 升级器参数不合规：宁可当作没有，也不据此做有特权的动作
	}
	return t, true, nil
}

// TxnEnv 是事务代码依赖的系统环境。零值取真实实现，测试注入假值。
type TxnEnv struct {
	Now      func() time.Time
	PidAlive func(pid int) bool
	BootID   func() string
	Logf     func(string, ...any)
}

func (e TxnEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e TxnEnv) pidAlive(pid int) bool {
	if e.PidAlive != nil {
		return e.PidAlive(pid)
	}
	return processAlive(pid)
}

func (e TxnEnv) bootID() string {
	if e.BootID != nil {
		return e.BootID()
	}
	return DefaultHostProbe().BootID()
}

func (e TxnEnv) logf(format string, args ...any) {
	if e.Logf != nil {
		e.Logf(format, args...)
	}
}

// ownerGone 报告负责这次事务的升级进程是否已经不在了；rebooted 表示判断依据是「主机重启过」。
// 主机重启一定意味着升级进程没了；除此之外只看进程是否还在。读不出开机标识时不据此下结论。
func (t UpgradeTxn) ownerGone(e TxnEnv) (gone, rebooted bool) {
	if cur := e.bootID(); cur != "" && t.BootID != "" && cur != t.BootID {
		return true, true
	}
	if t.OwnerPID > 0 && !e.pidAlive(t.OwnerPID) {
		return true, false
	}
	return false, false
}

func (t UpgradeTxn) expired(now time.Time) bool {
	return t.Deadline > 0 && now.Unix() > t.Deadline
}

// blocksNewUpgrade 说明这份事务日志是否挡着新的升级，挡着时给出原因：
//   - 负责的升级进程还在、也没过截止时间：已经有一次升级在进行，不能同时再来一次；
//   - 负责的进程没了、但程序已经被替换（swapped / restarted / rolling_back）：磁盘上的程序是新是旧要靠恢复逻辑核对，
//     盲目开始新的升级会把新版本当成「旧版本」备份下来；
//   - 终态，或被遗弃而且没有动过已安装的程序（prepared / backed_up）：不挡。
//
// 升级进程的 Begin 与 Agent 受理请求前的自查（PendingUpgradeTxn）共用它，两边的判断必须一致。
func (t UpgradeTxn) blocksNewUpgrade(env TxnEnv) (string, bool) {
	if t.Terminal() {
		return "", false
	}
	gone, _ := t.ownerGone(env)
	switch {
	case !gone && !t.expired(env.now()):
		return fmt.Sprintf("已经有一次升级事务在进行（%s → %s，状态 %s）", t.From, t.To, t.State), true
	case t.replaced():
		return fmt.Sprintf("上一次升级事务（%s → %s，状态 %s）还没有收尾：Agent 的恢复逻辑会在几秒内处理它，请稍后再试", t.From, t.To, t.State), true
	}
	return "", false
}

// PendingUpgradeTxn 供 Agent 在受理升级请求（Web 点击或静默自动升级）之前自查：上一次升级的事务还没收尾时，
// 现在开始新的升级只会被升级进程拒绝——而那时请求已经交接出去，网页上看到的是一个迟迟没有结果的升级。
// 提前以「主机现在不适合升级」拒绝，用户马上知道原因，稍后再试即可；静默升级则顺延，不占尝试次数。
func PendingUpgradeTxn(dataDir string, env TxnEnv) (HostSignal, bool) {
	t, ok, _ := ReadUpgradeTxn(dataDir)
	if !ok {
		return HostSignal{}, false
	}
	reason, blocked := t.blocksNewUpgrade(env)
	if !blocked {
		return HostSignal{}, false
	}
	return HostSignal{Kind: HostUpgradeTxn, Detail: reason}, true
}

// TxnLog 是升级进程手里的事务日志：每次 Advance / Update 都先落盘。
type TxnLog struct {
	dataDir string
	env     TxnEnv
	t       UpgradeTxn
	onState func(state, reason string)
}

// BeginUpgradeTxn 建立一次新事务（state = prepared）并落盘。t 里要填 From、To、BinPath、PrevPath；
// ID、时间、截止时间、开机标识与负责人由这里补。已有一次仍在进行、或还需要恢复的事务时拒绝：
// 盲目覆盖会丢掉「磁盘上的程序其实已经是新版本」这个事实，之后的备份就会把新版本当成旧版本留下。
func BeginUpgradeTxn(dataDir string, t UpgradeTxn, onlineTimeout, rollbackTimeout time.Duration, env TxnEnv) (*TxnLog, error) {
	if dataDir == "" {
		return nil, errors.New("数据目录为空")
	}
	now := env.now()
	if cur, ok, _ := ReadUpgradeTxn(dataDir); ok {
		if reason, blocked := cur.blocksNewUpgrade(env); blocked {
			return nil, errors.New(reason)
		}
		// 终态，或被遗弃而且没有动过已安装的程序（prepared / backed_up）：可以直接覆盖。
	}
	id, err := randomHex(8)
	if err != nil {
		return nil, err
	}
	t.ID, t.Rev, t.State = id, 0, TxnPrepared
	t.StartedAt = now.Unix()
	t.Deadline = now.Add(onlineTimeout + rollbackTimeout + txnDeadlineMargin).Unix()
	t.BootID = env.bootID()
	t.OwnerPID = os.Getpid()
	t.Reason = ""
	l := &TxnLog{dataDir: dataDir, env: env, t: t}
	if err := l.write(); err != nil {
		return nil, fmt.Errorf("无法写下升级事务日志: %w", err)
	}
	return l, nil
}

// Txn 返回当前日志内容的副本。
func (l *TxnLog) Txn() UpgradeTxn { return l.t }

// OnState 登记一个观察者：事务状态每变化一次就调用一次（在尝试落盘之后，落盘失败也照常通知——状态迁移是事实）。
// 用于把升级进度汇报给 Hub（UpgradeReporter）。观察者必须快速返回，也不得影响事务本身。
func (l *TxnLog) OnState(f func(state, reason string)) { l.onState = f }

// Update 修改日志里的字段并落盘。
func (l *TxnLog) Update(mut func(*UpgradeTxn)) error {
	before := l.t.State
	mut(&l.t)
	err := l.write()
	if l.onState != nil && l.t.State != before {
		l.onState(l.t.State, l.t.Reason)
	}
	return err
}

// Advance 前进到下一个状态并落盘；reason 在终态时说明原因。
func (l *TxnLog) Advance(state, reason string) error {
	return l.Update(func(t *UpgradeTxn) {
		t.State = state
		t.Reason = reason
	})
}

func (l *TxnLog) write() error {
	l.t.Rev++
	l.t.UpdatedAt = l.env.now().Unix()
	data, err := json.Marshal(l.t)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(UpgradeDir(l.dataDir), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(UpgradeTxnPath(l.dataDir), append(data, '\n'), 0o600)
}

// SweepStaleTemp 清掉 dir 里崩溃遗留的临时文件（InstallBinary / WriteFileAtomic 在被杀时留下的 .tmp-<base>-*）。
// 只删名字以 prefix 开头、且至少 olderThan 没动过的普通文件：不会碰正在写的那一份。
func SweepStaleTemp(dir, prefix string, olderThan time.Duration, now time.Time) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || len(e.Name()) < len(prefix) || e.Name()[:len(prefix)] != prefix {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) < olderThan {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			n++
		}
	}
	return n
}

// ---------- 启动恢复 ----------

// TxnRecovery 是 Agent 的「启动恢复」：盯着事务日志，接手没有人负责的未完成事务。
// 它是常驻的（每隔几秒读一次日志；没有事务时读不到文件，几乎没有开销），所以不仅在 Agent 启动时、
// 也在 Agent 活着期间升级进程死掉时起作用。
type TxnRecovery struct {
	TxnEnv
	DataDir string
	// Version 是本进程（Agent）的版本；BinPath 是已安装程序的路径（空表示用事务日志里记的那个）。
	Version string
	BinPath string
	// VersionLabel 是日志里称呼 Version 的说法，空表示「本进程版本」（Agent 的启动恢复：Version 就是自己运行的版本）。
	// 升级器的补跑不是被还原的那个进程，它的 Version 是从磁盘判断出的「已安装程序的版本」，日志据实写（#343 F4 真机日志里看到的措辞问题）。
	VersionLabel string

	// ConfirmWindow 是接手一次已替换的事务时，等新版本自己连上 Hub 的上限（零值取 DefaultTxnConfirmWindow）。
	ConfirmWindow time.Duration
	// Poll 是有未完成事务时的检查间隔，PollIdle 是没有事务时的（零值分别取 5 秒与 30 秒）。
	Poll, PollIdle time.Duration

	// 以下供测试注入，零值取真实实现。
	Online        func() (OnlineMarker, bool)
	FileSHA       func(path string) (string, error)
	Restore       func(src, dst string) error
	WriteNote     func(termproto.UpgradeNote) error
	ReadNote      func() *termproto.UpgradeNote
	ForgetAttempt func(version string) error
	RemoveOnline  func()
	// Report 在 Agent 自己把事务收尾到「没有成功」的终态（rolled_back / interrupted / failed）时，立刻把这个终态步骤交给 Hub
	// （to 是目标版本，用来核对作业单；nil 表示不上报）。升级进程已经不在了（被杀、断电、卡死），没有人替这次升级向 Hub 报终态：
	// 不报的话，Hub 要等到 Agent 下一次握手才知道，作业停在「卡住」，并以「已有升级在进行」挡住新的升级最长 1 小时（#343 F5）。
	// 成功不是一个步骤（成功以新版本自己的握手为准），所以收尾为 confirmed 时不会调用它。
	Report func(to, step, detail string)
	// Restart 决定「还原了旧程序之后」谁来把它拉起来。nil（Agent 的启动恢复）：返回 ErrUpgradeRestart，由 Agent 退出进程，
	// 服务管理器重新拉起的就是旧版本。非 nil（升级器的补跑，它不是被还原的那个进程）：由它自己把 Agent 启动起来，
	// 随后事务直接收尾为 rolled_back；启动失败只记日志——磁盘上已经是旧程序，服务管理器下次启动它拉起的就是旧版本（#343 F4）。
	Restart func() error

	watching  string    // 正在等新版本上线的事务 ID
	confirmBy time.Time // 等到什么时候
	announced string    // 已经在日志里说过「接手」的事务 ID：等新版本上线的几分钟里每次轮询都会再进 recover，只说一次

	// 「事务有没有在前进」的观察：Rev 没变的时间超过 stallLimit，哪怕负责的进程还在，也当作它卡死了。
	// 用单调时钟（r.now() 带单调读数），不受主机刚开机时钟被校准、跳变的影响。
	seenID  string
	seenRev int
	seenAt  time.Time
}

// defaultStallLimit 是日志里没有记截止时间时，容许事务不前进的时间：等上线 + 还原后再等上线 + 余量。
const defaultStallLimit = 90*time.Second + 60*time.Second + txnDeadlineMargin

// stallLimit 是这次事务容许「日志不前进」的时间。取自建立事务时算好的截止时间跨度（等上线与还原的上限都在里面）。
func (t UpgradeTxn) stallLimit() time.Duration {
	span := time.Duration(t.Deadline-t.StartedAt) * time.Second
	if span < time.Minute || span > time.Hour {
		return defaultStallLimit
	}
	return span
}

func (r *TxnRecovery) online() (OnlineMarker, bool) {
	if r.Online != nil {
		return r.Online()
	}
	return ReadOnlineMarker(r.DataDir)
}

func (r *TxnRecovery) fileSHA(path string) (string, error) {
	if r.FileSHA != nil {
		return r.FileSHA(path)
	}
	return sha256File(path)
}

func (r *TxnRecovery) restore(src, dst string) error {
	if r.Restore != nil {
		return r.Restore(src, dst)
	}
	return InstallBinary(src, dst)
}

func (r *TxnRecovery) writeNote(n termproto.UpgradeNote) error {
	if r.WriteNote != nil {
		return r.WriteNote(n)
	}
	return WriteUpgradeNote(r.DataDir, n)
}

func (r *TxnRecovery) readNote() *termproto.UpgradeNote {
	if r.ReadNote != nil {
		return r.ReadNote()
	}
	return ReadUpgradeNote(r.DataDir)
}

func (r *TxnRecovery) forget(version string) {
	var err error
	if r.ForgetAttempt != nil {
		err = r.ForgetAttempt(version)
	} else {
		err = ForgetAutoAttempt(r.DataDir, version, r.now())
	}
	if err != nil {
		r.logf("升级恢复：无法退回对 %s 的尝试记录: %v", version, err)
	}
}

func (r *TxnRecovery) removeOnline() {
	if r.RemoveOnline != nil {
		r.RemoveOnline()
		return
	}
	RemoveOnlineMarker(r.DataDir)
}

func (r *TxnRecovery) confirmWindow() time.Duration {
	if r.ConfirmWindow > 0 {
		return r.ConfirmWindow
	}
	return DefaultTxnConfirmWindow
}

func (r *TxnRecovery) poll(active bool) time.Duration {
	if active {
		if r.Poll > 0 {
			return r.Poll
		}
		return 5 * time.Second
	}
	if r.PollIdle > 0 {
		return r.PollIdle
	}
	return 30 * time.Second
}

// Run 常驻处理事务日志，直到 ctx 结束（返回 nil），或还原了旧程序而需要进程退出重启（返回 ErrUpgradeRestart）。
func (r *TxnRecovery) Run(ctx context.Context) error {
	for {
		active, err := r.Step()
		if err != nil {
			return err
		}
		t := time.NewTimer(r.poll(active))
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

// Step 做一次判断与处理。active 表示还有未结束的事务（调用方据此用短间隔再来）；
// 返回 ErrUpgradeRestart 表示旧程序已还原到位、进程需要退出。
func (r *TxnRecovery) Step() (active bool, err error) {
	t, ok, rerr := ReadUpgradeTxn(r.DataDir)
	if rerr != nil {
		r.logf("升级恢复：事务日志读不懂，已忽略（%v）", rerr)
		return false, nil
	}
	if !ok || t.Terminal() {
		return false, nil
	}
	now := r.now()
	if r.seenID != t.ID || r.seenRev != t.Rev {
		r.seenID, r.seenRev, r.seenAt = t.ID, t.Rev, now
	}
	gone, rebooted := t.ownerGone(r.TxnEnv)
	if !gone && now.Sub(r.seenAt) < t.stallLimit() {
		return true, nil // 负责的升级进程还在、事务也还在前进：它自己会收尾
	}
	return true, r.recover(t, rebooted)
}

func (r *TxnRecovery) binPath(t UpgradeTxn) string {
	if r.BinPath != "" {
		return r.BinPath
	}
	return t.BinPath
}

// recover 接手一次没有人负责的事务。返回 nil 表示已处理或还要继续等；ErrUpgradeRestart 表示进程需要退出。
func (r *TxnRecovery) recover(t UpgradeTxn, rebooted bool) error {
	l := &TxnLog{dataDir: r.DataDir, env: r.TxnEnv, t: t}
	if r.announced != t.ID {
		// 等新版本上线的窗口有几分钟，每次轮询都会走到这里；只在接手的那一刻说一次，免得日志被同一句话刷满（W4b 真机日志里实测过）。
		r.announced = t.ID
		label := r.VersionLabel
		if label == "" {
			label = "本进程版本"
		}
		r.logf("升级恢复：接手一次没有人负责的升级事务（%s → %s，状态 %s，%s %s）", t.From, t.To, t.State, label, r.Version)
	}

	replaced := t.replaced()
	if !replaced && t.State == TxnBackedUp && t.NewSHA != "" {
		// 「换上新程序」与「记下 swapped」之间被打断时，日志还停在 backed_up，而磁盘上其实已经是新程序：以磁盘为准。
		sha, err := r.fileSHA(r.binPath(t))
		if err != nil {
			r.finish(l, TxnFailed, termproto.UpgradeOutcomeFailed, "无法读取已安装的程序，无法判断升级是否已经替换: "+err.Error())
			return nil
		}
		replaced = sha == t.NewSHA && sha != t.PrevSHA
	}
	if !replaced {
		// prepared / backed_up 且磁盘上还是旧程序：已安装的程序没有被改动。
		reason := "升级进程在替换程序之前就中断了；已安装的程序没有被改动"
		if rebooted {
			reason = "主机在升级途中重启了，升级在替换程序之前被放弃；已安装的程序没有被改动，不计入尝试次数"
			r.forget(t.To) // 外因：不让一次关机耗掉「同一版本最多试 2 次」的预算
		}
		r.finish(l, TxnInterrupted, termproto.UpgradeOutcomeFailed, reason)
		return nil
	}

	// 起点与目标相同（原样重装）时，版本号分不出运行的是哪一份：按「运行的是新的」处理——
	// 等不到上线就还原备份，同样落回已知良好的状态。
	// 起点未知（手动升级没给 --from，旧版本号不知道）时，凡不是目标版本的都当作旧版本。
	runningNew := r.Version == t.To
	runningOld := t.From != t.To && (r.Version == t.From || (t.From == "" && r.Version != t.To))
	switch {
	case runningOld:
		return r.settleOldRunning(l)
	case runningNew && t.State == TxnRollingBack:
		return r.rollbackFromNew(l, "还原被打断，继续还原", false)
	case runningNew:
		return r.settleNewRunning(l)
	}
	r.finish(l, TxnFailed, termproto.UpgradeOutcomeFailed,
		fmt.Sprintf("运行中的版本 %s 既不是事务的起点 %s 也不是目标 %s，像是有人手动处理过；没有改动任何文件，请人工检查", r.Version, t.From, t.To))
	return nil
}

// settleOldRunning：运行的是旧版本，而事务显示程序可能已经换过。目标是让磁盘上的程序与运行的版本一致。
func (r *TxnRecovery) settleOldRunning(l *TxnLog) error {
	t := l.t
	bin := r.binPath(t)
	sha, err := r.fileSHA(bin)
	if err != nil {
		r.finish(l, TxnFailed, termproto.UpgradeOutcomeFailed, "无法读取已安装的程序，无法判断是否需要还原: "+err.Error())
		return nil
	}
	switch {
	case t.PrevSHA != "" && sha == t.PrevSHA:
		// 磁盘上已经是旧版本：还原做完了，或者根本没换成。
		r.finish(l, TxnRolledBack, termproto.UpgradeOutcomeRolledBack, "已安装的程序是旧版本，旧版本正在运行")
		return nil
	case t.NewSHA != "" && sha == t.NewSHA:
		// 磁盘上是新版本而运行的是旧版本：替换之后、重启之前升级进程就没了。还原回旧版本，磁盘与运行一致，不需要重启。
		const reason = "升级进程在重启服务之前中断，已把程序还原为旧版本"
		if err := r.restorePrev(l, reason); err != nil {
			return nil // 已经记成 failed
		}
		r.finish(l, TxnRolledBack, termproto.UpgradeOutcomeRolledBack, reason)
		return nil
	}
	r.finish(l, TxnFailed, termproto.UpgradeOutcomeFailed, "已安装的程序既不是旧版本也不是新版本（可能被人手动改过），无法自动判断，请人工检查")
	return nil
}

// settleNewRunning：运行的是新版本，升级进程没了。先等它自己连上 Hub；连上了就确认，窗口过了还没连上就还原。
func (r *TxnRecovery) settleNewRunning(l *TxnLog) error {
	t := l.t
	// 只认版本号、不比时间：升级进程在替换之前就清掉了旧标记，所以 swapped 之后出现的 To 版本标记一定是新版本留下的；
	// 而刚开机的主机时钟可能还没校准，拿时间戳去比反而会误判。
	if m, ok := r.online(); ok && m.Version == t.To {
		r.finish(l, TxnConfirmed, termproto.UpgradeOutcomeOK, "新版本已连上服务端（由 Agent 启动恢复确认）")
		return nil
	}
	now := r.now()
	if r.watching != t.ID {
		r.watching, r.confirmBy = t.ID, now.Add(r.confirmWindow())
		r.logf("升级恢复：新版本 %s 正在运行但还没有连上服务端，最多再等 %s", t.To, r.confirmWindow())
	}
	if now.Before(r.confirmBy) {
		return nil
	}
	return r.rollbackFromNew(l, fmt.Sprintf("新版本 %s 在 %s 内没有连上服务端", t.To, r.confirmWindow()), true)
}

// rollbackFromNew 在新版本正在运行时还原旧程序，随后让进程退出，由服务管理器拉起旧版本。
func (r *TxnRecovery) rollbackFromNew(l *TxnLog, reason string, advance bool) error {
	if advance {
		if err := l.Advance(TxnRollingBack, reason); err != nil {
			r.logf("升级恢复：无法记下「还原中」: %v", err)
		}
	}
	if err := r.restorePrev(l, reason); err != nil {
		return nil // 已经记成 failed
	}
	r.removeOnline()
	r.noteOnce(l.t, termproto.UpgradeOutcomeRolledBack, reason+"，已还原为旧版本 "+orUnknownVersion(l.t.From))
	if r.Restart != nil {
		r.logf("升级恢复：%s，已还原旧程序，由本进程把它启动起来", reason)
		if err := r.Restart(); err != nil {
			r.logf("升级恢复：还原之后启动旧版本失败: %v（磁盘上已经是旧程序，服务管理器下次启动它拉起的就是旧版本）", err)
		}
		r.finish(l, TxnRolledBack, termproto.UpgradeOutcomeRolledBack, reason+"，已还原为旧版本 "+orUnknownVersion(l.t.From))
		return nil
	}
	r.logf("升级恢复：%s，已还原旧程序，退出进程让服务管理器重新拉起", reason)
	return ErrUpgradeRestart
}

// restorePrev 用事务里的备份还原已安装的程序：备份必须还在、内容必须与记下的 SHA-256 一致，否则不动手。
func (r *TxnRecovery) restorePrev(l *TxnLog, reason string) error {
	t := l.t
	if t.PrevPath == "" {
		r.finish(l, TxnFailed, termproto.UpgradeOutcomeFailed, reason+"，但事务里没有旧程序的备份路径，无法还原")
		return errors.New("no prev path")
	}
	if t.PrevSHA != "" {
		got, err := r.fileSHA(t.PrevPath)
		if err != nil || got != t.PrevSHA {
			r.finish(l, TxnFailed, termproto.UpgradeOutcomeFailed, reason+"，但旧程序的备份缺失或已损坏，没有还原")
			return errors.New("prev missing or corrupt")
		}
	}
	if err := r.restore(t.PrevPath, r.binPath(t)); err != nil {
		r.finish(l, TxnFailed, termproto.UpgradeOutcomeFailed, reason+"，而且还原旧程序失败："+err.Error())
		return err
	}
	return nil
}

// finish 把事务收到终态，并给 Hub 留一份结果（升级进程已经留过的不重复）。
// 结果文件同时是 Agent 里 watchOutcome 的信号：升级进程死在半路、Agent 一直活着时，靠它立刻把原因报给 Hub，
// 而不是让管理员干等到「已有升级在进行」的保持时间结束。
func (r *TxnRecovery) finish(l *TxnLog, state, outcome, reason string) {
	if err := l.Advance(state, reason); err != nil {
		r.logf("升级恢复：无法记下终态 %s: %v", state, err)
	}
	r.noteOnce(l.t, outcome, reason)
	r.logf("升级恢复：事务收尾为 %s：%s", state, reason)
	r.reportTerminal(l.t, state, reason)
}

// reportTerminal 把「没有成功」的终态立刻告诉 Hub（F5）：事务状态名与上报步骤名是同一套，终态步骤只有
// rolled_back / interrupted / failed；confirmed 不是步骤（成功以新版本自己的握手为准），不报。
func (r *TxnRecovery) reportTerminal(t UpgradeTxn, state, detail string) {
	if r.Report == nil || !termproto.UpgradeStepTerminal(state) {
		return
	}
	r.Report(t.To, state, detail)
}

// noteOnce 给 Hub 留一份升级结果；这次事务已经有结果了（升级进程写过）就不重复。
func (r *TxnRecovery) noteOnce(t UpgradeTxn, outcome, detail string) {
	if n := r.readNote(); n != nil && n.At >= t.StartedAt && n.To == t.To {
		return
	}
	if err := r.writeNote(termproto.UpgradeNote{Outcome: outcome, From: t.From, To: t.To, At: r.now().Unix(), Detail: detail}); err != nil {
		r.logf("升级恢复：无法留下升级结果: %v", err)
	}
}
