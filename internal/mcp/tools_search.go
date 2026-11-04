package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/acl"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/semantic"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// search：智能体的项目内检索（#274）。
//
// 一个只读工具覆盖文档、任务、确认项、会话轮次与用户追加五类内容（#303 B 起），按关键词（本机全文索引）、按语义（嵌入向量）或两者并用。
// 不变量（设计见 .cursor/decisions.md D-426）：
//   - 范围只有调用者工作流所属的那个项目，永远不跨项目；群聊消息不在其内；归档内容不检索；
//   - 项目的权限档位照常生效：enforce 档逐条判定读权限、拒绝的命中被隐去；audit 档只记录「若强制会隐去」的数量；
//   - 全文与语义各有「允许智能体使用」开关（用户在设置里控制，全文默认开、语义默认关），并各有令牌限额（超限返回 throttled，不是错误）；
//   - 语义检索的外发只经 semantic.Controller.Query（嵌入服务的同意范围、凭据遮蔽、预算与回源核对都在那里，不在这里重做）；
//   - 审计只记模式、类型、数量与令牌名，**从不记录查询词**；返回的只是指针（类型、引用、标题、≤200 字的片段），不含全文。

const (
	agentSearchDefaultLimit  = 10
	agentSearchMaxLimit      = 20
	agentSearchMaxQueryRunes = 300
	agentSearchSnippetRunes  = 200
	agentSearchTitleRunes    = 200
	// enforce 档下命中可能被隐去，多取一些来补位；其余档位不会丢命中，按 limit 取即可。
	agentSearchEnforceFetchFactor = 2
	agentSearchEnforceFetchMax    = 40
)

const (
	agentSearchModeKeyword  = "keyword"
	agentSearchModeSemantic = "semantic"
	agentSearchModeBoth     = "both"
)

// 命中的来源：每条命中都标明是哪种检索找到的（两种分数不可比，所以不融合排序）。
const (
	agentSearchSourceKeyword  = "keyword"
	agentSearchSourceSemantic = "semantic"
)

// 结果状态。
const (
	agentSearchStatusOK          = "ok"
	agentSearchStatusUnavailable = "unavailable"
	agentSearchStatusThrottled   = "throttled"
)

// agentSearchKindOrder 是 search 工具允许的内容类型及其固定顺序（不含群聊消息）。
var agentSearchKindOrder = []string{store.SearchKindDoc, store.SearchKindTask, store.SearchKindConfirm, store.SearchKindSession, store.SearchKindMessage}

// SemanticQuerier 是 search 工具做语义检索的入口（由 *semantic.Controller 实现）。
type SemanticQuerier interface {
	Query(ctx context.Context, p semantic.QueryParams) (*semantic.QueryResult, error)
}

// SetSemanticQuerier 接入语义检索；启动时调用一次。没接入（或传 nil）时语义模式回报「不可用」。
func (s *Server) SetSemanticQuerier(q SemanticQuerier) {
	s.searchMu.Lock()
	s.semanticQuerier = q
	s.searchMu.Unlock()
}

func (s *Server) semanticQuerierOf() SemanticQuerier {
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	return s.semanticQuerier
}

func (s *Server) searchLimiterOf() *searchLimiter {
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	if s.searchLimit == nil {
		s.searchLimit = newSearchLimiter()
	}
	return s.searchLimit
}

// ---- 参数 ----

type agentSearchArgs struct {
	Query            string      `json:"query"`
	Mode             string      `json:"mode"`
	Kinds            flexStrings `json:"kinds"`
	Limit            flexInt     `json:"limit"`
	WorkflowID       string      `json:"workflow_id"`
	ProjectDirectory string      `json:"project_directory"`
	HostName         string      `json:"host_name"`
}

// agentSearchReq 是校验、归一之后的请求。
type agentSearchReq struct {
	Query            string
	Mode             string
	Kinds            []string
	KindsDefaulted   bool // 调用方没指定 kinds（用的是令牌能读的全部类型）
	Limit            int
	WorkflowID       string
	ProjectDirectory string
	HostName         string
}

func (r *agentSearchReq) wantKeyword() bool {
	return r.Mode == agentSearchModeKeyword || r.Mode == agentSearchModeBoth
}
func (r *agentSearchReq) wantSemantic() bool {
	return r.Mode == agentSearchModeSemantic || r.Mode == agentSearchModeBoth
}

