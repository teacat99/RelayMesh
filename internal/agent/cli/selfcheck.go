package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// selfcheck：升级前预演（#336 / M3，Agent 升级改造 #333）时，由 Agent 对**刚下载的新程序**运行的自检。
// 它是内部命令（管理员也可以手动运行它，看看这个程序在这台主机上能不能连上服务端），特点是「只读、不留痕」：
//   - 只读身份文件，不生成、不修改任何本机文件；
//   - 对 Hub 只做一次探测握手（见 agent.Probe）：Hub 不登记这条连接、不顶掉 Agent 现在在线的连接；
//   - 无论成败，都在标准输出打一行 `RM-SELFCHECK {json}`，调用方只认这一行（其余文字是给人看的）。
//
// 退出码：0 通过（含「旧版 Hub 不认识探测握手，只验证了可达」与「没给服务端地址，跳过探测」）；1 没通过；2 参数错误。

const (
	// selfcheckMarker 是结果行的前缀。
	selfcheckMarker = "RM-SELFCHECK "
	// selfcheckTimeout 是探测握手的默认上限，比 sysOps.run 的 60 秒硬上限短得多。
	selfcheckTimeout = 25 * time.Second

	// selfcheckReport.Probe 的取值。
	selfcheckProbeOK        = "probe_ok"  // Hub 认识探测握手，且通过
	selfcheckProbeReachable = "reachable" // 旧版 Hub 不认识探测握手，只验证了可达
	selfcheckProbeSkipped   = "skipped"   // 没有探测（--no-probe 或没给服务端地址）
	selfcheckProbeFailed    = "failed"    // 探测没通过，原因见 Class / Detail

	// selfcheckReport.Class 的取值（失败时）。connect / rejected / identity 与 agent.ProbeClass 一致。
	selfcheckClassVersion = "version" // 新程序自报的版本不是期望的版本
)

// selfcheckReport 是 selfcheck 的结果，以 JSON 写在 selfcheckMarker 之后的一行里。
type selfcheckReport struct {
	V        int    `json:"v"`
	Version  string `json:"version"`  // 新程序自报的版本
	Protocol int    `json:"protocol"` // 新程序的终端协议版本
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Probe    string `json:"probe"`
	// Class / Detail / Code 只在失败时有值：Class 是 version / connect / rejected / identity；Code 是 Hub 的关闭码。
	Class       string `json:"class,omitempty"`
	Detail      string `json:"detail,omitempty"`
	Code        int    `json:"code,omitempty"`
	Status      string `json:"status,omitempty"` // 探测通过时 Hub 给出的主机状态（enabled / pending）
	MachineCode string `json:"machine_code,omitempty"`
	// Handoff 是这个程序认识的看护接力协议版本，Tag 是它的版本标识（版本号加代码指纹）：旧看护（#359 第二期 A2）据此判断
	// 清单里换过的新程序能不能接手、是不是真的不同。旧程序没有这两项（读到空值就是「不认识」）；调用方认不得它们也不受影响（解码时忽略）。
	Handoff int    `json:"handoff,omitempty"`
	Tag     string `json:"tag,omitempty"`
}

