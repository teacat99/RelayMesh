package terminal

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// ---------- 预认证限流 ----------

// 预认证阶段（尚未证明身份的连接）的速率上限：每个来源地址每分钟允许新建的握手数。
// 并发上限见 termproto.MaxPreAuthConns / MaxPreAuthPerIP。
const preAuthRatePerMinute = 60

// 预认证排队（#398）。并发名额（全局 / 单来源地址）满时，请求不再立刻吃 429，而是进队列最多等 defaultPreAuthQueueWait，
// 等到空位（先进先出）再放行。
//
// 为什么要排队：生产上十几台主机的来源地址相同（Hub 前面有一跳把来源改写了，Hub 看不到真实来源），Hub 一重启它们同秒重连，
// 单来源 4 个并发名额只放得进 4 台，其余吃 429；Agent 对 429 按设计「慢重试」（60～120 秒），表现为每次热更后主机离线一两分钟。
// 握手本身只要几十到几百毫秒，把突发排开几秒就都能过。
//
// 防护一个都没有放松：并发上限（4 / 16）、每分钟 60 个的速率上限照旧；速率超限不排队（等也没用）；
// 排队者总数封顶（preAuthQueueMax），单个来源占的队位也封顶（preAuthQueuePerIP），超过的仍立刻 429；
// 等不到、客户端中途断开、Hub 关闭都按拒绝处理，不占名额。这是 Hub 侧的行为：Agent 与 termproto 一字不动。
//
// 等待期限为什么是 8 秒：名额是从「接受连接」一直占到「写出 Welcome」才释放的，里面包着一个跨公网的往返和数据库的活，
// 一个名额要占约 0.3～0.6 秒；单来源 4 个名额，一批 20 台主机排完要 2.5～3 秒，队尾的等待要接近这个数；
// 再留出余量给更多主机、更慢的链路。Agent 一侧拨号的整体期限是 20 秒（见 internal/agent 的 dialHub），8 秒排在它里面绰绰有余。
// 取小了（原先估的 3 秒）队尾会擦着期限被拒，429 又会把它变回 60～120 秒的慢重试，等于没修。
// 容量上限：单来源 4 个在办 + 32 个排队 = 36 台主机同时涌来仍能全部放行；更大的车队要先调 preAuthQueuePerIP。
const (
	defaultPreAuthQueueWait = 8 * time.Second
	preAuthQueueMax         = 64
	preAuthQueuePerIP       = 32
	// preAuthLogEvery 是「握手被并发上限拒绝」日志的窗口：窗口里第一次立刻记一行，其余合并成窗口结束时的一行汇总。
	preAuthLogEvery = 10 * time.Second
)

type rateWindow struct {
	start time.Time
	n     int
}

// preAuthWaiter 是队列里的一个等待者。granted 由 preAuthLimiter.mu 保护；ready 在被放行时关闭。
type preAuthWaiter struct {
	ip      string
	ready   chan struct{}
	granted bool
}

// preAuthLimiter 限制未认证连接对服务端资源的占用：全局与单 IP 并发、单 IP 新建速率；并发名额满时按先进先出排队（见上）。
// 通用入口对任何人开放，这是它不被廉价 DDoS 的第一道防线（第二道是 8 KiB 首帧上限与 10 秒握手期限）。
type preAuthLimiter struct {
	mu    sync.Mutex
	now   func() time.Time
	total int
	perIP map[string]int
	rate  map[string]*rateWindow

	// 上限与排队参数：生产用 termproto 与本文件的常量，字段只是为了让测试不必真开十几条连接、真等几秒。
	maxConns   int
	maxPerIP   int
	ratePerMin int
	queueWait  time.Duration // <= 0：不排队（并发满立刻拒绝，等同旧行为）
	queueMax   int
	queuePerIP int

	queue       []*preAuthWaiter
	queuedPerIP map[string]int

	logMu        sync.Mutex // 拒绝日志的限频，与 mu 分开，避免在持有 mu 时写日志
	logEvery     time.Duration
	lastRejectAt time.Time
	suppressed   int
	flushTimer   *time.Timer // 窗口里有被合并的拒绝时挂着，窗口结束补一行汇总（见 noteBusy）
}

