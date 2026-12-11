package terminal

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agentrev"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimver"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// ---------- 垫片与桥的管理（#384 二期）----------
//
// Hub 替你在主机上核对、安装、更新、回退「官方 SDK 桥」，并在需要时安装垫片本身。全部经 ExecService（见 sdk_bridge_exec.go），
// 命令是 Hub 固定生成的（见 sdk_bridge_cmd.go）。这里是管理者：每台主机一份内存状态（状态缓存、进行中的探测、最近一次操作），
// 不落库——Hub 重启后界面会重新核对一次，主机上的运行不受影响。

// 审计事件：人在界面上点了核对 / 安装 / 回退 / 装垫片。命令本身的执行还会有 exec_* 审计（调用方是「SDK 桥管理」）。
const (
	EvSDKCheck       = "sdk_bridge_check"
	EvSDKInstall     = "sdk_bridge_install"
	EvSDKRollback    = "sdk_bridge_rollback"
	EvSDKShimInstall = "sdk_shim_install"
	// EvSDKSessions：人在 SDK 页「会话」栏里触发的一次主机上的会话查询（只读，#406）；只记结果条数与错误码，不含目录与任何会话内容。
	EvSDKSessions = "sdk_sessions_list"
)

func sdkAuditEvent(kind string) string {
	switch kind {
	case sdkOpCheck:
		return EvSDKCheck
	case sdkOpInstall:
		return EvSDKInstall
	case sdkOpRollback:
		return EvSDKRollback
	case sdkKindSessions:
		return EvSDKSessions
	}
	return EvSDKShimInstall
}

const (
	// sdkStatusTTL 是状态缓存的有效期：页面反复打开不会反复在主机上执行命令。
	sdkStatusTTL = 60 * time.Second
	// sdkRefreshGap 是同一台主机两次「手动刷新」的最小间隔，防止点击连发。
	sdkRefreshGap = 10 * time.Second
	// sdkProbeWaitSec / sdkProbeTimeout：状态探测同步等多久、命令最长跑多久（秒）。
	sdkProbeWaitSec = 20
	sdkProbeTimeout = 30
	// sdkOpWait 是 REST 提交「核对」后同步等多久；没完成就返回「进行中」，界面轮询。
	// 安装 / 回退 / 装垫片耗时长得多，只等一小会儿（见 sdkWaitFor）。
	sdkOpWait       = 25 * time.Second
	sdkInstallWait  = 3 * time.Second
	sdkRollbackWait = 10 * time.Second
	sdkShimWait     = 5 * time.Second
	// sdkPollSec 是任务驱动协程每轮向 Exec 询问的等待秒数（运行结束时会立刻返回）。
	sdkPollSec = 3
	// sdkApprovalSlack 是批准有效期之外多给的宽限。
	sdkApprovalSlack = 30 * time.Second
	// sdkJobKeep 是已结束的任务在内存里保留多久：界面刷新后仍能看到上一次的结果。
	sdkJobKeep = 30 * time.Minute
)

// sdkOpTimeout 是各种操作的命令超时（秒）。
func sdkOpTimeout(kind string) int {
	switch kind {
	case sdkOpCheck:
		return 90
	case sdkOpInstall:
		return 900
	case sdkOpRollback:
		return 60
	case sdkOpShimInstall:
		return 300
	case sdkKindSessions:
		return sdkSessionsTimeout
	}
	return sdkProbeTimeout
}

// sdkKindStatus 是状态探测任务的种类（不是用户可点的操作，不在 sdkOp* 里）。
const sdkKindStatus = "status"

// 任务状态（SDKJobView.State）。
const (
	sdkJobPending   = "pending"   // 在等批准
	sdkJobRunning   = "running"   // 在主机上运行
	sdkJobSucceeded = "succeeded" // 成功（含「已是最新，无需安装」）
	sdkJobFailed    = "failed"
)

// ---------- 视图 ----------

