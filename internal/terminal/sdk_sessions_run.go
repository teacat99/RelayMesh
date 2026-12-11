package terminal

import (
	"context"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// ---------- 「会话」栏：任务、缓存与对外入口（#406）----------
//
// 一次查询 = 一个 kind 为 sessions 的 sdkJob（经 ExecService 在主机上跑固定的只读命令，见 sdkAgentsCommand）。它不占主机卡片的操作槽
// （hs.job），按「主机 + 工作目录」缓存在 hs.sessions 里；同一目录同时只有一个查询在飞，后来的请求加入它。
// 主机上正在安装 / 回退 / 更新（hs.job 进行中）时不发起查询，免得和它抢同一个桥与同一套文件。

// sdkSessionsEntry 是某台主机某个工作目录的最近一次会话查询。
type sdkSessionsEntry struct {
	job       *sdkJob            // 最近一次查询任务（进行中或已结束）
	res       *sdkSessionsResult // 最近一次查询的终态；还没有为空
	at        time.Time          // res 的取得时间
	refreshAt time.Time          // 最近一次手动刷新的时间（节流用）
}

// sessionsEntryLocked 取（必要时新建）某个目录的缓存项；调用方持有 m.mu。缓存项数封顶：满了丢掉最旧的、没有进行中任务的一个。
func (hs *sdkHost) sessionsEntryLocked(dir string) *sdkSessionsEntry {
	if hs.sessions == nil {
		hs.sessions = make(map[string]*sdkSessionsEntry)
	}
	if e := hs.sessions[dir]; e != nil {
		return e
	}
	if len(hs.sessions) >= sdkSessionsCacheDirs {
		oldest, oldestAt := "", time.Time{}
		for d, e := range hs.sessions {
			if e.job != nil && !e.job.isDone() {
				continue
			}
			if oldest == "" || e.at.Before(oldestAt) {
				oldest, oldestAt = d, e.at
			}
		}
		if oldest != "" {
			delete(hs.sessions, oldest)
		}
	}
	e := &sdkSessionsEntry{}
	hs.sessions[dir] = e
	return e
}

// sessResult 是查询任务的终态；还没结束为 nil。（终态在任务关闭之前写好，所以以它为「结束」的依据。）
func (j *sdkJob) sessResult() *sdkSessionsResult {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.sess
}

// sdkSessionsReq 是一次「会话」栏请求的参数。
type sdkSessionsReq struct {
	// Workflow 决定看哪些预设、Hub 记得哪些会话；空 = 这台主机上全部 SDK 预设，也不列 Hub 记得的。
	Workflow string
	// Dir 是要查的工作目录；空 = 第一个预设的目录。必须是某个 SDK 预设的工作目录（不是随便哪个路径都能让 Hub 去主机上查）。
	Dir string
	// Refresh 无视缓存，重新在主机上查（同一目录 sdkRefreshGap 内只认一次）；「需批准」的主机只有它才会发起查询。
	Refresh bool
}

// sdkPresetsOn 是这台主机上的 SDK 预设（wf 不空时只要这个工作流的），保持预设列表的顺序。
func sdkPresetsOn(launchers []store.TerminalLauncher, machine, wf string) []store.TerminalLauncher {
	var out []store.TerminalLauncher
	for _, p := range launchers {
		if !p.IsHeadless() || p.Run == nil || !p.Run.IsSDK() || p.Host != machine {
			continue
		}
		if wf != "" && strings.TrimSpace(p.Run.WorkflowID) != wf {
			continue
		}
		out = append(out, p)
	}
	return out
}

// sdkPresetDirs 是预设们用到的工作目录（规整过、去重、保持顺序）。SDK 一键管理只支持 Linux / macOS，所以只收 POSIX 绝对路径。
func sdkPresetDirs(presets []store.TerminalLauncher) []string {
	var dirs []string
	for _, p := range presets {
		d := cleanHeadlessDir(p.Dir)
		if headlessDirOK(d, false) != nil || slices.Contains(dirs, d) {
			continue
		}
		dirs = append(dirs, d)
	}
	return dirs
}

// Sessions 返回「会话」栏：这台主机上这个工作目录里的 SDK 会话（缓存过期时在主机上执行一次只读查询），并上 Hub 记得的会话与各预设「下次接哪个」。
// 业务上的各种「现在查不了」（离线、垫片太旧、没有预设……）都回 200 加对应的 state，让界面照实说明；只有请求本身有问题才是错误。
func (m *sdkManager) Sessions(ctx context.Context, machine string, req sdkSessionsReq, actor string) (SDKSessionsView, *sdkError) {
	if m.h.ctx.Err() != nil {
		return SDKSessionsView{}, errSDKClosing
	}
	rec, herr := m.enabledHost(ctx, machine)
	if herr != nil {
		return SDKSessionsView{}, herr
	}
	wf := strings.TrimSpace(req.Workflow)
	v := SDKSessionsView{MachineCode: machine, WorkflowID: wf, Dirs: []string{}, Presets: []SDKSessionPreset{}, Sessions: []SDKSessionItem{}}

	// 这类主机（Windows / Android / SSH）根本不支持 Hub 一键管理：先把这个说清，别让「没有预设，去创建一个」把人引到一条走不通的路上。
	if g := m.gate(ctx, *rec); g != nil && g.State == SDKStateUnsupported {
		v.State, v.Code, v.Message, v.Next = SDKSessUnsupported, g.Reason, g.Message, g.Next
		return v, nil
	}

	launchers, err := m.h.store.ListTerminalLaunchers(ctx)
	if err != nil {
		return v, &sdkError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "读取启动预设失败"}
	}
	presets := sdkPresetsOn(launchers, machine, wf)
	dirs := sdkPresetDirs(presets)
	if len(dirs) == 0 {
		v.State = SDKSessNoPreset
		v.Message = "这台主机上没有可用的 SDK 预设：不知道该查哪个工作目录"
		if wf != "" {
			v.Message = "这个工作流在这台主机上没有 SDK 预设：不知道该查哪个工作目录"
		}
		v.Next = "到「启动预设」里为这个工作流创建一个 SDK 引擎的预设（预设里的工作目录就是要查的目录）。"
		return v, nil
	}
	v.Dirs = append(v.Dirs, dirs...)
	dir := dirs[0]
	if want := strings.TrimSpace(req.Dir); want != "" {
		i := slices.IndexFunc(dirs, func(d string) bool { return sameDir(d, want) })
		if i < 0 {
			return v, &sdkError{Status: http.StatusBadRequest, Code: "bad_dir", Message: "这个目录不是这台主机上任何 SDK 预设的工作目录"}
		}
		dir = dirs[i]
	}
	v.Dir = dir
	var inDir []store.TerminalLauncher
	for _, p := range presets {
		if sameDir(p.Dir, dir) {
			inDir = append(inDir, p)
		}
	}

	res := m.resolveSessions(ctx, rec, dir, inDir, req.Refresh, actor, &v)

	var host *sdkAgentsResult
	if res != nil {
		host = res.Agents
	}
	g := m.h.guardian
	v.Presets = g.sdkSessionPresets(ctx, inDir, m.h.now(), host)
	hub, remembered := g.hubKnownSDKSessions(ctx, wf, machine, dir)
	v.Sessions = mergeSDKSessions(host, hub, remembered, v.Presets)
	return v, nil
}