// newPreAuthLimiter 的 queueWait：0 取默认（8 秒），负数关闭排队。
func newPreAuthLimiter(now func() time.Time, queueWait time.Duration) *preAuthLimiter {
	if queueWait == 0 {
		queueWait = defaultPreAuthQueueWait
	}
	return &preAuthLimiter{
		now: now, perIP: make(map[string]int), rate: make(map[string]*rateWindow),
		maxConns: termproto.MaxPreAuthConns, maxPerIP: termproto.MaxPreAuthPerIP, ratePerMin: preAuthRatePerMinute,
		queueWait: queueWait, queueMax: preAuthQueueMax, queuePerIP: preAuthQueuePerIP,
		queuedPerIP: make(map[string]int),
		logEvery:    preAuthLogEvery,
	}
}

// roomLocked 报告 ip 现在能不能立刻占一个名额（全局与单来源的并发上限都没到）。调用方持有 l.mu。
func (l *preAuthLimiter) roomLocked(ip string) bool {
	return l.total < l.maxConns && l.perIP[ip] < l.maxPerIP
}

// preAuthResult 是 acquire 的结论。只有 preAuthAdmitted 占用了名额（调用方必须在握手结束或失败后 release 一次），其余都不占。
type preAuthResult int

const (
	preAuthAdmitted    preAuthResult = iota // 放行（可能排过队）
	preAuthRateLimited                      // 这个来源每分钟的新建握手数超了：不排队，等也没用
	preAuthBusy                             // 并发名额满，且没排上队（队列关闭 / 队满 / 单来源占满队位）或排队等到期限也没等到
	preAuthCanceled                         // 排队期间请求自己断开了，或 Hub 在关闭
)

// acquire 尝试占用一个预认证名额。
//
// 速率超限立刻拒绝；并发名额有空位立刻放行；并发满时进队列等（见上方常量说明）。waited 是在队列里等了多久（没排过队为 0），供日志用。
func (l *preAuthLimiter) acquire(ctx context.Context, ip string) (res preAuthResult, waited time.Duration) {
	l.mu.Lock()
	now := l.now()
	if len(l.rate) > 4096 {
		for k, w := range l.rate {
			if now.Sub(w.start) >= time.Minute {
				delete(l.rate, k)
			}
		}
	}
	w := l.rate[ip]
	if w == nil || now.Sub(w.start) >= time.Minute {
		w = &rateWindow{start: now}
		l.rate[ip] = w
	}
	if w.n >= l.ratePerMin {
		l.mu.Unlock()
		return preAuthRateLimited, 0
	}
	if l.roomLocked(ip) {
		w.n++
		l.total++
		l.perIP[ip]++
		l.mu.Unlock()
		return preAuthAdmitted, 0
	}
	// 并发名额满：能排队就排，排不上（关闭、队满、单来源占满队位）立刻拒绝。
	if l.queueWait <= 0 || len(l.queue) >= l.queueMax || l.queuedPerIP[ip] >= l.queuePerIP {
		l.mu.Unlock()
		return preAuthBusy, 0
	}
	w.n++ // 排队的尝试也算一次握手尝试，速率上限对它同样生效
	wt := &preAuthWaiter{ip: ip, ready: make(chan struct{})}
	l.queue = append(l.queue, wt)
	l.queuedPerIP[ip]++
	l.mu.Unlock()

	start := time.Now()
	timer := time.NewTimer(l.queueWait)
	defer timer.Stop()
	timedOut := false
	select {
	case <-wt.ready:
		return preAuthAdmitted, time.Since(start)
	case <-timer.C:
		timedOut = true
	case <-ctx.Done():
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if wt.granted {
		// 与放行同时发生：名额已经记在这个来源上，当作成功，调用方照常 release（连接大概率已断，Accept 会失败后走同一条释放路径）。
		return preAuthAdmitted, time.Since(start)
	}
	l.dropWaiterLocked(wt)
	if timedOut {
		return preAuthBusy, time.Since(start)
	}
	return preAuthCanceled, time.Since(start)
}

// dropWaiterLocked 把等待者从队列里摘掉。调用方持有 l.mu。
func (l *preAuthLimiter) dropWaiterLocked(wt *preAuthWaiter) {
	for i, q := range l.queue {
		if q == wt {
			l.queue = append(l.queue[:i], l.queue[i+1:]...)
			break
		}
	}
	l.unqueueIPLocked(wt.ip)
}

func (l *preAuthLimiter) unqueueIPLocked(ip string) {
	if n := l.queuedPerIP[ip]; n <= 1 {
		delete(l.queuedPerIP, ip)
	} else {
		l.queuedPerIP[ip] = n - 1
	}
}

// grantLocked 把空出来的名额按先进先出交给队列里的等待者：来源自己的并发名额满了的等待者被跳过（不堵住后面的人），
// 全局名额占满就停。调用方持有 l.mu。
func (l *preAuthLimiter) grantLocked() {
	for i := 0; i < len(l.queue) && l.total < l.maxConns; {
		wt := l.queue[i]
		if l.perIP[wt.ip] >= l.maxPerIP {
			i++
			continue
		}
		l.queue = append(l.queue[:i], l.queue[i+1:]...)
		l.unqueueIPLocked(wt.ip)
		l.total++
		l.perIP[wt.ip]++
		wt.granted = true
		close(wt.ready)
	}
}

func (l *preAuthLimiter) release(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total > 0 {
		l.total--
	}
	if n := l.perIP[ip]; n <= 1 {
		delete(l.perIP, ip)
	} else {
		l.perIP[ip] = n - 1
	}
	l.grantLocked()
}

// queueLen 返回当前排队的人数（测试与诊断用）。
func (l *preAuthLimiter) queueLen() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.queue)
}