// SDKJobView 是一次操作的进展与结果。
type SDKJobView struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	State      string     `json:"state"`
	RunID      string     `json:"run_id,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Phase      string     `json:"phase,omitempty"`
	Message    string     `json:"message"`
	Next       string     `json:"next,omitempty"`
	Code       string     `json:"code,omitempty"`

	Progress *SDKProgressView `json:"progress,omitempty"`
	Check    *SDKCheckView    `json:"check,omitempty"`
	Install  *SDKInstallView  `json:"install,omitempty"`
	Rollback *SDKRollbackView `json:"rollback,omitempty"`
}

// SDKShimInstallView 说明「安装垫片」这个动作现在能不能用。
type SDKShimInstallView struct {
	Available  bool   `json:"available"`
	HubVersion string `json:"hub_version"`
	Reason     string `json:"reason,omitempty"`
}

// SDKHostView 是界面上一台主机的一张卡片的全部内容。
type SDKHostView struct {
	MachineCode string `json:"machine_code"`
	Name        string `json:"name"`
	OS          string `json:"os,omitempty"`
	Arch        string `json:"arch,omitempty"`
	Online      bool   `json:"online"`
	Mode        string `json:"mode"`
	// Bin 是管理命令使用的垫片路径：这台主机上第一条 SDK 预设里写的，没有预设用约定位置。
	Bin     string        `json:"bin"`
	Presets int           `json:"presets"`
	Status  SDKStatusView `json:"status"`
	// Check 是最近一次「核对」的结果（跨任务保留）。
	Check *SDKCheckView `json:"check,omitempty"`
	// Job 是进行中的操作，或最近一次结束的操作（保留 sdkJobKeep）。
	Job *SDKJobView `json:"job,omitempty"`
	// Throttled 为真表示这次手动刷新被节流，返回的是缓存。
	Throttled   bool               `json:"throttled,omitempty"`
	ShimInstall SDKShimInstallView `json:"shim_install"`
}

// ---------- 管理者 ----------

type sdkManager struct {
	h  *Hub
	mu sync.Mutex
	// hosts 按机器码保存每台主机的内存状态。
	hosts map[string]*sdkHost
	seq   atomic.Uint64
	wg    sync.WaitGroup

	// 后台自动检测（sdk_autodetect.go）。autoScanAt 是上一次扫描的 Unix 秒，0 = 还没定过时。
	autoScanAt atomic.Int64
	// autoOff 关掉维护循环里的自动检测：只有测试会开（后台探测会混进「到达主机的最后一条命令」之类的断言），生产里恒为 false。
	autoOff atomic.Bool
	// autoMax 是每次扫描最多新开几次探测；0 = sdkAutoMaxPerScan。只有测试会改（调小，才能验证「分批」）。
	autoMax int
}

type sdkHost struct {
	status    *SDKStatusView
	statusAt  time.Time
	refreshAt time.Time
	probe     *sdkJob // 进行中的状态探测
	job       *sdkJob // 最近一次操作（进行中或已结束）
	check     *SDKCheckView
	// gen 在每次改变主机现状的操作（装 / 回退 / 装垫片）结束时加一：之前开始的探测拿到的是旧现状，结果不写缓存。
	gen uint64
	// sessions 是「会话」栏的查询缓存，按工作目录分（sdk_sessions_run.go）；改变主机现状的操作结束时清空。
	sessions map[string]*sdkSessionsEntry
}

func newSDKManager(h *Hub) *sdkManager {
	return &sdkManager{h: h, hosts: make(map[string]*sdkHost)}
}

func (m *sdkManager) hostLocked(machine string) *sdkHost {
	hs := m.hosts[machine]
	if hs == nil {
		hs = &sdkHost{}
		m.hosts[machine] = hs
	}
	return hs
}

// shutdown 等进行中的任务收尾（它们的上下文随 Hub 一起取消），最多等 d。
func (m *sdkManager) shutdown(d time.Duration) {
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
	}
}

func (m *sdkManager) env() sdkDeriveEnv {
	return sdkDeriveEnv{HubShimVersion: sdkshimver.Version, CanInstallShim: m.h.dist.SDKShimsAvailable()}
}

// ---------- 任务 ----------

type sdkJob struct {
	id      string
	kind    string
	machine string
	actor   string
	started time.Time
	done    chan struct{}
	// settled 在任务「有了可以回给调用方的结论」时关闭：结束，或者进入「等待批准」。
	// 调用方同步等的是它而不是 done——需批准的主机上，等人批准可能要几分钟，请求不该跟着挂着。
	settled    chan struct{}
	settleOnce sync.Once
	// gen 是探测开始时这台主机的状态世代；世代变了（装 / 回退之后）说明这次探测的结果已经过时，不写缓存。
	gen uint64
	// dir 是 kind == sessions 的任务要查的工作目录。
	dir string

	mu       sync.Mutex
	state    string
	runID    string
	phase    string
	phaseMsg string
	progress *SDKProgressView
	finished time.Time
	status   *SDKStatusView     // kind == status 的终态
	res      *sdkOpResult       // 其余种类的终态
	sess     *sdkSessionsResult // kind == sessions 的终态
}

func (j *sdkJob) isDone() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// settle 让同步等待的调用方可以返回（只生效一次）。
func (j *sdkJob) settle() { j.settleOnce.Do(func() { close(j.settled) }) }

// close 标记任务结束：先放行同步等待的调用方，再关 done。每个任务只调用一次。
func (j *sdkJob) close() {
	j.settle()
	close(j.done)
}

func (j *sdkJob) finishedAt() time.Time {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.finished
}

func (j *sdkJob) setRun(o sdkRunOutcome) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.runID = o.RunID
	if o.State == model.RunAwaitingApproval {
		j.state = sdkJobPending
		j.settle()
	} else {
		j.state = sdkJobRunning
	}
}

func (j *sdkJob) setProgress(phase, msg string, p *SDKProgressView) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if phase != "" {
		j.phase, j.phaseMsg = phase, msg
	}
	if p != nil {
		j.progress = p
	}
}

// runningMessage 是进行中时给人看的一句话。
func (j *sdkJob) runningMessage() string {
	if j.state == sdkJobPending {
		return "命令已提交，正在等待你在 ExecMesh 里批准"
	}
	if j.phaseMsg != "" {
		return j.phaseMsg
	}
	switch j.kind {
	case sdkOpCheck:
		return "正在核对…"
	case sdkOpInstall:
		return "正在安装桥…"
	case sdkOpRollback:
		return "正在回退桥…"
	case sdkOpShimInstall:
		return "正在安装垫片…"
	}
	return "进行中…"
}

// view 生成任务的快照。
func (j *sdkJob) view() *SDKJobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	v := &SDKJobView{ID: j.id, Kind: j.kind, State: j.state, RunID: j.runID, StartedAt: j.started, Phase: j.phase, Progress: j.progress}
	switch j.state {
	case sdkJobPending, sdkJobRunning:
		v.Message = j.runningMessage()
	default:
		t := j.finished
		v.FinishedAt = &t
		if r := j.res; r != nil {
			v.Message, v.Next, v.Code = r.Message, r.Next, r.Code
			v.Check, v.Install, v.Rollback = r.Check, r.Install, r.Rollback
		}
	}
	return v
}

// statusView 取状态探测任务的当前视图：结束了是终态，没结束是「进行中」。
func (j *sdkJob) statusView(env sdkDeriveEnv) SDKStatusView {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != nil {
		return *j.status
	}
	state := model.RunRunning
	if j.state == sdkJobPending {
		state = model.RunAwaitingApproval
	}
	return deriveSDKStatus(sdkRunOutcome{RunID: j.runID, State: state, Pending: true}, env)
}

func (m *sdkManager) newJob(kind, machine, actor string) *sdkJob {
	return &sdkJob{
		id: "sdk-" + strconv.FormatUint(m.seq.Add(1), 10), kind: kind, machine: machine, actor: actor,
		started: m.h.now(), done: make(chan struct{}), settled: make(chan struct{}), state: sdkJobRunning,
	}
}

// start 登记并启动任务的驱动协程。
func (m *sdkManager) start(j *sdkJob, sp sdkRunSpec) {
	m.wg.Add(1)
	go m.run(j, sp)
}

// run 驱动一次任务：提交命令、（必要时等批准）、跟踪到终态、读安装进度、翻译结果。
func (m *sdkManager) run(j *sdkJob, sp sdkRunSpec) {
	defer m.wg.Done()
	defer j.close()
	ctx := m.h.ctx
	deadline := m.h.now().Add(time.Duration(sp.TimeoutSec)*time.Second + execApprovalTTL + sdkApprovalSlack)

	out := m.h.exec.submitSDK(ctx, sp)
	var off int64
	var carry string
	for out.Err == nil && out.Pending {
		j.setRun(out)
		if j.kind == sdkOpInstall && out.State == model.RunRunning {
			off, carry = m.pullProgress(ctx, j, off, carry)
		}
		if ctx.Err() != nil || m.h.now().After(deadline) {
			break
		}
		out = m.h.exec.pollSDK(ctx, sp.Machine, out.RunID, sdkPollSec)
	}
	if out.Err == nil && out.Pending {
		out.Err = &termexec.Error{Code: "interrupted", Message: "Hub 不再跟踪这次运行（正在关闭，或等待超过上限）；它可能仍在主机上进行，稍后重新核对即可看到结果"}
	}
	m.finish(j, out)
}

// pullProgress 读运行输出里新增的整行，把最近的阶段与下载进度记到任务上。
func (m *sdkManager) pullProgress(ctx context.Context, j *sdkJob, off int64, carry string) (int64, string) {
	j.mu.Lock()
	runID := j.runID
	j.mu.Unlock()
	text, next, _, err := m.h.exec.outputSDK(ctx, j.machine, runID, off)
	if err != nil || next <= off {
		return off, carry
	}
	carry += text
	cut := strings.LastIndexByte(carry, '\n')
	if cut < 0 {
		if len(carry) > sdkMaxLineBytes {
			carry = ""
		}
		return next, carry
	}
	complete := carry[:cut+1]
	carry = carry[cut+1:]
	p := parseSDKOutput(complete)
	j.setProgress(p.Phase, p.PhaseMsg, p.Progress)
	return next, carry
}

// finish 翻译终态、写缓存与审计、必要时安排一次重新探测。
func (m *sdkManager) finish(j *sdkJob, out sdkRunOutcome) {
	now := m.h.now()
	if j.kind == sdkKindSessions {
		m.finishSessions(j, out)
		return
	}
	if j.kind == sdkKindStatus {
		v := deriveSDKStatus(out, m.env())
		t := now
		v.CheckedAt = &t
		j.mu.Lock()
		j.status, j.state, j.finished, j.runID = &v, sdkJobSucceeded, now, out.RunID
		j.mu.Unlock()
		m.mu.Lock()
		hs := m.hostLocked(j.machine)
		if hs.probe == j {
			hs.probe = nil
		}
		// 探测期间主机现状被改过（装 / 回退）：这次看到的是旧现状，只回给等它的调用方，不进缓存。
		if j.gen == hs.gen {
			hs.status, hs.statusAt = &v, now
		}
		m.mu.Unlock()
		return
	}

	res := deriveSDKOp(j.kind, out)
	j.mu.Lock()
	j.res, j.finished, j.runID = &res, now, out.RunID
	if res.OK {
		j.state = sdkJobSucceeded
	} else {
		j.state = sdkJobFailed
	}
	j.mu.Unlock()

	m.mu.Lock()
	hs := m.hostLocked(j.machine)
	if res.Check != nil {
		hs.check = res.Check
	}
	if j.kind != sdkOpCheck {
		// 安装 / 回退 / 装垫片都会改变现状：缓存作废，世代加一，正在进行的旧探测也不再算数（refreshSoon 会另起一次）。
		hs.status = nil
		hs.gen++
		hs.probe = nil
		hs.sessions = nil // 垫片 / 桥换了，之前查到的会话列表不再作数
	}
	m.mu.Unlock()

	detail := "end " + j.kind
	if res.Code != "" {
		detail += " code=" + res.Code
	}
	if res.Install != nil {
		detail += " version=" + res.Install.Version
	}
	if res.Rollback != nil {
		detail += " to=" + res.Rollback.To
	}
	result := ResultOK
	if !res.OK {
		result = ResultFail
	}
	m.h.audit.record(m.h.ctx, auditEvent{
		Event: sdkAuditEvent(j.kind), Result: result, Actor: j.actor, MachineCode: j.machine, ActorKind: ActorHuman,
		RunID: out.RunID, Detail: detail,
	})
	if j.kind != sdkOpCheck && m.h.ctx.Err() == nil {
		m.refreshSoon(j.machine)
	}
}

// refreshSoon 在一次改变现状的操作之后，后台重新探测一次（不等结果；界面轮询会看到）。
func (m *sdkManager) refreshSoon(machine string) {
	rec, err := m.h.hostRecord(m.h.ctx, machine)
	if err != nil || rec == nil {
		return
	}
	if g := m.gate(m.h.ctx, *rec); g != nil {
		return
	}
	m.startProbe(*rec)
}

// ---------- 闸门与主机信息 ----------

// sdkError 是管理接口的业务错误（REST 按 Status 回应）。
type sdkError struct {
	Status  int
	Code    string
	Reason  string
	Message string
	Next    string
}

func (e *sdkError) Error() string { return e.Code + ": " + e.Message }

var (
	errSDKHostNotFound = &sdkError{Status: http.StatusNotFound, Code: "host_not_found", Message: "主机不存在或没有启用"}
	errSDKClosing      = &sdkError{Status: http.StatusServiceUnavailable, Code: "closing", Message: "服务端正在关闭"}
	errSDKNoShimDist   = &sdkError{
		Status: http.StatusConflict, Code: "shim_unavailable",
		Message: "这个 Hub 没有自带垫片分发包（构建时没有带上垫片），没法替主机安装",
		Next:    "换用带垫片的 Hub 构建，或在主机上用镜像 / 本地构建的垫片自行安装。",
	}
)

// unsupportedReason 说明这台主机为什么不支持 Hub 一键管理；空串表示支持。
//
// goos 是这台主机的系统（linux / darwin / windows，认不出为空串），由调用方按 hostGOOS 的口径给出：在线的 Agent 取握手里的平台名，
// 否则从主机记录里的系统描述推。rec.OS 是一段描述文字（「Debian GNU/Linux 13 (trixie)」「macOS 14.5」「Windows 11 Pro」），
// 不是 GOOS 本身——不能直接拿它跟 "linux" 比（真实的 Linux 主机会被当成「没有官方桥可装」；e2e 在实验主机上抓到过这个错）。
func unsupportedReason(rec model.TerminalHost, goos string) string {
	switch {
	case rec.IsSSH():
		return "SSH 主机暂不支持 Hub 一键管理垫片与桥（它们要装在装了 Agent 的主机上）"
	case rec.Env == "android":
		return "Android 上的 Agent 不支持 SDK 垫片与桥"
	}
	switch goos {
	case agentrev.SystemLinux, agentrev.SystemDarwin:
		return ""
	case agentrev.SystemWindows:
		return "Windows 主机暂不支持 Hub 一键管理（请在主机上运行 relaymesh-sdk-agent bridge install）"
	}
	// 认不出系统：描述是空的（旧记录、还没握手过）就放行，探测会说清楚；写着别的（FreeBSD、Solaris 之类）才是真的没有官方桥可装
	if strings.TrimSpace(rec.OS) == "" {
		return ""
	}
	return "这个操作系统（" + sdkText(rec.OS, 32) + "）没有官方桥可装"
}

// gate 判断这台主机现在能不能被管理；能返回 nil，不能返回对应的状态视图（unsupported / blocked）。
func (m *sdkManager) gate(ctx context.Context, rec model.TerminalHost) *SDKStatusView {
	if why := unsupportedReason(rec, m.h.hostGOOS(rec.MachineCode, rec.OS)); why != "" {
		return &SDKStatusView{State: SDKStateUnsupported, Reason: "unsupported", Message: why}
	}
	if code, msg := m.h.exec.sdkGate(ctx, rec); code != "" {
		v := blockedStatus(code, msg, SDKStatusView{})
		return &v
	}
	return nil
}

// sdkPresetInfo 是一台主机上 SDK 预设的概况。
type sdkPresetInfo struct {
	Count int
	Bin   string // 第一条合法的预设里写的垫片路径；没有预设为空
}

// presetInfo 汇总各主机上的 SDK 预设（一次查询）。
func (m *sdkManager) presetInfo(ctx context.Context) map[string]sdkPresetInfo {
	out := map[string]sdkPresetInfo{}
	ls, err := m.h.store.ListTerminalLaunchers(ctx)
	if err != nil {
		return out
	}
	for _, l := range ls {
		if l.Kind != store.LauncherKindHeadless || l.Run == nil || !l.Run.IsSDK() {
			continue
		}
		pi := out[l.Host]
		pi.Count++
		if b := l.Run.EffectiveBin(); pi.Bin == "" && sdkBinOK(b) {
			pi.Bin = b
		}
		out[l.Host] = pi
	}
	return out
}

func binOrDefault(pi sdkPresetInfo) string {
	if pi.Bin != "" {
		return pi.Bin
	}
	return store.DefaultSDKBin
}

// ---------- 探测 ----------

// startProbe 启动（或加入）一次状态探测，返回那个任务。调用方保证主机已通过 gate。
func (m *sdkManager) startProbe(rec model.TerminalHost) *sdkJob {
	pi := m.presetInfo(m.h.ctx)[rec.MachineCode]
	m.mu.Lock()
	hs := m.hostLocked(rec.MachineCode)
	if j := hs.probe; j != nil && !j.isDone() {
		m.mu.Unlock()
		return j
	}
	cmd, err := sdkStatusCommand(binOrDefault(pi))
	if err != nil { // 预设里的路径已经过 sdkBinOK 校验，默认路径也合法；走到这里是代码错误
		m.mu.Unlock()
		j := m.newJob(sdkKindStatus, rec.MachineCode, "")
		m.finishNow(j, sdkRunOutcome{Err: &termexec.Error{Code: termexec.CodeInternal, Message: "垫片路径不合法"}})
		return j
	}
	j := m.newJob(sdkKindStatus, rec.MachineCode, "")
	j.gen = hs.gen
	hs.probe = j
	m.mu.Unlock()
	m.start(j, sdkRunSpec{Machine: rec.MachineCode, Command: cmd, Description: "核对这台主机上的 SDK 垫片与桥（只读）", TimeoutSec: sdkProbeTimeout})
	return j
}

// finishNow 立刻以给定结果结束一个没有启动驱动协程的任务。
func (m *sdkManager) finishNow(j *sdkJob, out sdkRunOutcome) {
	m.finish(j, out)
	j.close()
}

// waitJob 等任务有结论（结束，或进入「等待批准」），最多等 d（或调用方的上下文结束）。
func (m *sdkManager) waitJob(ctx context.Context, j *sdkJob, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-j.settled:
	case <-t.C:
	case <-ctx.Done():
	}
}

// probeMode 决定一次查看要不要去主机上探测。
type probeMode int

const (
	probeNever   probeMode = iota // 只看缓存（列表页）
	probeIfStale                  // 缓存过期才探测（打开某台主机）
	probeForce                    // 用户点了「刷新」：无视缓存（受节流）
)

// hostView 生成一台主机的卡片。mode 决定要不要在主机上执行探测命令。
func (m *sdkManager) hostView(ctx context.Context, rec model.TerminalHost, pi sdkPresetInfo, mode probeMode) SDKHostView {
	peer := m.h.exec.peerFor(rec.MachineCode)
	v := SDKHostView{
		MachineCode: rec.MachineCode, Name: hostDisplayName(rec), OS: sdkText(rec.OS, 32), Arch: sdkText(rec.Arch, 32),
		Online: peer != nil && peer.usable(), Mode: effectiveMode(rec.ExecMode, ""), Bin: binOrDefault(pi), Presets: pi.Count,
	}
	env := m.env()
	v.ShimInstall = SDKShimInstallView{Available: env.CanInstallShim, HubVersion: sdkshimver.Version}
	if !env.CanInstallShim {
		v.ShimInstall.Reason = "这个 Hub 没有自带垫片分发包（构建时没有带上垫片）"
	}

	now := m.h.now()
	m.mu.Lock()
	hs := m.hostLocked(rec.MachineCode)
	cached, cachedAt := hs.status, hs.statusAt
	job, probe, check := hs.job, hs.probe, hs.check
	throttled := false
	if mode == probeForce && !hs.refreshAt.IsZero() && now.Sub(hs.refreshAt) < sdkRefreshGap {
		throttled = true
	}
	m.mu.Unlock()

	v.Check = check
	if job != nil && (!job.isDone() || now.Sub(job.finishedAt()) < sdkJobKeep) {
		v.Job = job.view()
	}
	busy := job != nil && !job.isDone()

	if g := m.gate(ctx, rec); g != nil {
		v.Status = *g
		return v
	}
	fresh := cached != nil && now.Sub(cachedAt) < sdkStatusTTL
	probing := probe != nil && !probe.isDone()

	switch {
	case busy:
		// 有操作在进行：不再另外探测，给缓存（可能为空）。
		v.Status = orUnknown(cached)
	case probing && mode != probeNever:
		m.waitJob(ctx, probe, sdkProbeWaitDuration())
		v.Status = probe.statusView(env)
	case mode == probeNever, mode == probeIfStale && fresh:
		v.Status = orUnknown(cached)
	case mode == probeIfStale && v.Mode == model.TerminalModeApprove:
		// 「需批准」的主机不自动探测（每次打开页面都弹一条批准会很烦）：给缓存，让人点「核对」。
		v.Status = orUnknown(cached)
	case throttled:
		v.Throttled = true
		v.Status = orUnknown(cached)
	default:
		if mode == probeForce {
			m.mu.Lock()
			m.hostLocked(rec.MachineCode).refreshAt = now
			m.mu.Unlock()
		}
		j := m.startProbe(rec)
		m.waitJob(ctx, j, sdkProbeWaitDuration())
		v.Status = j.statusView(env)
	}
	return v
}

func sdkProbeWaitDuration() time.Duration { return time.Duration(sdkProbeWaitSec+2) * time.Second }

func orUnknown(v *SDKStatusView) SDKStatusView {
	if v != nil {
		return *v
	}
	return SDKStatusView{State: SDKStateUnknown, Message: "还没有核对过这台主机", Next: "点「核对」看看这台主机上有没有垫片与桥。"}
}

// ---------- 对外入口（REST 用）----------

// List 返回所有已启用主机的卡片（只看缓存，不在任何主机上执行命令）。
func (m *sdkManager) List(ctx context.Context) ([]SDKHostView, error) {
	recs, err := m.h.hostRecords(ctx)
	if err != nil {
		return nil, err
	}
	pis := m.presetInfo(ctx)
	out := make([]SDKHostView, 0, len(recs))
	for _, r := range recs {
		if r.Status != termproto.HostStatusEnabled {
			continue
		}
		out = append(out, m.hostView(ctx, r, pis[r.MachineCode], probeNever))
	}
	return out, nil
}

// enabledHost 找一台已启用的主机（含临时主机）：没有或没启用就是 404。
func (m *sdkManager) enabledHost(ctx context.Context, machine string) (*model.TerminalHost, *sdkError) {
	rec, err := m.h.hostRecord(ctx, machine)
	if err != nil {
		return nil, &sdkError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "读取主机信息失败"}
	}
	if rec == nil || rec.Status != termproto.HostStatusEnabled {
		return nil, errSDKHostNotFound
	}
	return rec, nil
}

// Host 返回一台主机的卡片；mode 决定要不要探测。设置里关了自动检测，打开页面（probeIfStale）就不再替人去探测：
// 只给缓存，让人点「核对」（与「需批准」的主机一样）；人明确点了「刷新」（probeForce）照常探测。
func (m *sdkManager) Host(ctx context.Context, machine string, mode probeMode) (SDKHostView, *sdkError) {
	rec, herr := m.enabledHost(ctx, machine)
	if herr != nil {
		return SDKHostView{}, herr
	}
	if mode == probeIfStale && m.detectOff(ctx) {
		mode = probeNever
	}
	return m.hostView(ctx, *rec, m.presetInfo(ctx)[machine], mode), nil
}

// sdkOpParams 是各操作的参数。
type sdkOpParams struct {
	Probe   bool   // check：顺便探测各下载源
	Version string // install：指定版本（空 = 最新）
	Source  string // install：指定下载源（空 = 自动）
	Hub     string // shim_install：主机访问这个 Hub 的地址
}

// StartOp 启动一次操作并返回任务。同一台主机同一时刻只允许一个操作（409）；闸门挡住时返回 409 与原因。
func (m *sdkManager) StartOp(ctx context.Context, machine, kind string, p sdkOpParams, actor, ip string) (*sdkJob, *sdkError) {
	if m.h.ctx.Err() != nil {
		return nil, errSDKClosing
	}
	rec, herr := m.enabledHost(ctx, machine)
	if herr != nil {
		return nil, herr
	}
	if g := m.gate(ctx, *rec); g != nil {
		code := "sdk_blocked"
		if g.State == SDKStateUnsupported {
			code = "sdk_unsupported"
		}
		return nil, &sdkError{Status: http.StatusConflict, Code: code, Reason: g.Reason, Message: g.Message, Next: g.Next}
	}
	if kind == sdkOpShimInstall && !m.env().CanInstallShim {
		return nil, errSDKNoShimDist
	}

	settings, serr := m.h.store.GetTerminalSDKSettings(ctx)
	if serr != nil {
		return nil, &sdkError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "读取 SDK 设置失败"}
	}
	pi := m.presetInfo(ctx)[machine]
	bin := binOrDefault(pi)

	var cmd, desc string
	var cerr error
	switch kind {
	case sdkOpCheck:
		cmd, cerr = sdkCheckCommand(bin, p.Probe, settings.Mirrors)
		desc = "核对官方桥的最新版本（只读，只访问下载源）"
	case sdkOpInstall:
		cmd, cerr = sdkInstallCommand(bin, sdkInstallOpts{Version: p.Version, Source: p.Source}, settings.Mirrors)
		desc = "安装 / 更新官方 SDK 桥（下载、核对校验和、启动自检后才切换）"
	case sdkOpRollback:
		cmd, cerr = sdkRollbackCommand(bin)
		desc = "把官方 SDK 桥回退到上一个版本"
	case sdkOpShimInstall:
		cmd, cerr = sdkShimInstallCommand(p.Hub)
		desc = "从 Hub 安装 / 更新 SDK 垫片（只装垫片）"
	default:
		return nil, &sdkError{Status: http.StatusBadRequest, Code: "bad_request", Message: "不认识的操作"}
	}
	if cerr != nil {
		return nil, &sdkError{Status: http.StatusBadRequest, Code: "bad_request", Message: cerr.Error()}
	}

	m.mu.Lock()
	hs := m.hostLocked(machine)
	if hs.job != nil && !hs.job.isDone() {
		busy := hs.job
		m.mu.Unlock()
		return nil, &sdkError{Status: http.StatusConflict, Code: "sdk_busy", Message: "这台主机上正在进行「" + sdkKindLabel(busy.kind) + "」，请等它结束", Next: "进度见卡片上的任务条。"}
	}
	j := m.newJob(kind, machine, actor)
	hs.job = j
	m.mu.Unlock()

	if kind != sdkOpCheck {
		detail := "start " + kind
		if p.Version != "" {
			detail += " version=" + p.Version
		}
		if p.Source != "" {
			detail += " source=" + p.Source
		}
		m.h.audit.record(ctx, auditEvent{
			Event: sdkAuditEvent(kind), Actor: actor, IP: ip, MachineCode: machine, ActorKind: ActorHuman, Detail: detail,
		})
	}
	m.start(j, sdkRunSpec{Machine: machine, Command: cmd, Description: desc, TimeoutSec: sdkOpTimeout(kind)})
	return j, nil
}

func sdkKindLabel(kind string) string {
	switch kind {
	case sdkOpCheck:
		return "核对"
	case sdkOpInstall:
		return "安装桥"
	case sdkOpRollback:
		return "回退桥"
	case sdkOpShimInstall:
		return "安装垫片"
	}
	return kind
}

// sdkWaitFor 是 REST 提交某种操作之后同步等多久：核对很快就有结果，值得多等一会儿；安装要几十秒到几分钟，
// 只等一下就回「进行中」，进度由界面轮询主机卡片（卡片里带着这次任务）。
func sdkWaitFor(kind string) time.Duration {
	switch kind {
	case sdkOpInstall:
		return sdkInstallWait
	case sdkOpRollback:
		return sdkRollbackWait
	case sdkOpShimInstall:
		return sdkShimWait
	}
	return sdkOpWait
}

// WaitOp 等操作结束，最多 sdkWaitFor(种类)；返回任务的快照。
func (m *sdkManager) WaitOp(ctx context.Context, j *sdkJob) *SDKJobView {
	m.waitJob(ctx, j, sdkWaitFor(j.kind))
	return j.view()
}
