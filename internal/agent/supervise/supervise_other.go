//go:build !linux

package supervise

import (
	"context"
	"errors"
	"time"
)

// 非 Linux 系统没有看护（macOS 有 launchd、Windows 有计划任务，不需要它）：这里只保证整个程序能在这些平台上编译，
// 调用时一律返回 ErrUnsupported。

// Options 与 Linux 上的同名类型字段一致（这里没有实际作用）。
type Options struct {
	StopTimeout time.Duration
	Backoff     Backoff
	LogMaxBytes int64
	Now         func() time.Time
	Updater     *UpdaterHooks
	Version     string
	Refresh     *RefreshHooks
}

// ErrNoUpdaterCap 与 ErrNotSupervisorChild 同 Linux 上的同名变量（这里不会真的返回它们）。
var (
	ErrNoUpdaterCap       = errors.New("看护没有亮出升级器能力")
	ErrNotSupervisorChild = errors.New("本进程不是这个看护直接拉起的子进程")
)

// UpdaterReady 在这个系统上不可用。
func UpdaterReady(Ref, int) error { return ErrUnsupported }

// RequestUpdater 在这个系统上不可用。
func RequestUpdater(Ref, string, int, time.Time) error { return ErrUnsupported }

// Run 在这个系统上不可用。
func Run(context.Context, string, Options) error { return ErrUnsupported }

// Check 在这个系统上永远是「没在运行」。
func Check(Ref) Status { return Status{} }

// Restart 在这个系统上不可用。
func Restart(Ref) error { return ErrUnsupported }

// WaitChildChange 在这个系统上永远是 false。
func WaitChildChange(Ref, int, time.Duration) bool { return false }

// DefaultStopWait 与 Linux 上一致。
const DefaultStopWait = 20 * time.Second

// Stop 在这个系统上不可用。
func Stop(Ref, time.Duration) error { return ErrUnsupported }

// StartOptions 与 Linux 上的同名类型一致。
type StartOptions struct {
	Exe    string
	Args   []string
	Wait   time.Duration
	Settle time.Duration
}

// Start 在这个系统上不可用。
func Start(string, StartOptions) (int, error) { return 0, ErrUnsupported }

// UpResult 与 Linux 上一致。
type UpResult string

const (
	UpStarted   UpResult = "started"
	UpRestarted UpResult = "restarted"
	UpKept      UpResult = "kept"
)

// Up 在这个系统上不可用。
func Up(string, bool, StartOptions) (UpResult, int, error) { return "", 0, ErrUnsupported }
