package supervise

import (
	"context"
	"time"
)

// 看护的自我刷新：接力（#359 第二期 A2）。
//
// 背景：看护用的是它启动时的那份程序。升级换了程序文件之后，正在运行的看护仍是旧代码；没有 systemd 的主机上没人替它重启，
// 它会一直旧下去（第二期第一步只是让 supervise status 把这件事说出来）。接力让看护在「本来就要重启子进程」的时刻把自己换成当前的程序。
//
// 做法（旧看护 → 新看护）：
//   - 只在重启点发生：子进程不在运行、也没有升级器在跑、没有没收尾的升级事务。触发点有两个：循环顶部（任何一次重启 / 崩溃重拉 / 启动）
//     与「升级器正常结束、而程序文件换过」之后（后者让升级完成后多重启一次 Agent，把这个重启点造出来）；
//   - 先对清单里的程序做自检（Check）：它必须认识接力协议（旧程序、降级之后的程序不认识，自然被挡住），自报的版本标识
//     必须与自己不同（只是内容相同的重装，不接力）；自检不过的程序记住令牌，不再重试；
//   - 旧看护拉起新看护（自成会话），把三个文件描述符交给它：单实例锁（同一个打开的文件描述，内核里的 flock 跟着它走，
//     所以锁自始至终没有空档）、就绪管道（新看护写入）与放行管道（旧看护写入）；
//   - 新看护核对这三个描述符（锁文件确实是这个实例的、两条管道确实是管道、父进程确实是旧看护），装好信号处理、写好状态文件，
//     然后告诉旧看护「就绪」，再等旧看护放行（或它已经不在了）才去拉子进程——两个看护绝不同时拉 Agent；
//   - 旧看护收到就绪就放行并退出：不删状态文件、不碰子进程记录、不松开锁（只关闭自己这一个描述符）；
//   - 就绪之前的任何失败（新看护起不来、崩了、迟迟不就绪、期间收到停止请求）：旧看护杀掉新看护的进程组，重写自己的状态文件，
//     记下这份程序不再重试，然后照常拉子进程——就绪之前旧看护始终握着锁，什么都没有丢。
//
// 防循环：每小时最多接力 MaxPerHour 次，接力记录写进状态文件、由新看护读回（所以跨进程也算）。
// 新看护只在环境变量 EnvHandoff 存在时才走接力路径，读到后立刻删掉，不会传给它拉起的子进程。
//
// 看护对「怎么推出新看护的命令行、怎么自检」一无所知，都由上层经 RefreshHooks 提供；Hooks 为 nil 时整个功能关闭，
// 与引入它之前的行为一致（不亮能力、不检查程序文件）。会话守护的看护也走同一条路径，但没有升级器，只有循环顶部这一个触发点，
// 并且子进程在运行时从不被打扰。

const (
	// CapRefresh 是状态文件 Caps 里的一项：这个看护会在重启点接力（status 据此说明「下次重启点会自动换」）。
	CapRefresh = "refresh-v1"

	// HandoffProto 是这个程序认识的接力协议版本：selfcheck 把它报出来，旧看护据此判断新程序能不能接手；旧程序没有这一项。
	HandoffProto = 1

	// EnvHandoff 只由旧看护写进新看护的环境，值形如 "from=<旧看护的进程号>"。
	EnvHandoff = "RELAYMESH_SUPERVISE_HANDOFF"

	defaultRefreshCheckTimeout = 15 * time.Second
	defaultRefreshReadyTimeout = 15 * time.Second
	defaultRefreshMaxPerHour   = 3
)

// RefreshHooks 把「怎么接力」交给上层；nil 表示不启用接力。
type RefreshHooks struct {
	// Argv 按清单推出新看护的完整命令行（第一项是程序，形如 <程序> [agent] supervise run --manifest <清单>）；
	// ok=false 表示这份清单不接力。命令行只能从清单推出，不能另加清单字段（旧版本读清单时不认识的字段会报错）。
	Argv func(m Manifest, manifestPath string) (argv []string, ok bool)
	// Check 对清单里的程序（此刻已是新内容）做接力前自检：它必须认识接力协议，成功时返回它自报的版本标识（版本号加代码指纹）。
	// ctx 带 CheckTimeout 的上限；返回错误表示不能接力。
	Check func(ctx context.Context, m Manifest) (tag string, err error)
	// CheckTimeout 是 Check 的上限（零值取 15 秒）；ReadyTimeout 是等新看护就绪的上限（零值取 15 秒）；
	// MaxPerHour 是每小时最多接力几次（零值取 3 次）。
	CheckTimeout time.Duration
	ReadyTimeout time.Duration
	MaxPerHour   int
}

func (h *RefreshHooks) checkTimeout() time.Duration {
	if h != nil && h.CheckTimeout > 0 {
		return h.CheckTimeout
	}
	return defaultRefreshCheckTimeout
}

func (h *RefreshHooks) readyTimeout() time.Duration {
	if h != nil && h.ReadyTimeout > 0 {
		return h.ReadyTimeout
	}
	return defaultRefreshReadyTimeout
}

func (h *RefreshHooks) maxPerHour() int {
	if h != nil && h.MaxPerHour > 0 {
		return h.MaxPerHour
	}
	return defaultRefreshMaxPerHour
}