// searchProblem 是 MCP 一侧的拒绝（参数形状、范围）：Code 稳定，Message 是一句带下一步的中文。
type searchProblem struct{ Code, Message string }

func parseAgentSearchArgs(raw json.RawMessage, perms model.Permissions) (*agentSearchReq, *searchProblem) {
	var a agentSearchArgs
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, &searchProblem{"invalid_input", "参数无法解析：" + err.Error()}
		}
	}
	q := strings.TrimSpace(a.Query)
	if q == "" {
		return nil, &searchProblem{"invalid_input", "缺少 query：写要找的词（关键词检索）或一句话（语义检索）"}
	}
	if n := utf8.RuneCountInString(q); n > agentSearchMaxQueryRunes {
		return nil, &searchProblem{"invalid_input", fmt.Sprintf("query 太长（%d 字，最多 %d 字）：缩成几个关键词或一句话", n, agentSearchMaxQueryRunes)}
	}
	wf := strings.TrimSpace(a.WorkflowID)
	if wf == "" {
		return nil, &searchProblem{"invalid_input", "缺少 workflow_id：用回执头里你自己的那个，search 据此确定要检索哪个项目"}
	}
	mode := strings.ToLower(strings.TrimSpace(a.Mode))
	switch mode {
	case "":
		mode = agentSearchModeKeyword
	case agentSearchModeKeyword, agentSearchModeSemantic, agentSearchModeBoth:
	default:
		return nil, &searchProblem{"invalid_input", fmt.Sprintf("未知的 mode %q：可选 keyword（默认）、semantic、both", a.Mode)}
	}
	limit := agentSearchDefaultLimit
	if a.Limit.Set {
		limit = a.Limit.V
		if limit < 1 {
			limit = 1
		}
		if limit > agentSearchMaxLimit {
			limit = agentSearchMaxLimit
		}
	}
	kinds, defaulted, prob := agentSearchKinds([]string(a.Kinds), perms)
	if prob != nil {
		return nil, prob
	}
	return &agentSearchReq{
		Query: q, Mode: mode, Kinds: kinds, KindsDefaulted: defaulted, Limit: limit,
		WorkflowID: wf, ProjectDirectory: strings.TrimSpace(a.ProjectDirectory), HostName: strings.TrimSpace(a.HostName),
	}, nil
}

// agentSearchKinds 把 kinds 参数归一成固定顺序的类型列表，并按令牌权限收窄：
// 会话轮次与用户追加（都是会话里的内容）要求令牌能读会话历史（Sessions 位）。
func agentSearchKinds(in []string, perms model.Permissions) (kinds []string, defaulted bool, prob *searchProblem) {
	allowed := func(k string) bool {
		return (k != store.SearchKindSession && k != store.SearchKindMessage) || perms.Sessions
	}
	want := map[string]bool{}
	for _, k := range in {
		k = strings.ToLower(strings.TrimSpace(k))
		switch k {
		case "":
			continue
		case store.SearchKindChat:
			return nil, false, &searchProblem{"invalid_input", "群聊消息不在 search 的范围内（用 chat 工具读群里的消息）；kinds 可选 doc、task、confirm、session、message"}
		case store.SearchKindDoc, store.SearchKindTask, store.SearchKindConfirm, store.SearchKindSession, store.SearchKindMessage:
			if !allowed(k) {
				return nil, false, &searchProblem{"invalid_input", "这个令牌没有读取会话历史的权限（Sessions），kinds 里不能含 " + k}
			}
			want[k] = true
		default:
			return nil, false, &searchProblem{"invalid_input", fmt.Sprintf("未知的 kinds 项 %q：可选 doc、task、confirm、session、message", k)}
		}
	}
	for _, k := range agentSearchKindOrder {
		if len(want) == 0 {
			if allowed(k) {
				kinds = append(kinds, k)
			}
		} else if want[k] {
			kinds = append(kinds, k)
		}
	}
	return kinds, len(want) == 0, nil
}

// ---- 输出 ----