func cmdSelfcheck(ctx context.Context, args []string, env Env) int {
	var (
		server, dataDir, expect string
		pins                    stringList
		insecure, noProbe       bool
		timeout                 time.Duration
	)
	fs := newFlagSet("selfcheck", env)
	fs.StringVar(&server, "server", env.Getenv(envServer), "服务端地址（升级前预演用它做探测握手；不给则跳过探测）")
	for _, p := range strings.Split(env.Getenv(envPin), ",") {
		if p = strings.TrimSpace(p); p != "" {
			pins = append(pins, p)
		}
	}
	fs.Var(&pins, "pin", "固定服务端证书指纹 sha256:<hex>（可重复）")
	fs.BoolVar(&insecure, "insecure", truthy(env.Getenv(envInsecure)), "允许明文 ws://")
	fs.StringVar(&dataDir, "data-dir", env.Getenv(envDataDir), "身份文件目录（只读）")
	fs.StringVar(&expect, "expect-version", "", "期望这个程序自报的版本号；不一致则不通过")
	fs.BoolVar(&noProbe, "no-probe", false, "只检查版本，不对服务端做探测握手")
	fs.DurationVar(&timeout, "timeout", selfcheckTimeout, "探测握手的时间上限")
	if err := parse(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(env)
			return 0
		}
		env.errorf("参数错误: %v\n", err)
		return 2
	}

	rep := selfcheckReport{
		V: 1, Version: env.Version, Protocol: termproto.ProtocolVersion,
		OS: runtime.GOOS, Arch: runtime.GOARCH, Probe: selfcheckProbeSkipped,
		Handoff: supervise.HandoffProto, Tag: programVersionTag(env),
	}
	failed := false
	switch {
	case expect != "" && env.Version != expect:
		rep.Class = selfcheckClassVersion
		rep.Detail = fmt.Sprintf("新程序自报的版本是 %s，不是期望的 %s", env.Version, expect)
		failed = true
	case noProbe || strings.TrimSpace(server) == "":
		// 只做了版本检查。
	default:
		failed = !runSelfcheckProbe(ctx, &rep, server, pins, insecure, dataDir, timeout)
	}

	env.printf("selfcheck: %s\n", rep.summary())
	b, _ := json.Marshal(rep)
	env.printf("%s%s\n", selfcheckMarker, b)
	if failed {
		return 1
	}
	return 0
}

// runSelfcheckProbe 做探测握手并把结果写进 rep；返回 true 表示通过。
func runSelfcheckProbe(ctx context.Context, rep *selfcheckReport, server string, pins stringList, insecure bool, dataDir string, timeout time.Duration) bool {
	fail := func(class, detail string, code int) bool {
		rep.Probe, rep.Class, rep.Detail, rep.Code = selfcheckProbeFailed, class, detail, code
		return false
	}
	target, err := agent.ParseServer(server)
	if err != nil {
		return fail(string(agent.ProbeConnect), err.Error(), 0)
	}
	if dataDir == "" {
		dataDir = agent.DefaultDataDir()
	}
	id, err := agent.LoadIdentity(dataDir)
	if err != nil {
		if errors.Is(err, agent.ErrNoIdentity) {
			return fail(string(agent.ProbeIdentity), fmt.Sprintf("数据目录 %s 里没有这台主机的身份文件", dataDir), 0)
		}
		return fail(string(agent.ProbeIdentity), err.Error(), 0)
	}
	res, err := agent.Probe(ctx, agent.ProbeOptions{
		Server:   target,
		Trust:    agent.TrustOptions{Pins: append([]string(nil), pins...), Insecure: insecure},
		Identity: id,
		Version:  rep.Version,
		Timeout:  timeout,
	})
	if err != nil {
		var pe *agent.ProbeError
		if errors.As(err, &pe) {
			return fail(string(pe.Class), pe.Detail, pe.Code)
		}
		return fail(string(agent.ProbeConnect), err.Error(), 0)
	}
	rep.MachineCode = res.MachineCode
	switch res.Mode {
	case agent.ProbeModeOK:
		rep.Probe, rep.Status = selfcheckProbeOK, res.Status
	default:
		rep.Probe = selfcheckProbeReachable
	}
	return true
}

// summary 是给人看的一句话。
func (r selfcheckReport) summary() string {
	head := fmt.Sprintf("版本 %s（%s/%s，协议 v%d）", r.Version, r.OS, r.Arch, r.Protocol)
	switch {
	case r.Class != "":
		return head + "；没有通过：" + r.Detail
	case r.Probe == selfcheckProbeOK:
		return head + fmt.Sprintf("；探测握手通过（服务端判定这台主机为 %s）", r.Status)
	case r.Probe == selfcheckProbeReachable:
		return head + "；服务端可达（它是不认识探测握手的旧版本，没有做进一步验证）"
	}
	return head + "；没有做探测握手"
}

// parseSelfcheck 从新程序的输出里取出结果行；没有结果行返回 ok=false。多行时取最后一行（防御性：前面可能有别的输出）。
func parseSelfcheck(out string) (selfcheckReport, bool) {
	var rep selfcheckReport
	found := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, selfcheckMarker) {
			continue
		}
		var r selfcheckReport
		if json.Unmarshal([]byte(strings.TrimPrefix(line, selfcheckMarker)), &r) == nil {
			rep, found = r, true
		}
	}
	return rep, found
}