// apply 把一次查询的终态写进视图。
func (v *SDKSessionsView) apply(r *sdkSessionsResult) {
	v.State, v.Code, v.Message, v.Next, v.RunID = r.State, r.Code, r.Message, r.Next, r.RunID
	at := r.At
	v.CheckedAt = &at
	if r.Agents != nil {
		v.HostListed, v.Truncated = true, r.Agents.Truncated
	}
}

// resolveSessions 决定这次请求怎么回答——先看能不能查，再看缓存与进行中的任务，必要时发起一次查询并同步等一小会儿——
// 把状态写进 v，返回要展示的终态（没有就是 nil：没查、还在查、被挡住）。
func (m *sdkManager) resolveSessions(ctx context.Context, rec *model.TerminalHost, dir string, inDir []store.TerminalLauncher, refresh bool, actor string, v *SDKSessionsView) *sdkSessionsResult {
	machine := rec.MachineCode
	if g := m.gate(ctx, *rec); g != nil {
		v.State, v.Code, v.Message, v.Next = SDKSessBlocked, g.Reason, g.Message, g.Next
		if g.State == SDKStateUnsupported {
			v.State = SDKSessUnsupported
		}
		return nil
	}
	// 最近一次核对已经说明垫片不行：不必去主机上碰壁（缓存太旧 / 没核对过就让命令自己说）。
	if st := m.freshSDKStatus(machine); st != nil {
		switch {
		case st.State == SDKStateNoShim:
			v.State, v.Message, v.Next = SDKSessNoShim, "这台主机上没有 SDK 垫片，没法查询会话", "到上方的「环境与设置」里点「安装垫片」。"
			return nil
		case st.State == SDKStateShimOld, st.Shim != nil && !slices.Contains(st.Shim.Capabilities, sdkCapAgentsList):
			v.State, v.Message, v.Next = SDKSessShimOld, "这台主机上的垫片太旧，还不会列出会话", "到上方的「环境与设置」里点「更新垫片」。"
			return nil
		}
	}

	now := m.h.now()
	approve := effectiveMode(rec.ExecMode, "") == model.TerminalModeApprove
	m.mu.Lock()
	hs := m.hostLocked(machine)
	busy := hs.job != nil && !hs.job.isDone()
	e := hs.sessionsEntryLocked(dir)
	cached, cachedAt, running := e.res, e.at, e.job
	if running != nil && running.isDone() {
		running = nil
	}
	cacheOnly := func(r *sdkSessionsResult) *sdkSessionsResult {
		m.mu.Unlock()
		v.Cached = true
		v.apply(r)
		return r
	}
	var j *sdkJob
	switch {
	case running != nil:
		j = running // 同一目录已经有一个查询在飞：加入它
	case busy:
		m.mu.Unlock()
		if cached != nil {
			v.Cached = true
			v.apply(cached)
			return cached
		}
		v.State, v.Message, v.Next = SDKSessBusy, "这台主机上正在安装、回退或更新垫片 / 桥", "等它完成后再查看会话。"
		return nil
	case refresh && cached != nil && !e.refreshAt.IsZero() && now.Sub(e.refreshAt) < sdkRefreshGap:
		v.Throttled = true
		return cacheOnly(cached)
	case !refresh && cached != nil && now.Sub(cachedAt) < sdkSessionsTTL:
		return cacheOnly(cached)
	case !refresh && approve:
		// 「需批准」的主机不替人发起查询（每次展开都弹一条批准会很烦）：给缓存（可能为空），让人点「刷新」。
		if cached != nil {
			return cacheOnly(cached)
		}
		m.mu.Unlock()
		v.State, v.Message, v.Next = SDKSessIdle, "这台主机的执行模式是「需批准」：查询会话要先在 ExecMesh 里批准，所以没有自动查询", "点「刷新」发起一次查询，再到 ExecMesh 里批准它。"
		return nil
	default:
		j = m.newJob(sdkKindSessions, machine, actor)
		j.dir = dir
		e.job = j
		if refresh {
			e.refreshAt = now
		}
	}
	m.mu.Unlock()
	if running == nil {
		m.launchSessions(ctx, j, rec, dir, inDir)
	}

	m.waitJob(ctx, j, sdkSessionsWait)
	if r := j.sessResult(); r != nil {
		v.apply(r)
		return r
	}
	j.mu.Lock()
	state, runID := j.state, j.runID
	j.mu.Unlock()
	v.RunID = runID
	if state == sdkJobPending {
		v.State, v.Message, v.Next = SDKSessPending, "查询命令已提交，正在等你在 ExecMesh 里批准", "批准之后这一栏会自动更新。"
	} else {
		v.State, v.Message = SDKSessLoading, "正在主机上查询…"
	}
	return nil
}