type agentSearchHit struct {
	Kind       string   `json:"kind"`
	Ref        string   `json:"ref"`
	Title      string   `json:"title"`
	Snippet    string   `json:"snippet,omitempty"`
	Source     string   `json:"source"`
	Path       string   `json:"path,omitempty"`
	TaskID     int64    `json:"task_id,omitempty"`
	WorkflowID string   `json:"workflow_id,omitempty"`
	Status     string   `json:"status,omitempty"`
	UpdatedAt  string   `json:"updated_at,omitempty"`
	TitleMatch bool     `json:"title_match,omitempty"`
	Score      *float64 `json:"score,omitempty"`

	rawRef string // 命中在库里的引用（文档 / 任务 / 确认项的主键，会话的编号）：去重与判定权限用，不输出
}

type throttleInfo struct {
	RetryAfterSeconds int    `json:"retry_after_seconds"`
	Limit             string `json:"limit"`
	By                string `json:"by"`
}

type agentSearchProject struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type agentSearchResult struct {
	Status    string                  `json:"status"`
	Mode      string                  `json:"mode"`
	Ran       []string                `json:"ran"`
	Project   *agentSearchProject     `json:"project,omitempty"`
	Count     int                     `json:"count"`
	Hits      []agentSearchHit        `json:"hits"`
	Truncated bool                    `json:"truncated,omitempty"`
	Reason    string                  `json:"reason,omitempty"`
	Throttled map[string]throttleInfo `json:"throttled,omitempty"`
	Notes     []string                `json:"notes,omitempty"`
}

func searchFail(code, message string) (any, bool, error) {
	payload := map[string]any{"error": map[string]string{"code": code, "message": message}}
	b, _ := json.MarshalIndent(payload, "", "  ")
	return toolCallResult{Content: []mcpContentItem{{Type: "text", Text: string(b)}}, IsError: true}, true, nil
}

func roundScore(v float32) *float64 {
	f := math.Round(float64(v)*1000) / 1000
	return &f
}

// clampTotalRunes 把 s 截到总长（含末尾的省略号）不超过 n 个字：工具说明与文档里写的是「≤200 字」，
// 通用的 clampRunes 截完还会再带一个省略号（实际 201 字），这里保证对外说的上限是真的。
func clampTotalRunes(s string, n int) string {
	if rs := []rune(s); len(rs) > n {
		return string(rs[:n-1]) + "…"
	}
	return s
}

// agentHitOf 把库里的命中换成给智能体看的形状：引用写成它能直接拿去用的样子（d12 / #274 / Q151 / sess-…）。
func agentHitOf(h store.SearchHit, source string, score *float32) agentSearchHit {
	out := agentSearchHit{
		Kind: h.Kind, Title: clampTotalRunes(strings.TrimSpace(h.Title), agentSearchTitleRunes), Snippet: clampTotalRunes(strings.TrimSpace(h.Snippet), agentSearchSnippetRunes),
		Source: source, WorkflowID: h.WorkflowID, Status: h.Status, rawRef: h.Ref,
	}
	if !h.UpdatedAt.IsZero() {
		out.UpdatedAt = h.UpdatedAt.UTC().Format(time.RFC3339)
	}
	switch h.Kind {
	case store.SearchKindDoc:
		out.Ref, out.Path = "d"+h.Ref, h.Path
	case store.SearchKindTask:
		out.Ref, out.TaskID = "#"+strconv.FormatInt(h.Seq, 10), h.Seq
	case store.SearchKindConfirm:
		out.Ref = "Q" + strconv.FormatInt(h.Seq, 10)
	default:
		out.Ref = h.Ref
	}
	if source == agentSearchSourceKeyword {
		out.TitleMatch = h.TitleMatch
	}
	if score != nil {
		out.Score = roundScore(*score)
	}
	return out
}

func hitKey(h agentSearchHit) string { return h.Kind + "\x00" + h.rawRef }

// ---- 权限：逐条判定读权限 ----

// searchACL 是一次 search 调用里「调用方身份 + 项目档位」的判定上下文；档位为 off（或工作流不属于项目）时为 nil，什么都不做。
type searchACL struct {
	s             *Server
	proj          *model.Project
	identity      uint
	asserted      bool
	callerProject uint
	grants        []acl.Grant
	wfIdentity    map[string]uint
	modOwner      map[string]uint
}