// noteBusy 在因并发名额满而 429 之前调用：把「排过队仍被拒」与「队满被拒」写进日志。一个窗口（logEvery，十秒）里第一次被拒
// 立刻记一行；窗口里其余的只计数，窗口结束时补一行汇总——不补的话，最后一批被合并的拒绝永远等不到「下一条日志」来带出个数
// （实验里一次 5 台被拒只留下 1 行）。热更后翻日志就能分清「排开了」与「真的堵住了」、堵了多少，攻击期间一个窗口最多两行、不刷屏。
// 队列关闭时（测试）不记。
func (l *preAuthLimiter) noteBusy(ip string, waited time.Duration) {
	if l.queueWait <= 0 {
		return
	}
	l.logMu.Lock()
	now := time.Now()
	if since := now.Sub(l.lastRejectAt); since < l.logEvery {
		l.suppressed++
		if l.flushTimer == nil {
			l.flushTimer = time.AfterFunc(l.logEvery-since, l.flushSuppressed)
		}
		l.logMu.Unlock()
		return
	}
	l.lastRejectAt = now
	l.logMu.Unlock()
	why := fmt.Sprintf("排队等了 %v 仍没有空位", waited.Round(time.Millisecond))
	if waited <= 0 {
		why = "排队人数已满，没有排队"
	}
	log.Printf("[terminal] Agent 握手被预认证并发上限拒绝（来源 %s，%s）", ip, why)
}

// flushSuppressed 在日志窗口结束时把窗口里被合并的拒绝次数补记成一行。
func (l *preAuthLimiter) flushSuppressed() {
	l.logMu.Lock()
	n := l.suppressed
	l.suppressed = 0
	l.flushTimer = nil
	l.logMu.Unlock()
	if n > 0 {
		log.Printf("[terminal] Agent 握手被预认证并发上限拒绝：上一条日志之后的 %v 内另有 %d 次被拒，没有逐条记录", l.logEvery, n)
	}
}

// probeRatePerMinute 是每台机器（机器码）每分钟允许的探测握手数：一次升级只探一次，留出少量重试。
// 探测要先过签名验证才会计数，所以攻击者没有私钥就走不到这里；这道限流防的是「持有合法私钥的一方」写出失控的循环。
const probeRatePerMinute = 6

// probeLimiter 按机器码限制探测握手（#336）的频率。
type probeLimiter struct {
	mu   sync.Mutex
	now  func() time.Time
	rate map[string]*rateWindow
}

func newProbeLimiter(now func() time.Time) *probeLimiter {
	return &probeLimiter{now: now, rate: make(map[string]*rateWindow)}
}

func (l *probeLimiter) allow(code string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.rate) > 4096 {
		for k, w := range l.rate {
			if now.Sub(w.start) >= time.Minute {
				delete(l.rate, k)
			}
		}
	}
	w := l.rate[code]
	if w == nil || now.Sub(w.start) >= time.Minute {
		w = &rateWindow{start: now}
		l.rate[code] = w
	}
	if w.n >= probeRatePerMinute {
		return false
	}
	w.n++
	return true
}

// ---------- Agent 入口 ----------

var errHandshake = errors.New("invalid handshake")

