package terminal

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 临时主机的模型访问（#352，用户 Q276 选 a）。
//
// 临时启用的主机（Agent 以 run --temp 运行）整个身份只活在 Hub 内存里，进程结束或超时就消失，不在库里留下主机记录。
// 它过去被整体排除在模型访问之外：模型路径到处是 store.GetTerminalHost / ListTerminalHosts，令牌的主机名单又是写进库里的——
// 把一个会消失的机器码写进库内名单，只会留下指向不存在主机的悬空授权。
//
// 现在的做法（改动面最小、不改库结构）：
//   - 模型访问设置（允许 / 执行模式 / 暂停）与「哪些令牌可以用这台临时主机」放在这台临时主机自己的内存条目里（tempHost.Model），
//     主机一消失（Agent 退出超过宽限期、满 24 小时、被删除）它们一起消失；Hub 重启也一样：重新启用之后一切回到默认；
//   - 模型路径取主机记录时（Hub.hostRecord / hostRecords），库里没有、但有一台存活的临时主机，就按内存条目合成一份记录，
//     后面的闸门（允许 / 暂停 / 在线 / Agent 本机一票否决 / 执行模式）全部沿用持久主机的同一套代码；
//   - 令牌的主机名单判定，在库内名单之外再看内存里的授权（Hub.effectiveCredential 返回只用于判定的有效副本，绝不写回库）。
//
// 安全姿态与持久主机一致：默认关（AllowModel=false）、逐台手动开、令牌逐个授权；Agent 本机的 --deny-model-exec 一票否决照旧。
// 运行记录与审计事件照常写库——它们记录的是「发生过什么」，不是授权状态。

var (
	// ErrTempHostOnly 表示这项操作只适用于临时主机（持久主机的令牌授权写在令牌自己的主机名单里）。
	ErrTempHostOnly = errors.New("in-memory token grants only apply to temporary hosts")
	// ErrTokenNoTerminal 表示这把令牌没有终端或文件权限，授权给主机没有意义。
	ErrTokenNoTerminal = errors.New("credential has no terminal permission")
)

// tempModel 是一台临时主机的模型访问状态。零值就是默认：不允许、自动模式、未暂停、没有令牌被授权。
// 所有方法对 nil 接收者安全（读到默认值、写入什么也不做），测试里直接构造的条目因此不必关心它。
type tempModel struct {
	mu     sync.Mutex
	allow  bool
	mode   string
	paused bool
	tokens map[uint]struct{} // 被授权的凭据 ID
}

// snapshot 读取当前的允许 / 执行模式 / 暂停。
func (m *tempModel) snapshot() (allow bool, mode string, paused bool) {
	if m == nil {
		return false, "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.allow, m.mode, m.paused
}

// apply 应用一次设置更新，返回是否有变化。DefaultForNewModels 对临时主机没有意义（没有「以后新建的令牌」会预先授予一台会消失的主机），
// 由 REST 处理器在进来之前拒绝，这里不处理。
func (m *tempModel) apply(u store.HostModelUpdate) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := false
	if u.AllowModel != nil && m.allow != *u.AllowModel {
		m.allow, changed = *u.AllowModel, true
	}
	if u.ExecMode != nil && m.mode != *u.ExecMode {
		m.mode, changed = *u.ExecMode, true
	}
	if u.ModelPaused != nil && m.paused != *u.ModelPaused {
		m.paused, changed = *u.ModelPaused, true
	}
	return changed
}

// has 报告这把令牌（凭据 ID）是否被授权使用这台临时主机。
func (m *tempModel) has(id uint) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.tokens[id]
	return ok
}

// setToken 授权 / 收回一把令牌，返回是否有变化。
func (m *tempModel) setToken(id uint, on bool) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, had := m.tokens[id]
	switch {
	case on && !had:
		if m.tokens == nil {
			m.tokens = make(map[uint]struct{})
		}
		m.tokens[id] = struct{}{}
		return true
	case !on && had:
		delete(m.tokens, id)
		return true
	}
	return false
}