func (s *Server) newSearchACL(ctx context.Context, proj *model.Project, credCtx *CredentialContext, req *agentSearchReq) *searchACL {
	if proj.ACLMode != acl.ModeAudit && proj.ACLMode != acl.ModeEnforce {
		return nil
	}
	var cred uint
	host := req.HostName
	if credCtx != nil {
		cred = credCtx.CredentialID
		if host == "" {
			host = credCtx.HostName
		}
	}
	id, asserted := s.store.ResolveCallerIdentity(ctx, req.WorkflowID, cred, host, req.ProjectDirectory, time.Now())
	a := &searchACL{s: s, proj: proj, identity: id, asserted: asserted, wfIdentity: map[string]uint{}, modOwner: map[string]uint{}}
	if asserted {
		a.callerProject = s.store.IdentityProjectID(ctx, id)
		a.grants, _ = s.store.ActiveGrantsForCaller(ctx, proj.ID, id, req.WorkflowID)
	}
	return a
}

func (a *searchACL) workflowIdentity(ctx context.Context, wf string) uint {
	if v, ok := a.wfIdentity[wf]; ok {
		return v
	}
	v := a.s.store.WorkflowIdentityID(ctx, wf)
	a.wfIdentity[wf] = v
	return v
}

func (a *searchACL) moduleOwner(ctx context.Context, module string) uint {
	if v, ok := a.modOwner[module]; ok {
		return v
	}
	v := a.s.store.ModuleOwnerFor(ctx, a.proj.ID, module)
	a.modOwner[module] = v
	return v
}

// filter 逐条判定读权限：enforce 档隐去被拒绝的命中（hidden），audit 档一律放行、只数「若强制会隐去」的条数（wouldHide）。
// 调用方没有可识别的身份时无从判定：和 project_docs 读别人文档时一样放行（assumed）。库里已经找不到的文档（刚被删）直接丢掉。
func (a *searchACL) filter(ctx context.Context, hits []agentSearchHit) (kept []agentSearchHit, hidden, wouldHide int, assumed bool) {
	if a == nil || len(hits) == 0 {
		return hits, 0, 0, false
	}
	var docIDs []uint
	for _, h := range hits {
		if h.Kind == store.SearchKindDoc {
			if id, err := strconv.ParseUint(h.rawRef, 10, 32); err == nil && id > 0 {
				docIDs = append(docIDs, uint(id))
			}
		}
	}
	facts := map[uint]store.DocACLFact{}
	if len(docIDs) > 0 {
		if m, err := a.s.store.DocACLFacts(ctx, docIDs); err == nil {
			facts = m
		}
	}
	enforce := a.proj.ACLMode == acl.ModeEnforce
	kept = make([]agentSearchHit, 0, len(hits))
	for _, h := range hits {
		var res acl.Resource
		if h.Kind == store.SearchKindDoc {
			id, _ := strconv.ParseUint(h.rawRef, 10, 32)
			f, ok := facts[uint(id)]
			if !ok {
				continue // 文档刚被删：库里取不到，宁可不给
			}
			res = acl.Resource{
				Kind: acl.KindDoc, ProjectID: a.proj.ID, ModulePath: f.ModulePath, DocPath: f.Path, DocID: f.ID, WorkflowID: f.WorkflowID,
				OwnerIdentityID: f.OwnerIdentityID, WorkflowIdentityID: a.workflowIdentity(ctx, f.WorkflowID), ModuleOwnerID: a.moduleOwner(ctx, f.ModulePath),
			}
		} else {
			res = acl.Resource{Kind: acl.KindSession, ProjectID: a.proj.ID, WorkflowID: h.WorkflowID, WorkflowIdentityID: a.workflowIdentity(ctx, h.WorkflowID)}
		}
		if !a.asserted {
			assumed = true
			kept = append(kept, h)
			continue
		}
		d := acl.Authorize(acl.Request{
			Mode:   a.proj.ACLMode,
			Caller: acl.Caller{IdentityID: a.identity, ProjectID: a.callerProject},
			Res:    res, Need: acl.RoleRead, Grants: a.grants,
		})
		switch {
		case d.Allow:
			kept = append(kept, h)
		case enforce:
			hidden++
		default:
			wouldHide++
			kept = append(kept, h)
		}
	}
	return kept, hidden, wouldHide, assumed
}

// ---- 调用 ----