// launchSessions 为一个新建的查询任务拼命令（必要时签发取 Key 的票据）并启动；拼不出来就直接以失败收场。
// 工作目录来自预设，垫片路径取这个目录里第一个路径合法的预设；任何一个预设的 Key 来源是 Hub，就带票据——与运行这个预设时的口径一致。
func (m *sdkManager) launchSessions(ctx context.Context, j *sdkJob, rec *model.TerminalHost, dir string, inDir []store.TerminalLauncher) {
	bin, binSet, hubKey := store.DefaultSDKBin, false, false
	for _, p := range inDir {
		if !binSet {
			if b := p.Run.EffectiveBin(); sdkBinOK(b) {
				bin, binSet = b, true
			}
		}
		if keyHubOf(*p.Run) {
			hubKey = true
		}
	}
	var key *sdkKeyArgs
	if hubKey {
		url, werr := m.h.checkSDKKeyForRun(ctx, rec.MachineCode)
		if werr != nil {
			m.failSessions(j, werr.Code, werr.Message)
			return
		}
		ticket, err := m.h.issueSDKKeyTicketFor(ctx, rec.MachineCode, "sessions", sdkKeyTicketTTLFor(rec))
		if err != nil {
			we := sdkKeyRunError(err)
			m.failSessions(j, we.Code, we.Message)
			return
		}
		key = &sdkKeyArgs{Ticket: ticket, URL: url}
	}
	cmd, err := sdkAgentsCommand(bin, dir, sdkAgentsLimit, key)
	if err != nil { // 路径与目录都校验过；走到这里是预设里的值在两次校验之间变了，或代码错误
		m.failSessions(j, "bad_command", err.Error())
		return
	}
	m.start(j, sdkRunSpec{
		Machine: rec.MachineCode, Command: cmd, TimeoutSec: sdkSessionsTimeout,
		Description: "列出这台主机上这个工作目录里的 SDK 会话（只读）",
	})
}

