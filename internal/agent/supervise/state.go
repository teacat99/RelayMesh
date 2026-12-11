package supervise

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// stateProto 是状态文件的格式版本：以后字段变了，旧程序读到新文件时能知道自己看不懂。
const stateProto = 1

// State 是看护写给「状态 / 停止 / 重启」读的状态文件。所有时间用 UTC。
type State struct {
	Proto int    `json:"proto"`
	Name  string `json:"name"`

	// SupervisorPID 与 SupervisorStart 一起标识看护进程：只认进程号会被回收的进程号误导。
	SupervisorPID   int       `json:"supervisor_pid"`
	SupervisorStart uint64    `json:"supervisor_start,omitempty"` // /proc/<pid>/stat 的启动时刻（开机以来的时钟节拍）；读不到则为 0
	StartedAt       time.Time `json:"started_at"`

	// 子进程：正在运行时有进程号；退避等待期间 ChildPID 为 0。
	ChildPID       int       `json:"child_pid,omitempty"`
	ChildStart     uint64    `json:"child_start,omitempty"` // 同 SupervisorStart：核对子进程号没有被回收
	ChildStartedAt time.Time `json:"child_started_at,omitzero"`
	// Restarts 是子进程被重新拉起的次数（不含第一次启动）。
	Restarts int `json:"restarts"`

	LastExit   string    `json:"last_exit,omitempty"`
	LastExitAt time.Time `json:"last_exit_at,omitzero"`
	// RetryAt 在退避等待期间有值：下一次拉起的时间。
	RetryAt time.Time `json:"retry_at,omitzero"`
	// LastError 是最近一次「拉不起来」的原因（可执行文件不存在、没有权限……）；拉起成功后清空。
	LastError string `json:"last_error,omitempty"`

	// Caps 是这个看护亮出的能力（目前只有 CapUpdater，#359）。旧看护不写这一项，读状态的一方据此知道对方是旧版本；
	// 它由看护进程自己的代码决定，所以升级换了程序之后要重启看护才会更新。
	Caps []string `json:"caps,omitempty"`
	// Version 是这个看护进程自己的程序版本（版本号加代码指纹，由 Options.Version 带进来；#359 第二期）。
	// 看护用的是它启动时的程序，升级换了程序文件之后它仍是旧的：status 拿它与当前程序比，对不上就提示「看护比程序旧」。
	// 旧看护不写这一项（读到空串就是「比这个功能还早」）；老程序读到这个字段会直接忽略，不影响它们。
	Version string `json:"version,omitempty"`
	// Handoffs 是近一小时内接力的时刻（每次动手之前先记账；#359 第二期 A2）：看护接力之后换成了新进程，防循环的计数必须跟着走，
	// 所以写在状态文件里，由新看护读回。旧看护不写这一项，老程序读到它直接忽略。
	Handoffs []time.Time `json:"handoffs,omitempty"`
	// LastHandoff 是最近一次接力（或接力判断）的结局，写成人话；LastHandoffAt 是它的时刻。supervise status 把它说给所有者。
	LastHandoff   string    `json:"last_handoff,omitempty"`
	LastHandoffAt time.Time `json:"last_handoff_at,omitzero"`
	// 升级器侧子进程（#359）：正在运行时有进程号。它是按请求拉起的一次性进程，看护不为它退避、不重拉。
	UpdaterPID       int       `json:"updater_pid,omitempty"`
	UpdaterStart     uint64    `json:"updater_start,omitempty"` // 同 SupervisorStart：核对升级器进程号没有被回收
	UpdaterStartedAt time.Time `json:"updater_started_at,omitzero"`
	// UpdaterLastExit 是最近一次升级器的结局（写成人话），UpdaterLastExitAt 是它的时刻。
	UpdaterLastExit   string    `json:"updater_last_exit,omitempty"`
	UpdaterLastExitAt time.Time `json:"updater_last_exit_at,omitzero"`
}

// childRecord 是子进程记录文件的内容。
type childRecord struct {
	PID   int    `json:"pid"`
	Start uint64 `json:"start,omitempty"`
	Argv0 string `json:"argv0,omitempty"`
}