// handshakeVerdict 是验完身份之后、按主机状态做出的分流决定。
// 真握手与探测握手（#336）共用同一个判断函数：「探测说能连上」与「真连接会怎样」不可能出现两套规则。
type handshakeVerdict int

const (
	verdictEnabled     handshakeVerdict = iota // 已启用（持久或临时启用）：上线
	verdictPending                             // 发现窗口内的未知主机：进入待启用列表
	verdictKeyMismatch                         // 机器码对应了另一把公钥：只可能是数据损坏或恶意构造
	verdictDisabled                            // 主机被停用 / 忽略
	verdictUnknown                             // 未知机器码且发现窗口已关闭
)

// classifyHandshake 不改变任何状态（临时启用过期时清掉过期项，与真握手一致）。
func (h *Hub) classifyHandshake(rec *model.TerminalHost, code string, pub ed25519.PublicKey, pubB64 string, now time.Time) handshakeVerdict {
	switch {
	case rec != nil && rec.PublicKey != pubB64:
		return verdictKeyMismatch
	case rec != nil && rec.Status == termproto.HostStatusEnabled:
		return verdictEnabled
	case rec != nil:
		return verdictDisabled
	}
	if _, ok := h.temps.lookup(code, pub, now); ok {
		return verdictEnabled
	}
	if !h.disc.active(now) {
		return verdictUnknown
	}
	return verdictPending
}

// rejectFor 是「这次握手不会上线」的几种结论对应的关闭码与原因（真握手与探测握手共用）。
func rejectFor(v handshakeVerdict) (websocket.StatusCode, string) {
	switch v {
	case verdictKeyMismatch:
		return termproto.CloseDisabled, "rejected"
	case verdictDisabled:
		return termproto.CloseDisabled, "host disabled"
	default:
		return termproto.CloseUnknownMachine, "unknown machine"
	}
}

// answerProbe 回答一次探测握手（#336，升级器在替换程序之前的预演）。身份与协议版本已由 challengeAndHello 验过；
// 这里只告诉对方「真握手会得到什么」：通过就回 ProbeOK，不通过就用与真握手相同的关闭码拒绝。
//
// 它**不登记连接、不顶掉同一机器码的在线连接**（所以预演不会把还在工作的旧进程踢下线）、不刷新主机记录、不动待启用列表、不触发升级收尾。
func (h *Hub) answerProbe(ws *websocket.Conn, code string, verdict handshakeVerdict, host string) {
	if !h.probes.allow(code) {
		closeAsync(ws, termproto.CloseRateLimited, "probe rate limited")
		return
	}
	var status string
	switch verdict {
	case verdictEnabled:
		status = termproto.WelcomeEnabled
	case verdictPending:
		status = termproto.WelcomePending
	default:
		closeCode, reason := rejectFor(verdict)
		closeAsync(ws, closeCode, reason)
		return
	}
	// 与真握手相同：总闸在握手进行中被关了，就不要再说「能连上」。
	if h.isGateClosedNow() {
		closeAsync(ws, termproto.CloseGateClosed, "terminal disabled")
		return
	}
	msg, err := termproto.Marshal(termproto.ProbeOK{T: termproto.TProbeOK, Status: status, MachineCode: code})
	if err != nil {
		closeAsync(ws, websocket.StatusInternalError, "internal error")
		return
	}
	ctx, cancel := context.WithTimeout(h.ctx, h.opts.HandshakeTimeout)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageText, msg); err != nil {
		closeAsync(ws, websocket.StatusGoingAway, "probe write failed")
		return
	}
	log.Printf("[terminal] 探测握手通过 (%s, %s)：状态 %s", code, host, status)
	closeAsync(ws, websocket.StatusNormalClosure, "probe ok")
}

// closeAsync 异步关闭连接：握手失败的对端可能永远不回应，不能让处理协程（和预认证名额）为此被占住。
func closeAsync(ws *websocket.Conn, code websocket.StatusCode, reason string) {
	go func() { _ = ws.Close(code, reason) }()
}

func (h *Hub) policy() termproto.Policy {
	// 不再下发固定的「断开多久回收」：生命周期由主机默认（Policy.IdleSec，policyFor 填入）与会话各自的设置决定。
	return termproto.Policy{
		Terminal:    true,
		MaxSessions: termproto.MaxSessionsPerHost,
	}
}