// failSessions 让一个还没有启动命令的查询任务直接以失败收场。
func (m *sdkManager) failSessions(j *sdkJob, code, msg string) {
	m.completeSessions(j, sdkSessionsResult{State: SDKSessFailed, Code: code, Message: sdkText(msg, sdkMaxTextRunes)})
	j.close()
}

// finishSessions 翻译查询命令的运行结果并收场（由 finish 在 kind == sessions 时调用）。
func (m *sdkManager) finishSessions(j *sdkJob, out sdkRunOutcome) {
	res := deriveSDKSessions(out)
	res.RunID = out.RunID
	m.completeSessions(j, res)
}

// completeSessions 写任务终态与缓存，并留一条审计（只记条数与错误码，不含目录与任何会话内容）。
// 缓存只在这个任务仍是该目录的「当前任务」时才写：期间主机现状被改过（缓存已清空）或有了更新的查询，这次的结果只回给等它的调用方。
func (m *sdkManager) completeSessions(j *sdkJob, res sdkSessionsResult) {
	now := m.h.now()
	res.At = now
	j.mu.Lock()
	j.sess, j.finished, j.runID = &res, now, res.RunID
	if res.State == SDKSessOK {
		j.state = sdkJobSucceeded
	} else {
		j.state = sdkJobFailed
	}
	j.mu.Unlock()

	// 只缓存真正在主机上跑过的查询（有运行编号）：没跑起来的（没有 Key、没有对外地址、闸门拒绝……）都是本地几乎零成本的前置失败，
	// 缓存它们只会让人修好问题之后还看到旧的失败。
	m.mu.Lock()
	if hs := m.hosts[j.machine]; hs != nil && res.RunID != "" {
		if e := hs.sessions[j.dir]; e != nil && e.job == j {
			e.res, e.at = &res, now
		}
	}
	m.mu.Unlock()

	detail, result := "end sessions", ResultOK
	if res.State == SDKSessOK {
		detail += " count=" + strconv.Itoa(len(res.Agents.Agents))
		if res.Agents.Truncated {
			detail += " truncated=1"
		}
	} else {
		detail += " state=" + res.State
		if res.Code != "" {
			detail += " code=" + res.Code
		}
		result = ResultFail
	}
	m.h.audit.record(m.h.ctx, auditEvent{
		Event: EvSDKSessions, Result: result, Actor: j.actor, MachineCode: j.machine, ActorKind: ActorHuman,
		RunID: res.RunID, Detail: detail,
	})
}

// ---------- 预设与 Hub 记得的会话 ----------