// tokenIDs 返回被授权的凭据 ID（升序）。
func (m *tempModel) tokenIDs() []uint {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.tokens) == 0 {
		return nil
	}
	out := make([]uint, 0, len(m.tokens))
	for id := range m.tokens {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// tempRecord 把一台存活的临时主机合成成模型路径用的主机记录（状态恒为已启用；设置来自内存里的 tempModel）。
func tempRecord(t tempHost) model.TerminalHost {
	seen, enabled := t.LastSeen, t.EnabledAt
	allow, mode, paused := t.Model.snapshot()
	return model.TerminalHost{
		MachineCode:  t.Code,
		Remark:       t.Remark,
		Status:       termproto.HostStatusEnabled,
		Hostname:     t.Meta.Host,
		OS:           t.Meta.OS,
		Arch:         t.Meta.Arch,
		AgentVersion: t.Meta.Ver,
		AgentRev:     t.Meta.Rev,
		Env:          t.Meta.Env,
		Prov:         t.Meta.Prov,
		Privilege:    t.Meta.Priv,
		LastIP:       t.IP,
		LastSeenAt:   &seen,
		EnabledAt:    &enabled,
		AllowModel:   allow,
		ExecMode:     mode,
		ModelPaused:  paused,
		Kind:         model.HostKindAgent,

		DefaultForNewModels: model.HostDefaultDeny,
	}
}

// hostRecord 是模型路径取主机记录的统一入口：先取库里的持久主机；库里没有、但有一台存活的临时主机时，按内存条目合成。
// 不存在返回 (nil, nil)，与 store.GetTerminalHost 一致。
func (h *Hub) hostRecord(ctx context.Context, code string) (*model.TerminalHost, error) {
	rec, err := h.store.GetTerminalHost(ctx, code)
	if err != nil || rec != nil {
		return rec, err
	}
	if t, ok := h.temps.get(code, h.now()); ok {
		r := tempRecord(t)
		return &r, nil
	}
	return nil, nil
}

// hostRecords 返回模型路径看得见的全部主机记录：库里的持久主机在前（按创建时间），存活的临时主机在后（按启用时间）。
func (h *Hub) hostRecords(ctx context.Context) ([]model.TerminalHost, error) {
	recs, err := h.store.ListTerminalHosts(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range h.temps.snapshot(h.now()) {
		recs = append(recs, tempRecord(t))
	}
	return recs, nil
}

// effectiveCredential 返回令牌「用于判定」的有效副本：在库内主机名单之外，加上授予了它的、仍然存活的临时主机。
// 只用来回答「这把令牌能不能用某台主机」，绝不能保存或返回给界面——库里的名单永远不含临时主机的机器码。
// 没有任何临时授权时原样返回（不拷贝）。
func (h *Hub) effectiveCredential(c *model.MCPCredential) *model.MCPCredential {
	if c == nil {
		return nil
	}
	codes := h.temps.grantedCodes(c.ID, h.now())
	if len(codes) == 0 {
		return c
	}
	cp := *c
	cp.TerminalHosts = append(append(make(model.StringList, 0, len(c.TerminalHosts)+len(codes)), c.TerminalHosts...), codes...)
	return &cp
}

// ---------- 设置与授权 ----------

// tempModelSettings 修改一台临时主机的模型访问设置（语义与 ExecService.ModelSettings 对持久主机一致：
// 收回允许 / 改成只读时立即取消这台主机上的模型运行；审计照常写库）。入参的合法性由 REST 处理器负责校验。
func (s *ExecService) tempModelSettings(ctx context.Context, t tempHost, upd store.HostModelUpdate, actor, ip string) *model.TerminalHost {
	changed := t.Model.apply(upd)
	rec := tempRecord(t)
	if !changed {
		return &rec
	}
	detail := "allow_model=" + boolStr(rec.AllowModel) + " mode=" + modeLabel(rec.ExecMode) + " temp=true"
	s.h.audit.record(ctx, auditEvent{Event: EvHostModel, Actor: actor, IP: ip, MachineCode: t.Code, ActorKind: ActorHuman, Detail: detail})
	if upd.AllowModel != nil && !*upd.AllowModel {
		s.cancelScope(t.Code, cancelRevoked)
	}
	if upd.ModelPaused != nil && *upd.ModelPaused {
		s.cancelScope(t.Code, cancelPause)
	}
	if upd.ExecMode != nil && rec.ExecMode == model.TerminalModeReadonly {
		s.cancelScope(t.Code, cancelRevoked)
	}
	s.bus.publishHost(t.Code, s.peerFor(t.Code) != nil)
	return &rec
}

// cancelCredentialOnHost 取消一把令牌在一台主机上进行中的运行（收回这把令牌对临时主机的授权时用）。
func (s *ExecService) cancelCredentialOnHost(credentialID uint, machine string) int {
	n := 0
	for _, lr := range s.snapshotLive() {
		rec := lr.snapshot()
		if rec.CredentialID != credentialID || rec.Target != machine {
			continue
		}
		s.cancelRun(lr, cancelTokenChanged)
		n++
	}
	return n
}

// SetTempModelToken 授权 / 收回一把令牌使用一台临时主机（只放内存）。令牌必须存在，并且带终端或文件能力。
// 收回时立即取消这把令牌在这台主机上进行中的运行。持久主机返回 ErrTempHostOnly，不存在的主机返回 ErrHostNotFound。
func (h *Hub) SetTempModelToken(ctx context.Context, code string, credentialID uint, on bool, actor, ip string) (*HostView, error) {
	t, ok := h.temps.get(code, h.now())
	if !ok {
		if rec, err := h.store.GetTerminalHost(ctx, code); err == nil && rec != nil {
			return nil, ErrTempHostOnly
		}
		return nil, ErrHostNotFound
	}
	cred, err := h.store.GetCredential(ctx, credentialID)
	if err != nil {
		return nil, err
	}
	if !cred.Permissions.HasTerminal() {
		return nil, ErrTokenNoTerminal
	}
	if !t.Model.setToken(credentialID, on) {
		return h.hostView(ctx, code)
	}
	verb := "revoke"
	if on {
		verb = "grant"
	}
	h.audit.record(ctx, auditEvent{
		Event: EvModelGrant, Actor: actor, IP: ip, MachineCode: code, ActorKind: ActorHuman,
		Detail: "reason=temp_" + verb + " tokens=" + cred.Name + " temp=true",
	})
	if !on {
		h.exec.cancelCredentialOnHost(credentialID, code)
	}
	h.exec.bus.publishHost(code, h.exec.peerFor(code) != nil)
	return h.hostView(ctx, code)
}

// hasWildcardHosts 报告令牌的主机名单是不是「全部主机」（它本来就包含每一台，包括临时主机）。
func hasWildcardHosts(c *model.MCPCredential) bool {
	for _, h := range c.TerminalHosts {
		if h == "*" {
			return true
		}
	}
	return false
}

// grantTempHostToModels 把一台临时主机授权给「现有的、参与默认授予的」模型令牌，只放内存。规则与持久主机的「授予现有模型」一致：
// 带终端或文件能力、不是「全部主机」令牌、不是能力 URL 令牌；已授权的不动。dryRun 只算会改动谁。返回的结构与持久主机的相同。
func (h *Hub) grantTempHostToModels(ctx context.Context, t tempHost, dryRun bool, actor, ip string) (store.HostGrantResult, error) {
	var res store.HostGrantResult
	creds, err := h.store.ListCredentials(ctx)
	if err != nil {
		return res, err
	}
	var ids []uint
	for i := range creds {
		c := &creds[i]
		if c.Capability || !c.Permissions.HasTerminal() || hasWildcardHosts(c) || t.Model.has(c.ID) {
			continue
		}
		res.Granted = append(res.Granted, c.Name)
		ids = append(ids, c.ID)
	}
	sort.Strings(res.Granted)
	if dryRun || len(ids) == 0 {
		return res, nil
	}
	for _, id := range ids {
		t.Model.setToken(id, true)
	}
	names, suffix := res.Granted, ""
	if len(names) > 8 {
		names, suffix = names[:8], ",…"
	}
	h.audit.record(ctx, auditEvent{
		Event: EvModelGrant, Actor: actor, IP: ip, MachineCode: t.Code, ActorKind: ActorHuman,
		Detail: "reason=temp_manual granted=" + strconv.Itoa(len(res.Granted)) + " tokens=" + strings.Join(names, ",") + suffix + " temp=true",
	})
	h.exec.bus.publishHost(t.Code, h.exec.peerFor(t.Code) != nil)
	return res, nil
}