// policyFor 是下发给某台主机 Agent 的完整策略：基础策略 + 记录策略。
// 记录策略只会让主机本机配置更严格：全局关闭、保留天数与大小上限、以及该主机被管理员单独关闭记录。
func (h *Hub) policyFor(ctx context.Context, code string) termproto.Policy {
	p := h.policy()
	p.RecOff = h.opts.RecordOff
	p.RecRetentionDays = h.recordRetentionDays(ctx)
	p.RecSessionMB = h.opts.RecordSessionMB
	p.RecHostMB = h.opts.RecordHostMB
	p.RecMaxLines = h.termPrefs(ctx).RecordMaxLines
	p.RecEnc = h.recEncPolicy()
	if rec, err := h.store.GetTerminalHost(ctx, code); err == nil && rec != nil {
		if rec.RecOff {
			p.RecOff = true
		}
		p.IdleSec = termproto.ClampIdle(rec.IdleSec)
	}
	return p
}

// recEncPolicy 是下发给主机的记录加密接收方（#329 第 2 期）：只有开关开着且密钥可用时才有值，
// 此后主机新写入的记录事件用它的公钥封存，只有本 Hub 的私钥解得开。没有值就是不要求加密（旧记录与旧主机照常）。
func (h *Hub) recEncPolicy() *termproto.RecEnc {
	r, ok := h.opts.RecordKeeper.Recipient()
	if !ok {
		return nil
	}
	return &termproto.RecEnc{KID: recordcrypt.KIDHex(r.KID), Pub: base64.StdEncoding.EncodeToString(r.Pub[:])}
}