// sdkSessionPresets 把这个目录里的 SDK 预设整理成「会话」栏的样子：下次运行怎么接对话，接哪个。
// 用的是运行时同一份判断（inspectLauncher → launcherPick），所以这里写的「下次接着 X」与真正运行时一致。
// host 是主机上的列表（没有为空）：「最近会话」要靠它说出垫片会接哪个。
func (g *guardService) sdkSessionPresets(ctx context.Context, presets []store.TerminalLauncher, now time.Time, host *sdkAgentsResult) []SDKSessionPreset {
	out := make([]SDKSessionPreset, 0, len(presets))
	for _, p := range presets {
		in := g.inspectLauncher(ctx, p, now)
		sp := SDKSessionPreset{ID: p.ID, Name: sdkText(p.Name, 60), Mode: in.modeName()}
		switch sp.Mode {
		case store.HeadlessSourceResume:
			sp.Conv = in.conv
			sp.Pinned = in.conv != "" && p.Run != nil && strings.TrimSpace(p.Run.ConversationID) == in.conv
			if in.conv == "" {
				for _, e := range in.errs {
					if e.Code == "no_conversation" {
						sp.Problem = e.Message
						break
					}
				}
			}
		case store.HeadlessSourceContinue:
			sp.NextConv = newestActiveAgent(host)
		}
		out = append(out, sp)
	}
	return out
}

// runWorkspaceRe 认运行命令里 Hub 写的 `--workspace '<目录>'`（单引号包裹，目录里的单引号写成 '\”）。只取第一处——Hub 写的那处在提示词之前，
// 提示词里写了什么都骗不了它（与 isSDKCommand 同一个理由）。
var runWorkspaceRe = regexp.MustCompile(`(?:^|\s)--workspace '((?:[^']|'\\'')*)'`)

// workspaceOfRunCommand 取出一条运行命令的工作目录；认不出返回 false。
func workspaceOfRunCommand(cmd string) (string, bool) {
	m := runWorkspaceRe.FindStringSubmatch(cmd)
	if m == nil {
		return "", false
	}
	return strings.ReplaceAll(m[1], `'\''`, `'`), true
}

// hubKnownSDKSessions 是 Hub 自己记得的、这个工作流在这台主机这个目录里接过的 SDK 会话（新的在前），和工作流现在记着的那个。
// 数据与 launcher_sdk_conv.go 判定「下次接哪个」用的是同一批：工作流的 SDK 对话记忆，加最近 sdkHistoryScan 条运行记录。
//   - 没真正开始的运行（还在等批准、被拒绝）不算；命令里认得出别的主机 / 别的目录的不算（认不出目录的照算）；
//   - 碰到「找不到要续接的 SDK 会话」的失败就停：桥的状态被清掉或目录换了，更早的对话多半也不在了。
//
// 没有工作流（wf 为空）时 Hub 没有可依据的，返回空。
func (g *guardService) hubKnownSDKSessions(ctx context.Context, wf, machine, dir string) ([]sdkHubSession, string) {
	if wf == "" {
		return nil, ""
	}
	remembered := g.sdkRememberedConversation(ctx, wf)
	if !headlessChatRe.MatchString(remembered) {
		remembered = ""
	}
	rows, err := g.h.store.ListTerminalRuns(ctx, store.RunFilter{WorkflowID: wf, Limit: sdkHistoryScan})
	if err != nil {
		log.Printf("[terminal] 读取工作流 %s 的运行记录失败（会话栏只列记忆里的）：%v", wf, err)
		return nil, remembered
	}
	var out []sdkHubSession
	seen := map[string]bool{}
	for _, rec := range rows {
		if !isSDKCommand(rec.Command) || rec.StartedAt == nil || rec.Target != machine {
			continue
		}
		if d, ok := workspaceOfRunCommand(rec.Command); ok && !sameDir(d, dir) {
			continue
		}
		if sdkSessionNotFound(rec) {
			break
		}
		c := convOfRun(rec)
		if !headlessChatRe.MatchString(c) || seen[c] {
			continue
		}
		seen[c] = true
		t := rec.StartedAt.UTC()
		out = append(out, sdkHubSession{ID: c, UsedAt: &t})
	}
	return out, remembered
}
