package sdkbridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// `agents` 子命令的库部分（#406）：启动桥、经 ListAgents 列出一个工作目录里的本地 SDK 会话（agent id、名称、最近使用时间），
// 供 Hub 的「会话」栏与手工排查使用。只读：不创建、不续接、不删除、不归档任何会话，也不读对话内容；
// 与 `models` 一样要 Key（真桥是否必须带 Key 没有验证过，按「需要」设计），不占并发名额，不读设置层。

const (
	// DefaultAgentsLimit 是 `agents` 一次最多列出的会话数（没给 --limit 时）；MaxAgentsLimit 是 --limit 的上限。
	DefaultAgentsLimit = 100
	MaxAgentsLimit     = 200
	// maxListedNameRunes 是列出的会话名的长度上限（与 --name 同一个上限）；maxListedIDBytes 是会话编号的长度上限。
	maxListedNameRunes = maxAgentNameRunes
	maxListedIDBytes   = 128
	// maxListedTimeBytes 是时间字符串的长度上限（RFC 3339 最长三十几个字节）：更长的不是时间，丢掉。
	maxListedTimeBytes = 64
	// maxAgentsPayload 是 result 里所有会话项序列化后加起来的上限：Hub 经 Exec 读输出，单次只留 64 KB，done 行被截断就读不懂了。
	// 取 40 KB，给信封与 Exec 的截断留足余量；超过就少列几项并标 truncated。
	maxAgentsPayload = 40 << 10
)

// agentsTimeout 是整个 `agents`（含启动桥）的时限：超过就以 timeout 收场，不让一个卡住的桥挂住 Hub 的任务。
// 做成变量只为让测试能把它缩短；生产代码不改它。
var agentsTimeout = 45 * time.Second

// ErrWorkspaceMissing：--workspace 指的目录在这台主机上不存在（或不是目录）。
var ErrWorkspaceMissing = errors.New("工作目录不存在")

// ErrAgentsTimeout：列出会话超过了 agentsTimeout。
var ErrAgentsTimeout = errors.New("查询本地 SDK 会话超时")