func (s *Server) handleSearch(ctx context.Context, credCtx *CredentialContext, raw json.RawMessage) (any, bool, error) {
	perms := model.Permissions{}
	if credCtx != nil {
		perms = credCtx.Permissions
	}
	req, prob := parseAgentSearchArgs(raw, perms)
	if prob != nil {
		return searchFail(prob.Code, prob.Message)
	}
	proj, err := s.store.ProjectOfWorkflow(ctx, req.WorkflowID)
	if err != nil {
		return nil, true, err
	}
	if proj == nil {
		return searchFail("no_project", "这个工作流还没有归属项目：search 只在项目范围内检索。请让用户在 Web 的「项目」页把这个工作流所在的目录归入一个项目")
	}
	access, err := s.store.AgentSearchAccess(ctx)
	if err != nil {
		return nil, true, err
	}
	// 额度（#303 C）：用户在设置里调的每分钟次数，每次调用读一次，改了立即生效。
	quota, err := s.store.AgentSearchQuota(ctx)
	if err != nil {
		return nil, true, err
	}

	res := &agentSearchResult{
		Mode: req.Mode, Ran: []string{}, Hits: []agentSearchHit{}, Project: &agentSearchProject{ID: proj.ID, Name: proj.Name},
	}
	if req.KindsDefaulted && !perms.Sessions {
		res.Notes = append(res.Notes, "没有检索会话轮次：这个令牌没有读取会话历史的权限（Sessions）")
	}

	// 开关：用户在设置里控制智能体能不能用全文 / 语义。关了的部分不执行；整个模式都不能用时直接回报。
	runKeyword, runSemantic := req.wantKeyword(), req.wantSemantic()
	if runKeyword && !access.Keyword {
		runKeyword = false
		res.Notes = append(res.Notes, "全文检索没有开放给智能体：用户在设置里关闭了「允许智能体使用全文检索」")
	}
	if runSemantic && !access.Semantic {
		runSemantic = false
		res.Notes = append(res.Notes, "语义未开启：用户没有在设置里打开「允许智能体使用语义检索」（也可能整个语义检索没有开启）")
	}
	if !runKeyword && !runSemantic {
		res.Status, res.Reason = agentSearchStatusUnavailable, "disabled"
		return res, false, nil
	}

	lim := s.searchLimiterOf()
	lim.setLimits(quota)
	limKey := limiterKeyFor(credCtx)
	acls := s.newSearchACL(ctx, proj, credCtx, req)
	var (
		hidden, wouldHide     int
		assumed               bool
		keywordN, semanticN   int
		semanticState         string
		throttledPart         = map[string]throttleInfo{}
		unavailableReason     string
		unavailableReasonSeen bool
	)
	markUnavailable := func(reason string) {
		if !unavailableReasonSeen {
			unavailableReason, unavailableReasonSeen = reason, true
		}
	}
	take := func(kind searchLimitKind, part string) bool {
		ok, which, wait := lim.take(kind, limKey)
		if ok {
			return true
		}
		max := quota.KeywordPerMinute
		if kind == limitSemantic {
			max = quota.SemanticPerMinute
			if which == throttleGlobal {
				max = quota.SemanticGlobalPerMinute
			}
		}
		secs := int(math.Ceil(wait.Seconds()))
		if secs < 1 {
			secs = 1
		}
		throttledPart[part] = throttleInfo{RetryAfterSeconds: secs, Limit: fmt.Sprintf("%d/min", max), By: which}
		res.Notes = append(res.Notes, throttleNote(part, which, max, secs))
		return false
	}

	var merged []agentSearchHit
	seen := map[string]bool{}

	// ---- 全文 ----
	if runKeyword && take(limitKeyword, agentSearchSourceKeyword) {
		fetch := req.Limit
		if proj.ACLMode == acl.ModeEnforce {
			fetch = min(req.Limit*agentSearchEnforceFetchFactor, agentSearchEnforceFetchMax)
		}
		sr, err := s.store.Search(ctx, store.SearchQuery{Q: req.Query, Kinds: req.Kinds, ProjectID: proj.ID, Limit: fetch})
		var unavailable *store.SearchUnavailableError
		switch {
		case errors.As(err, &unavailable):
			markUnavailable("index_unavailable")
			res.Notes = append(res.Notes, "全文索引现在不可用（"+searchUnavailableText(unavailable)+"），没有执行全文检索")
		case err != nil:
			return nil, true, err
		case sr.TooShort:
			res.Ran = append(res.Ran, agentSearchSourceKeyword)
			res.Notes = append(res.Notes, "查询太短，没有可走全文索引的内容（只剩单个汉字、标点等）：请给两个字以上的词，或更具体的短语")
		default:
			res.Ran = append(res.Ran, agentSearchSourceKeyword)
			cands := make([]agentSearchHit, 0, len(sr.Hits))
			for _, h := range sr.Hits {
				cands = append(cands, agentHitOf(h, agentSearchSourceKeyword, nil))
			}
			kept, hd, wh, as := acls.filter(ctx, cands)
			hidden, wouldHide, assumed = hidden+hd, wouldHide+wh, assumed || as
			for _, h := range kept {
				if len(merged) >= req.Limit {
					break
				}
				if !seen[hitKey(h)] {
					seen[hitKey(h)] = true
					merged = append(merged, h)
				}
			}
			keywordN = len(merged)
			if sr.Truncated {
				res.Truncated = true
				res.Notes = append(res.Notes, "结果可能不全：扫描量触顶，换更具体的词或缩小 kinds 再试")
			}
			if sr.Building {
				res.Notes = append(res.Notes, "全文索引还在建立，结果可能不完整")
			}
		}
	}

	// ---- 语义 ----
	if runSemantic {
		switch {
		case req.Mode == agentSearchModeBoth && keywordN >= req.Limit:
			res.Notes = append(res.Notes, fmt.Sprintf("全文已经找到 %d 条（达到 limit），没有再做语义检索；想看按含义匹配的结果，改用 mode:\"semantic\"", keywordN))
		case s.semanticQuerierOf() == nil:
			markUnavailable("semantic_unavailable")
			res.Notes = append(res.Notes, "语义检索在这个服务上不可用")
		case take(limitSemantic, agentSearchSourceSemantic):
			sq, err := s.semanticQuerierOf().Query(ctx, semantic.QueryParams{Q: req.Query, ProjectID: proj.ID, Kinds: req.Kinds, Limit: req.Limit})
			switch {
			case err != nil:
				// 语义这一半失败不该拖垮已经拿到的全文结果：只在 notes 里说明；内部错误不外露细节，写日志。
				markUnavailable("semantic_error")
				var app *store.AppError
				if errors.As(err, &app) {
					res.Notes = append(res.Notes, "语义检索没有执行："+app.Message)
				} else {
					log.Printf("[mcp] search 语义检索失败：%v", err)
					res.Notes = append(res.Notes, "语义检索没有执行：服务内部错误")
				}
			case sq.State != semantic.StateOK:
				semanticState = string(sq.State)
				markUnavailable("semantic_" + semanticState)
				note := "语义检索现在不可用（" + semanticState + "）"
				if sq.Reason != "" {
					note += "：" + sq.Reason
				}
				res.Notes = append(res.Notes, note)
			default:
				res.Ran = append(res.Ran, agentSearchSourceSemantic)
				cands := make([]agentSearchHit, 0, len(sq.Hits))
				for _, h := range sq.Hits {
					score := h.Score
					cands = append(cands, agentHitOf(h.SearchHit, agentSearchSourceSemantic, &score))
				}
				kept, hd, wh, as := acls.filter(ctx, cands)
				hidden, wouldHide, assumed = hidden+hd, wouldHide+wh, assumed || as
				for _, h := range kept {
					if len(merged) >= req.Limit {
						break
					}
					if !seen[hitKey(h)] {
						seen[hitKey(h)] = true
						merged = append(merged, h)
						semanticN++
					}
				}
			}
		}
	}

	res.Hits, res.Count = merged, len(merged)
	if res.Hits == nil {
		res.Hits = []agentSearchHit{}
	}
	if len(throttledPart) > 0 {
		res.Throttled = throttledPart
	}
	switch {
	case len(res.Ran) > 0:
		res.Status = agentSearchStatusOK
	case len(throttledPart) > 0:
		res.Status = agentSearchStatusThrottled
	default:
		res.Status = agentSearchStatusUnavailable
		res.Reason = unavailableReason
	}

	s.auditAgentSearch(ctx, credCtx, proj, acls, req, res, agentSearchAuditStats{
		keywordHits: keywordN, semanticHits: semanticN, hidden: hidden, wouldHide: wouldHide, assumed: assumed, semanticState: semanticState,
	})
	return res, false, nil
}