// ReadState 读状态文件；不存在或读不懂都返回 false（调用方当作「没有状态」）。
func ReadState(ref Ref) (State, bool) {
	data, err := os.ReadFile(ref.StatePath())
	if err != nil {
		return State{}, false
	}
	var st State
	if json.Unmarshal(data, &st) != nil || st.Proto != stateProto {
		return State{}, false
	}
	return st, true
}

func writeState(ref Ref, st State) error {
	st.Proto = stateProto
	st.Name = ref.Name
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(ref.StatePath(), append(data, '\n'), 0o600)
}

func readChild(ref Ref) (childRecord, bool) {
	data, err := os.ReadFile(ref.ChildPath())
	if err != nil {
		return childRecord{}, false
	}
	var c childRecord
	if json.Unmarshal(data, &c) != nil || c.PID <= 0 {
		return childRecord{}, false
	}
	return c, true
}

func writeChild(ref Ref, c childRecord) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeFileAtomic(ref.ChildPath(), append(data, '\n'), 0o600)
}

func removeChild(ref Ref) { _ = os.Remove(ref.ChildPath()) }

// Status 是一次「看一眼」的结果。
type Status struct {
	// Running：看护进程在运行（单实例锁被持有，并且状态文件里的进程确实是它）。
	Running bool
	// Starting：锁被持有，但状态文件还没写好（看护刚起来），或里面的进程核对不上——稍后再看。
	Starting bool
	State
	// ChildAlive：状态文件里的子进程此刻确实活着（并且启动时刻核对得上）。
	ChildAlive bool
	// Err：看不清状态（比如状态目录在管理员的目录里、当前用户没有权限读）。此时 Running 为假只表示「没看到」，
	// 不表示「没在运行」：给人看的说明（Describe）要如实说「读不到」，不能说成「未运行」（#370 F2）。
	Err error
}

// Describe 把状态整理成给人看的一句话。
func (s Status) Describe(now time.Time) string {
	switch {
	case s.Err != nil:
		if errors.Is(s.Err, os.ErrPermission) {
			return "读不到状态：没有权限访问看护的状态目录（用 sudo 查看）"
		}
		return fmt.Sprintf("读不到状态：%v", s.Err)
	case s.Starting:
		return "正在启动"
	case !s.Running:
		return "未运行"
	case s.ChildAlive:
		text := fmt.Sprintf("运行中（看护 pid %d，%s pid %d，已运行 %s", s.SupervisorPID, s.Name, s.ChildPID, FormatDuration(now.Sub(s.ChildStartedAt)))
		if s.Restarts > 0 {
			text += fmt.Sprintf("，自看护启动以来重新拉起 %d 次", s.Restarts)
		}
		return text + "）"
	case !s.RetryAt.IsZero():
		text := fmt.Sprintf("看护在运行（pid %d），但 %s 没在运行：", s.SupervisorPID, s.Name)
		if s.LastError != "" {
			text += "上次拉起失败（" + s.LastError + "）"
		} else if s.LastExit != "" {
			text += "上次退出（" + s.LastExit + "）"
		}
		if wait := s.RetryAt.Sub(now); wait > 0 {
			text += fmt.Sprintf("，约 %s后重新拉起", FormatDuration(wait))
		} else {
			text += "，马上重新拉起"
		}
		return text
	default:
		return fmt.Sprintf("看护在运行（pid %d），但 %s 没在运行", s.SupervisorPID, s.Name)
	}
}

// FormatDuration 把时长写成「3 秒」「5 分钟」「2 小时」「3 天」这种一个单位的人话（向下取整，不到 1 秒写「不到 1 秒」）。
func FormatDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return "不到 1 秒"
	case d < time.Minute:
		return fmt.Sprintf("%d 秒", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d 天", int(d/(24*time.Hour)))
	}
}

// ErrAlreadyRunning 表示这个实例的看护已经在运行（单实例锁被别的进程持有）。
var ErrAlreadyRunning = errors.New("看护已经在运行")

// ErrNotRunning 表示这个实例的看护没在运行。
var ErrNotRunning = errors.New("看护没有在运行")
