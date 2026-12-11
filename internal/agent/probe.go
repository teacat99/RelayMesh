package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 握手预演的 Agent 一侧（#336 / M3，Agent 升级改造 #333）。
//
// 升级最怕的是「新程序在这台机器上能跑，却连不上 Hub」——换上去之后才发现，就要重启、等 90 秒、回滚一遍。
// 预演把这类问题提到替换之前：升级前，Agent 让**新程序自己**对着 Hub 做一次探测握手（termproto.Hello.Probe）——
// 拨号、证书与指纹校验、代理、协议版本、身份签名、Hub 对这台主机的判定，全部用新程序自己的代码走一遍；
// Hub 一侧不登记这条连接、不顶掉 Agent 此刻在线的连接、不刷新主机记录（见 internal/terminal/handshake.go）。
//
// 兼容：只有 Hub 在挑战里声明了 termproto.CapProbe，才会发探测 Hello。旧版 Hub 不认识探测握手，会把任何 Hello 当成真 Agent
// 登记并顶掉在线连接，所以对旧 Hub 只验证到「拨号 + 证书 + 挑战 + 协议版本」就正常关闭（结果 ProbeModeReachable），绝不发 Hello。

// ProbeClass 是探测握手失败的类别：预演据此告诉管理员新程序到底卡在哪一步。
type ProbeClass string

const (
	// ProbeConnect：连不上——拨号、证书 / 指纹校验、代理、读不到挑战、握手中途断开或超时。
	ProbeConnect ProbeClass = "connect"
	// ProbeRejected：连上了，但被 Hub 拒绝——协议版本不兼容、身份签名或公钥不被接受、主机被停用 / 未知、限流，
	// 或入口被反向代理挡住（HTTP 403 / 404 / 429）。
	ProbeRejected ProbeClass = "rejected"
	// ProbeIdentity：这台主机的身份读不出来（由调用方在加载身份失败时使用；Probe 自己只收现成的身份）。
	ProbeIdentity ProbeClass = "identity"
)

// ProbeMode 说明探测握手验证到了哪一步。
type ProbeMode string

const (
	// ProbeModeOK：Hub 认识探测握手，且身份签名、协议版本、主机状态都通过。
	ProbeModeOK ProbeMode = "probe_ok"
	// ProbeModeReachable：旧版 Hub 不认识探测握手，只验证了拨号、证书、挑战与协议版本（没有发 Hello）。
	ProbeModeReachable ProbeMode = "reachable"
)

// ProbeOptions 是一次探测握手的参数。
type ProbeOptions struct {
	Server   ServerTarget
	Trust    TrustOptions
	Identity *Identity
	// Version / Rev 是自报的版本与代码指纹；空则取包级的 Version / Rev（与正式握手一致）。
	Version string
	Rev     string
	// Timeout 是整次探测的上限；零取 25 秒。
	Timeout time.Duration
}

// ProbeResult 是探测握手通过后的结果。
type ProbeResult struct {
	Mode ProbeMode
	// Status 是真握手会得到的 welcome 状态（enabled / pending）；只有 ProbeModeOK 才有。
	Status      string
	MachineCode string
}

// ProbeError 是探测握手的失败。Detail 是写给管理员看的完整原因；Code 是 Hub 的 WebSocket 关闭码
// 或入口 HTTP 状态映射出的关闭码（没有则为 0）。
type ProbeError struct {
	Class  ProbeClass
	Detail string
	Code   int
}

func (e *ProbeError) Error() string { return e.Detail }

// defaultProbeTimeout 是整次探测的默认上限：拨号最多 20 秒，其后还要来回两帧；比升级进程等新版本上线的时间短得多。
const defaultProbeTimeout = 25 * time.Second

func probeFail(class ProbeClass, code int, format string, args ...any) *ProbeError {
	return &ProbeError{Class: class, Code: code, Detail: fmt.Sprintf(format, args...)}
}

// probeReadFail 把读帧失败翻译成探测结果：对端用关闭码拒绝了是 Hub 的判定（rejected），其余（断开、超时）算连不上。
func probeReadFail(stage string, err error, timeout time.Duration) *ProbeError {
	if code := websocket.CloseStatus(err); code > 0 {
		return &ProbeError{Class: ProbeRejected, Code: int(code), Detail: describeClose(code)}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return probeFail(ProbeConnect, 0, "%s超时（%s 内没有等到服务端的应答）", stage, timeout.Round(time.Second))
	}
	return probeFail(ProbeConnect, 0, "%s失败: %s", stage, rootCause(err))
}