func throttleNote(part, which string, max, secs int) string {
	name := "全文"
	if part == agentSearchSourceSemantic {
		name = "语义"
	}
	scope := "每个令牌"
	if which == throttleGlobal {
		scope = "全体令牌合计"
	}
	return fmt.Sprintf("%s检索被限流（%s每分钟最多 %d 次），%d 秒后再试", name, scope, max, secs)
}

func searchUnavailableText(u *store.SearchUnavailableError) string {
	switch u.Reason {
	case "disabled":
		return "用户在设置里关闭了全文索引"
	case "env_off":
		return "服务端用环境变量关闭了全文索引"
	case "unsupported":
		return "这个服务的数据库不支持全文索引"
	}
	return u.Reason
}

// ---- 审计 ----

type agentSearchAuditStats struct {
	keywordHits, semanticHits int
	hidden, wouldHide         int
	assumed                   bool
	semanticState             string
}

// auditAgentSearch 记一次检索：被限流的记 search.agent_throttled（同一调用方 1 分钟内一条），执行了的记 search.agent；
// 另外有命中被隐去（或「若强制会隐去」）时补一条 acl.denied（30 分钟内去重），让项目审计页的「权限不足」筛选看得到。
// detail 只含模式、类型、数量与令牌名——从不含查询词，也不含命中内容。
func (s *Server) auditAgentSearch(ctx context.Context, credCtx *CredentialContext, proj *model.Project, acls *searchACL, req *agentSearchReq, res *agentSearchResult, st agentSearchAuditStats) {
	caller := (*aclCaller)(nil)
	if acls != nil {
		caller = &aclCaller{IdentityID: acls.identity, Asserted: acls.asserted, Label: s.store.IdentityLabelOf(ctx, acls.identity), Project: proj}
	}
	scopeRef := strconv.FormatUint(uint64(proj.ID), 10)
	detail := map[string]any{
		"mode": req.Mode, "ran": res.Ran, "kinds": req.Kinds, "limit": req.Limit, "query_chars": utf8.RuneCountInString(req.Query),
	}
	if credCtx != nil {
		if credCtx.CredentialID != 0 {
			detail["credential_id"] = credCtx.CredentialID
		}
		if n := strings.TrimSpace(credCtx.CredentialName); n != "" {
			detail["credential"] = clampRunes(n, 80)
		}
	}
	if len(res.Throttled) > 0 {
		parts := make([]string, 0, len(res.Throttled))
		for _, p := range []string{agentSearchSourceKeyword, agentSearchSourceSemantic} {
			if t, ok := res.Throttled[p]; ok {
				parts = append(parts, p+":"+t.By)
			}
		}
		throttledDetail := map[string]any{"mode": req.Mode, "which": parts}
		if credCtx != nil && credCtx.CredentialID != 0 {
			throttledDetail["credential_id"] = credCtx.CredentialID
		}
		s.aclAuditIn(ctx, proj, caller, req.WorkflowID, model.AuditAgentSearchThrottled, model.AuditDeny, "project", scopeRef, "search:"+req.Mode, time.Minute, false, throttledDetail)
	}
	if len(res.Ran) == 0 {
		return
	}
	detail["hits"], detail["keyword_hits"], detail["semantic_hits"] = res.Count, st.keywordHits, st.semanticHits
	detail["hidden"], detail["would_hide"] = st.hidden, st.wouldHide
	if st.assumed {
		// 调用方没声明身份（没带 project_directory），权限无从判定、按放行处理：只在详情里标出，不改结果——
		// 很多智能体从不带这个参数，把每条检索都标成「按推断」会淹没真正需要看的记录。
		detail["assumed"] = true
	}
	if st.semanticState != "" {
		detail["semantic_state"] = st.semanticState
	}
	if len(res.Throttled) > 0 {
		detail["throttled"] = true
	}
	s.aclAuditIn(ctx, proj, caller, req.WorkflowID, model.AuditAgentSearch, model.AuditAllow, "project", scopeRef, "search:"+req.Mode, 0, false, detail)
	if acls != nil && (st.hidden > 0 || st.wouldHide > 0) {
		s.aclAudit(ctx, proj, caller, req.WorkflowID, model.AuditACLDenied, model.AuditDeny, "project", scopeRef, "search", store.AuditCrossReadDedupe,
			map[string]any{"mode": proj.ACLMode, "via": "search", "hidden": st.hidden, "would_hide": st.wouldHide, "would_deny": st.hidden == 0})
	}
}
