package cli

import (
	"flag"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
)

const envDenyModelExec = "RELAYMESH_AGENT_DENY_MODEL_EXEC"

// execFlags 是模型执行（模型通过 MCP 在本机运行命令）的本机选项。
//
// 本机只有一个开关：一票否决。服务端的授权（总闸、主机开关、令牌权限）再宽，只要这里否决，命令就不会运行；
// 反过来，这里没有否决也不意味着放行——是否允许由服务端的几道闸决定。除此之外本机不设任何默认限制
// （并发、超时、目录白名单都由服务端令牌的限额来定），避免出现「令牌里写着允许、实际却被本机默默拒绝」的隐形规则。
type execFlags struct {
	denyModelExec bool
}

func (ef *execFlags) bind(fs *flag.FlagSet, env Env) {
	fs.BoolVar(&ef.denyModelExec, "deny-model-exec", truthy(env.Getenv(envDenyModelExec)),
		"本机一票否决：禁止模型在本机执行命令（服务端无法覆盖；人工终端不受影响）")
}

// options 把选项折算成模型执行的配置。enabled=false（临时身份）时先不给输出目录，由 applyTempRunsDir 在运行时补上；
// 一票否决始终如实带上。
func (ef *execFlags) options(dataDir string, enabled bool) holder.ExecOptions {
	o := holder.ExecOptions{DenyExec: ef.denyModelExec, Harden: agent.HardenDir}
	if enabled {
		o.Dir = holder.RunsDir(dataDir)
	}
	return o
}

// 临时身份的运行输出放在系统临时目录里（Linux 的 /tmp 常是内存盘，小型设备上内存宝贵），
// 所以总量上限与保留时间都比持久身份的默认值（256 MiB / 7 天）小：这里的输出只在这个进程活着的时候有用，
// 而临时主机在 Hub 里最多也只存在 24 小时。上限只回收「已结束的旧运行」，不会打断正在进行的运行。
const (
	tempRunsQuota     = 64 << 20
	tempRunsRetention = 24 * time.Hour
)

// applyTempRunsDir 给临时身份的模型执行配置接上私有临时目录（#352，Q281 选 a），返回删除它的函数（总是可调用，可延后执行）。
//   - 本机一票否决时不建目录：不会有任何运行，也就没必要在磁盘上留任何东西；
//   - 建不出来（系统临时目录不可写等）时保持「模型执行不可用」，Agent 照常启动，只记一行日志。
func applyTempRunsDir(o *holder.ExecOptions, logf func(format string, args ...any)) func() {
	if o.DenyExec {
		return func() {}
	}
	d, err := agent.NewTempRunsDir("", logf)
	if err != nil {
		logf("无法为临时身份准备运行输出目录，这台主机暂时不支持模型执行: %v", err)
		return func() {}
	}
	o.Dir = d.Path()
	o.Quota = tempRunsQuota
	o.Retention = tempRunsRetention
	return d.Remove
}

// args 还原成服务单元里的参数（只写用户显式给出的值）。
func (ef *execFlags) args() []string {
	if ef.denyModelExec {
		return []string{"--deny-model-exec"}
	}
	return nil
}