// handleAgentWS 是 Agent 的通用入口 GET /api/v1/terminal/agent/ws。
//
// 该入口不要求任何事先配置的凭据（机器身份由私钥签名证明），因此所有防护都在「证明身份之前」就位：
// 总闸 → 拒绝任何带 Origin 的请求（浏览器页面不得冒充 Agent）→ 预认证并发/速率上限 → 8 KiB 首帧 → 10 秒握手期限 →
// 挑战应答验签 → 按主机状态分流（已启用 / 临时启用 / 发现窗口内的待启用 / 其余一律拒绝）。
func (h *Hub) handleAgentWS(c *gin.Context) {
	r := c.Request
	ip := c.ClientIP()

	if !h.gate.Evaluate(r.Context()).Open {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if r.Header.Get("Origin") != "" {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	release, tracked := h.track()
	if !tracked {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	defer release()

	// 并发名额满时在这里排队（#398）：请求自己断开、或 Hub 开始关停（bgCtx 在 Shutdown 一开头就取消）都要立刻放弃等待，
	// 排队的请求持有着 track() 的登记，不放弃的话会拖住关停。
	acqCtx, stopAcq := context.WithCancel(r.Context())
	stopOnHubClose := context.AfterFunc(h.bgCtx, stopAcq)
	res, waited := h.pre.acquire(acqCtx, ip)
	stopOnHubClose()
	stopAcq()
	if res != preAuthAdmitted {
		status := http.StatusTooManyRequests
		switch res {
		case preAuthBusy:
			h.pre.noteBusy(ip, waited)
		case preAuthCanceled:
			// 客户端自己断开了（状态码没人看），或 Hub 正在关闭：按「服务暂不可用」答复，让 Agent 走普通重连，
			// 而不是吃到 429 触发的「慢重试」（60～120 秒）——Hub 重启时排着队的那批正是最需要尽快重连的。
			status = http.StatusServiceUnavailable
		}
		c.AbortWithStatus(status)
		return
	}
	if waited >= 500*time.Millisecond {
		log.Printf("[terminal] Agent 握手在预认证队列里等了 %v 后放行（来源 %s）", waited.Round(time.Millisecond), ip)
	}
	slotHeld := true
	releaseSlot := func() {
		if slotHeld {
			slotHeld = false
			h.pre.release(ip)
		}
	}
	defer releaseSlot()

	ws, err := websocket.Accept(c.Writer, r, &websocket.AcceptOptions{
		Subprotocols:       []string{termproto.SubprotocolAgent},
		InsecureSkipVerify: true, // 上面已拒绝任何带 Origin 的请求
		// 与浏览器那条链路同理（见 attach.go）：Agent 把会话输出推给 Hub，小带宽 / 上行有限时压缩能缩短到约五分之一。
		// 由 Agent 在拨号时提出，旧版 Agent 不提就不会启用，所以新旧版本互相兼容。读取上限按解压后的字节数算，
		// 认证前对端发来的压缩帧同样受 MaxPreAuthFrame 约束（库里 limitReader 包在解压器外面），不会有解压炸弹。
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		return
	}
	ws.SetReadLimit(termproto.MaxPreAuthFrame)

	pub, meta, probe, nonceOK := h.challengeAndHello(ws)
	if !nonceOK {
		h.audit.recordLimited(h.ctx, ip, auditEvent{Event: EvAgentHandshakeBad, Result: ResultFail, IP: ip})
		closeAsync(ws, termproto.CloseInvalidHandshake, "invalid handshake")
		return
	}

	code := termproto.MachineCode(pub)
	pubB64 := termproto.EncodeKey(pub)
	now := h.now()

	rec, err := h.store.GetTerminalHost(h.ctx, code)
	if err != nil {
		log.Printf("[terminal] 读取主机记录失败: %v", err)
		closeAsync(ws, websocket.StatusInternalError, "internal error")
		return
	}

	verdict := h.classifyHandshake(rec, code, pub, pubB64, now)
	if verdict == verdictKeyMismatch {
		// 机器码由公钥派生，同一机器码对应不同公钥只可能是数据损坏或恶意构造：一律拒绝（探测握手同样记录）。
		h.audit.recordLimited(h.ctx, code, auditEvent{Event: EvAgentHandshakeBad, Result: ResultDeny, IP: ip, MachineCode: code, Detail: "public key mismatch"})
	}
	if probe {
		h.answerProbe(ws, code, verdict, meta.Host)
		return
	}

	switch verdict {
	case verdictEnabled:
		h.bringOnline(ws, code, pub, meta, ip, releaseSlot)
	case verdictPending:
		h.enterPending(ws, code, pub, meta, ip, releaseSlot)
	default:
		closeCode, reason := rejectFor(verdict)
		closeAsync(ws, closeCode, reason)
	}
}

// challengeAndHello 发出挑战并读取、验证 Hello。返回的 meta 已净化；probe 为 true 表示对端要的是探测握手（见 Hello.Probe）。
// 挑战里声明了本 Hub 认识探测握手（CapProbe）：旧版 Agent 与旧版探测方都会忽略不认识的字段，所以这是向后兼容的。
func (h *Hub) challengeAndHello(ws *websocket.Conn) (pub ed25519.PublicKey, meta termproto.Meta, probe, ok bool) {
	nonce, err := termproto.NewNonce()
	if err != nil {
		return nil, termproto.Meta{}, false, false
	}
	chal, err := termproto.Marshal(termproto.Challenge{
		T: termproto.TChallenge, V: termproto.ProtocolVersion, Nonce: termproto.EncodeKey(nonce),
		Caps: []string{termproto.CapProbe},
	})
	if err != nil {
		return nil, termproto.Meta{}, false, false
	}

	ctx, cancel := context.WithTimeout(h.ctx, h.opts.HandshakeTimeout)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageText, chal); err != nil {
		return nil, termproto.Meta{}, false, false
	}
	typ, data, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageText {
		return nil, termproto.Meta{}, false, false
	}
	var hello termproto.Hello
	if json.Unmarshal(data, &hello) != nil || hello.T != termproto.THello {
		return nil, termproto.Meta{}, false, false
	}
	pub, sig, err := hello.Decode()
	if err != nil {
		return nil, termproto.Meta{}, false, false
	}
	if !termproto.VerifyChallenge(pub, nonce, sig) {
		return nil, termproto.Meta{}, false, false
	}
	return pub, hello.Meta.Sanitized(), hello.Probe, true
}

// bringOnline 让一个已启用（持久或临时）的 Agent 上线并进入读循环。
func (h *Hub) bringOnline(ws *websocket.Conn, code string, pub ed25519.PublicKey, meta termproto.Meta, ip string, releaseSlot func()) {
	a := newAgentConn(h, ws, code, pub, meta, ip)
	a.enabled = true
	onClose := func() {
		h.unregisterAgent(a)
		if a.temp {
			h.temps.setOnline(code, false, nil, "", h.now())
		}
	}

	welcome := termproto.Welcome{T: termproto.TWelcome, Status: termproto.WelcomeEnabled, MachineCode: code, Policy: h.policyFor(h.ctx, code)}
	if err := a.writeJSON(welcome); err != nil {
		a.cleanup(onClose)
		return
	}
	if hook := h.afterWelcomeHook.Load(); hook != nil {
		(*hook)(code)
	}
	ws.SetReadLimit(termproto.MaxControlFrame)
	releaseSlot()

	now := h.now()
	if a.temp {
		if !h.temps.setOnline(code, true, &meta, ip, now) {
			// 临时启用在握手与上线之间过期：按未知主机处理。
			a.closeWith(termproto.CloseUnknownMachine, "temporary enablement expired")
			a.cleanup(onClose)
			return
		}
	} else if err := h.store.TouchTerminalHost(h.ctx, code, store.TerminalHostSeen{
		Hostname: meta.Host, OS: meta.OS, Arch: meta.Arch, AgentVersion: meta.Ver, AgentRev: meta.Rev, Env: meta.Env, Prov: meta.Prov, Privilege: meta.Priv, IP: ip, At: now,
	}); err != nil && !errors.Is(err, store.ErrTerminalHostNotFound) {
		log.Printf("[terminal] 刷新主机在线信息失败 (%s): %v", code, err)
	}
	a.mu.Lock()
	a.seenStamp = now // 握手刚写过「最后在线」，在线期间的节流刷新从这里算起（stampSeen）
	a.mu.Unlock()
	if !a.temp {
		// 升级窗口开着时，主机带着不同的版本回来了：升级已经完成，窗口随之关闭；
		// 在 Web 上发起的升级请求也在这里收尾（版本变了 → 完成；版本没变但带回了回滚 / 失败记录 → 失败）。
		h.upgradeSeen(code, meta)
	}

	if old := h.registerAgent(a); old != nil {
		old.closeWith(termproto.CloseSuperseded, "superseded by a newer connection")
	}
	// welcome 里的策略是登记之前取的快照：它写出之后到登记完成之前发生的策略变更（管理员刚改了生命周期、记录策略……）
	// 既不在 welcome 里，推送又只会发给已登记的连接，这条新连接会一直拿着旧策略（#216）。登记之后再算一次，不同就补推。
	// 这个顺序没有缺口：登记之前的变更库里已经有了，这里读得到；登记之后的变更，它自己的推送找得到这条连接。
	if fresh := h.policyFor(h.ctx, code); !fresh.Equal(welcome.Policy) {
		_ = a.writeJSON(termproto.PolicyMsg{T: termproto.TPolicy, Policy: fresh})
	}
	// 注册之后再复核一次：若 Hub 此刻已开始关闭或总闸已翻转，不让这个连接漏网。
	if h.isGateClosedNow() {
		a.closeWith(termproto.CloseGateClosed, "terminal disabled")
	}
	h.audit.recordLimited(h.ctx, code, auditEvent{Event: EvAgentConnected, IP: ip, MachineCode: code, Detail: meta.Host})
	a.serve(onClose)
}

// enterPending 让发现窗口内的未知 Agent 进入待启用列表，并保持连接等待管理员处理。
func (h *Hub) enterPending(ws *websocket.Conn, code string, pub ed25519.PublicKey, meta termproto.Meta, ip string, releaseSlot func()) {
	a := newAgentConn(h, ws, code, pub, meta, ip)
	entry := &pendingEntry{Code: code, PubKey: pub, Meta: meta, IP: ip, agent: a}
	created, superseded, err := h.pending.add(entry)
	if err != nil {
		closeAsync(ws, termproto.CloseRateLimited, "pending list full")
		return
	}
	if superseded != nil {
		superseded.closeWith(termproto.CloseSuperseded, "superseded by a newer connection")
	}
	onClose := func() {
		h.pending.markOffline(code, a)
		h.unregisterAgent(a) // 连接在被启用后才断开时，它已被登记为在线 Agent
		if a.temp {
			h.temps.setOnline(code, false, nil, "", h.now())
		}
	}

	welcome := termproto.Welcome{T: termproto.TWelcome, Status: termproto.WelcomePending, MachineCode: code, Policy: termproto.Policy{Terminal: true}}
	if err := a.writeJSON(welcome); err != nil {
		a.cleanup(onClose)
		return
	}
	releaseSlot()
	if created {
		h.audit.recordLimited(h.ctx, ip, auditEvent{Event: EvHostPending, IP: ip, MachineCode: code, Detail: meta.Host})
	}
	a.serve(onClose)
}

func (h *Hub) isGateClosedNow() bool {
	return !h.gate.Evaluate(h.ctx).Open
}