// Probe 对 Hub 做一次探测握手：用 o.Identity 的身份，走与正式连接完全相同的拨号路径（证书校验、指纹、代理、压缩协商）。
// 成功返回 ProbeResult；失败返回 *ProbeError。它不会让 Hub 看到「这台主机上线了」。
func Probe(ctx context.Context, o ProbeOptions) (ProbeResult, error) {
	if o.Identity == nil {
		return ProbeResult{}, probeFail(ProbeIdentity, 0, "缺少这台主机的身份")
	}
	if o.Server.URL == "" {
		return ProbeResult{}, probeFail(ProbeConnect, 0, "缺少服务端地址")
	}
	if err := o.Trust.Validate(o.Server); err != nil {
		return ProbeResult{}, probeFail(ProbeConnect, 0, "%s", err.Error())
	}
	version, rev := o.Version, o.Rev
	if version == "" {
		version = Version
	}
	if rev == "" {
		rev = Rev
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = defaultProbeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	code := o.Identity.MachineCode()

	ws, dres := dialHub(ctx, o.Server, o.Trust, version)
	if dres != nil {
		class := ProbeConnect
		if dres.code > 0 { // 入口 HTTP 403 / 404 / 429：连上了，但被服务端或它前面的反向代理拒绝
			class = ProbeRejected
		}
		return ProbeResult{}, &ProbeError{Class: class, Code: int(dres.code), Detail: dres.describe()}
	}
	defer ws.CloseNow()

	typ, data, err := ws.Read(ctx)
	if err != nil {
		return ProbeResult{}, probeReadFail("读取服务端挑战", err, timeout)
	}
	if typ != websocket.MessageText {
		return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：服务端的第一帧不是文本挑战")
	}
	var ch termproto.Challenge
	if json.Unmarshal(data, &ch) != nil || ch.T != termproto.TChallenge {
		return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：无法识别服务端的挑战")
	}
	if ch.V != termproto.ProtocolVersion {
		return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：协议版本不兼容（服务端 v%d，新程序 v%d），请升级服务端或换一个兼容的 Agent 版本", ch.V, termproto.ProtocolVersion)
	}
	nonce, err := termproto.DecodeKey(ch.Nonce, termproto.NonceSize)
	if err != nil {
		return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：挑战随机数格式不对")
	}

	// 旧版 Hub：不认识探测握手。到这里已经验证了拨号、证书、挑战与协议版本；不发 Hello，正常关闭。
	if !ch.Has(termproto.CapProbe) {
		_ = ws.Close(websocket.StatusNormalClosure, "probe: hub has no probe capability")
		return ProbeResult{Mode: ProbeModeReachable, MachineCode: code}, nil
	}

	meta := HostMeta(version, o.Identity.Kind)
	meta.Rev = rev
	raw, err := termproto.Marshal(termproto.Hello{
		T:     termproto.THello,
		V:     termproto.ProtocolVersion,
		Pub:   termproto.EncodeKey(o.Identity.Pub),
		Sig:   termproto.EncodeKey(termproto.SignChallenge(o.Identity.Priv, nonce)),
		Meta:  meta,
		Probe: true,
	})
	if err != nil {
		return ProbeResult{}, probeFail(ProbeConnect, 0, "无法编码探测握手: %s", err.Error())
	}
	if err := ws.Write(ctx, websocket.MessageText, raw); err != nil {
		return ProbeResult{}, probeReadFail("发送探测握手", err, timeout)
	}

	typ, data, err = ws.Read(ctx)
	if err != nil {
		return ProbeResult{}, probeReadFail("等待服务端对探测握手的应答", err, timeout)
	}
	if typ != websocket.MessageText {
		return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：无法识别服务端对探测握手的应答")
	}
	kind, _ := termproto.ParseType(data)
	switch kind {
	case termproto.TProbeOK:
		var ok termproto.ProbeOK
		if json.Unmarshal(data, &ok) != nil {
			return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：无法解析服务端的探测应答")
		}
		if ok.MachineCode != code {
			return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：服务端算出的机器码与本机不一致（本机 %s），疑似协议版本不匹配", code)
		}
		if ok.Status != termproto.WelcomeEnabled && ok.Status != termproto.WelcomePending {
			return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：服务端返回了未知的状态 %q", ok.Status)
		}
		_ = ws.Close(websocket.StatusNormalClosure, "")
		return ProbeResult{Mode: ProbeModeOK, Status: ok.Status, MachineCode: code}, nil
	case termproto.TWelcome:
		// Hub 声明了探测能力，却把它当成了真握手：这条连接此刻可能已被登记。如实报告，不假装通过。
		return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：服务端声明了探测握手，却把它当成了真正的上线（welcome）——服务端的探测实现有问题")
	}
	return ProbeResult{}, probeFail(ProbeRejected, 0, "握手失败：无法识别服务端对探测握手的应答")
}

// dialHub 拨号到 Hub 的 Agent 入口。正式连接（connectOnce）与探测握手（Probe）共用这一条路径：
// 证书校验、指纹、代理、压缩协商与 User-Agent 都一样，所以探测能暴露的拨号问题与正式连接一模一样。
// 失败时返回的 connResult 已经按 HTTP 状态码翻译好了原因与重试类别。
func dialHub(ctx context.Context, server ServerTarget, trust TrustOptions, version string) (*websocket.Conn, *connResult) {
	client, err := trust.HTTPClient(server)
	if err != nil {
		return nil, &connResult{err: err}
	}

	dialCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	ws, resp, err := websocket.Dial(dialCtx, server.URL, &websocket.DialOptions{
		HTTPClient:   client,
		Subprotocols: []string{termproto.SubprotocolAgent},
		// 会话输出重复度高，压缩比实测 5~7 倍、约 9 ms/MiB；Hub 不支持（旧版）时不会协商成功，自动不压缩。
		CompressionMode: websocket.CompressionContextTakeover,
		HTTPHeader:      http.Header{"User-Agent": []string{"relaymesh-agent/" + version}},
	})
	cancel()
	if err != nil {
		res := classifyDialError(resp, err)
		return nil, &res
	}
	ws.SetReadLimit(64 << 10)
	return ws, nil
}