// AgentSummary 是 `agents` 输出里的一个本地 SDK 会话：只有元数据，没有提示词或对话内容。
// 时间原样取自桥（RFC 3339 字符串），认不出格式也照样给出，由消费者决定怎么显示。
type AgentSummary struct {
	AgentID      string `json:"agent_id"`
	Name         string `json:"name,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	Archived     bool   `json:"archived,omitempty"`
}

// AgentsResult 是 `agents --json` 的 done 行里的 result。
type AgentsResult struct {
	Workspace string         `json:"workspace"`
	Agents    []AgentSummary `json:"agents"` // 最近使用的在前；没有会话是空数组，不是 null
	// Truncated 为真表示还有没列出来的：超过 limit，或翻到页数上限时桥还有下一页。
	Truncated bool `json:"truncated,omitempty"`
}

// agentInfo 是桥的 ListAgents 返回的一项里垫片关心的字段（别的字段一概不读）。
type agentInfo struct {
	AgentID      string `json:"agentId"`
	Name         string `json:"name"`
	LastModified string `json:"lastModified"`
	CreatedAt    string `json:"createdAt"`
	Archived     bool   `json:"archived"`
	Local        *struct {
		Cwd string `json:"cwd"`
	} `json:"local"`
}

// listLocalAgents 分页调桥的 ListAgents，收下工作目录就是 workspace 的本地智能体（桥不一定按 cwd 筛，垫片再筛一遍；
// 已归档的也收，由调用方决定要不要）。最多翻 maxListAgentPages 页；翻到上限时桥还有下一页，beyond 为真（后面可能还有）。
// 返回的是桥给的顺序，不排序、不去重。
func (r *runner) listLocalAgents(ctx context.Context, b *Bridge) (items []agentInfo, beyond bool, err error) {
	cursor := ""
	for page := 0; page < maxListAgentPages; page++ {
		opts := map[string]any{"limit": 100, "cwd": r.cfg.Workspace, "apiKey": r.cfg.APIKey}
		if cursor != "" {
			opts["cursor"] = cursor
		}
		var resp struct {
			Items      []agentInfo `json:"items"`
			NextCursor string      `json:"nextCursor"`
		}
		if err := b.Client.Unary(ctx, svcAgent, "ListAgents", map[string]any{"options": opts}, &resp); err != nil {
			return nil, false, err
		}
		for _, it := range resp.Items {
			if it.AgentID == "" || it.Local == nil || !sameDir(it.Local.Cwd, r.cfg.Workspace) {
				continue
			}
			items = append(items, it)
		}
		if resp.NextCursor == "" {
			return items, false, nil
		}
		cursor = resp.NextCursor
	}
	return items, true, nil
}

// ListAgents 启动桥、列出 cfg.Workspace 里的本地 SDK 会话。limit <= 0 用 DefaultAgentsLimit，超过 MaxAgentsLimit 按上限算。
// 用到 cfg 的：APIKey（必填）、Workspace（绝对路径、必须存在）、StateDir（必填）、BridgeBin / BridgeSHA256、BaseEnv、PassEnv、KeyInEnv、
// 启动与关闭的时限、Stderr（诊断行，已脱敏）。
func ListAgents(ctx context.Context, cfg RunConfig, limit int) (AgentsResult, error) {
	res := AgentsResult{Workspace: cfg.Workspace, Agents: []AgentSummary{}}
	r := &runner{cfg: cfg, redact: NewRedactor(), out: io.Discard, errw: cfg.Stderr,
		stopCh: make(chan struct{}), streamDone: make(chan struct{}), runIDCh: make(chan struct{})}
	if r.errw == nil {
		r.errw = io.Discard
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return res, ErrNoKey
	}
	r.redact.Add(cfg.APIKey)
	switch {
	case strings.TrimSpace(cfg.StateDir) == "":
		return res, modelErrorf("没有状态目录：用 --state-dir 或 RELAYMESH_SDK_STATE_DIR")
	case cfg.Workspace == "" || !filepath.IsAbs(cfg.Workspace):
		return res, modelErrorf("--workspace 必须是绝对路径")
	}
	if st, err := os.Stat(cfg.Workspace); err != nil || !st.IsDir() {
		return res, ErrWorkspaceMissing
	}
	switch {
	case limit <= 0:
		limit = DefaultAgentsLimit
	case limit > MaxAgentsLimit:
		limit = MaxAgentsLimit
	}

	lctx, cancel := context.WithTimeout(ctx, agentsTimeout)
	defer cancel()
	b, cleanup, err := r.launchBridge(lctx, false)
	if err != nil {
		return res, r.agentsErr(lctx, err)
	}
	defer cleanup()
	items, beyond, err := r.listLocalAgents(lctx, b)
	if err != nil {
		return res, r.agentsErr(lctx, err)
	}

	agents, cut := r.summarize(items, limit)
	res.Agents = agents
	res.Truncated = cut || beyond
	return res, nil
}

// summarize 把桥给的原始项整理成输出：最近使用的在前（认不出时间的排最后，同时间保持桥给的顺序）；同一个编号只留第一次出现的
// （翻页时桥的游标不保证不重复）；编号不合格的丢掉；最多 limit 个，还有更多时 cut 为真。名字过 listedName（抹机密、一行、限长）。
func (r *runner) summarize(items []agentInfo, limit int) (out []AgentSummary, cut bool) {
	sorted := append([]agentInfo(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool { return modifiedAt(sorted[i]).After(modifiedAt(sorted[j])) })
	out = []AgentSummary{}
	seen := make(map[string]bool, len(sorted))
	size := 0
	for _, it := range sorted {
		if !listableID(it.AgentID) || seen[it.AgentID] {
			continue
		}
		seen[it.AgentID] = true
		if len(out) >= limit {
			return out, true
		}
		item := AgentSummary{
			AgentID: it.AgentID, Name: r.listedName(it.Name), LastModified: listedTime(it.LastModified),
			CreatedAt: listedTime(it.CreatedAt), Archived: it.Archived,
		}
		b, err := json.Marshal(item)
		if err != nil {
			continue
		}
		if size+len(b)+1 > maxAgentsPayload {
			return out, true
		}
		size += len(b) + 1
		out = append(out, item)
	}
	return out, false
}

// listedTime 取桥给的时间字符串：去掉首尾空白，长得不像时间（太长）的丢掉。格式不校验，原样交给消费者。
func listedTime(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxListedTimeBytes {
		return ""
	}
	return s
}

// agentsErr 把「自己的时限到了」认成 ErrAgentsTimeout；调用方自己的 ctx 被取消（用户 / Hub 要停）时 own.Err() 是 Canceled，保持原样，
// 让 Classify 当取消处理（退出码 130）。
func (r *runner) agentsErr(own context.Context, err error) error {
	if errors.Is(own.Err(), context.DeadlineExceeded) {
		return ErrAgentsTimeout
	}
	return err
}

// modifiedAt 取一项的最近使用时间；认不出是零值（排最后）。
func modifiedAt(it agentInfo) time.Time {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(it.LastModified))
	if err != nil {
		return time.Time{}
	}
	return t
}

// listableID 报告桥给的会话编号能不能列出来：非空、不过长、是合法 UTF-8、没有空白与控制字符（它会被拼进 --resume 与界面）。
func listableID(id string) bool {
	if id == "" || len(id) > maxListedIDBytes || !utf8.ValidString(id) {
		return false
	}
	for _, c := range id {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// listedName 整理会话名：先抹掉机密、压成一行，再截到 maxListedNameRunes 个字符（超出的加省略号）。
func (r *runner) listedName(name string) string {
	s := strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, r.redact.String(name))
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxListedNameRunes {
		return s
	}
	return string([]rune(s)[:maxListedNameRunes-1]) + "…"
}
