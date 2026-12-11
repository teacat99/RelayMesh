package terminal

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// ---------- SDK 页的「会话」栏（#406）----------
//
// 列出一个工作流在某台主机、某个目录里的 SDK 会话（agent id），并标出各个预设「下次接着哪个」。数据有两处来源，界面把它们并成一张表：
//   - 主机上的列表：垫片 `agents --json`（见 internal/sdkbridge/agents.go）经 ExecService 在主机上只读地查一次，结果缓存 sdkSessionsTTL；
//   - Hub 自己记得的：工作流的 SDK 对话记忆与最近的 SDK 运行记录（launcher_sdk_conv.go 用的同一批数据）。
//
// 查询只在人展开这一栏 / 点刷新时发生：不轮询、不进后台自动检测；「需批准」的主机不会替人发起（要点刷新）。
// 本文件是纯数据部分：视图、垫片输出的解析与翻译、两处来源的合并；任务与缓存在 sdk_sessions_run.go。

const (
	// sdkCapAgentsList 是垫片声明「能列出工作目录里的本地 SDK 会话」的能力名（垫片 shimCapabilities 里的名字，
	// TestSDKCapabilitiesStayInStepWithTheShim 对照；只增不改名）。
	sdkCapAgentsList = "agents-list-v1"
	// sdkKindSessions 是「查主机上的会话」任务的种类：只读，不是 sdkOp*（不占主机卡片的操作槽，也不改变主机现状）。
	sdkKindSessions = "sessions"
	// sdkSessionsTTL 是查询结果的缓存时间：反复展开这一栏不会反复在主机上执行命令。
	sdkSessionsTTL = 60 * time.Second
	// sdkSessionsTimeout 是命令的最长运行时间（秒）：垫片自己 45 秒收场，多留启动与输出的余量。
	sdkSessionsTimeout = 60
	// sdkSessionsMaxItems 是回给界面的会话条数上限（主机上的与 Hub 记着的合起来）。
	sdkSessionsMaxItems = 200
	// sdkSessionsCacheDirs 是每台主机最多缓存几个工作目录的结果（目录来自预设，本来就不多；多出来的丢最旧的）。
	sdkSessionsCacheDirs = 32
	// sdkSessionNameRunes 是会话名的显示上限（垫片已经截过一次，这里再认一次）。
	sdkSessionNameRunes = 80
)

// sdkSessionsWait 是 REST 同步等一次查询多久；没完成就回「进行中」，界面轮询。（是变量只为让测试能缩短它。）
var sdkSessionsWait = 25 * time.Second

// 「会话」栏的状态（SDKSessionsView.State）。
const (
	SDKSessOK          = "ok"          // 主机上的列表拿到了
	SDKSessIdle        = "idle"        // 还没向主机查询：这台主机是「需批准」模式，查询要先批准，由人点「刷新」发起
	SDKSessLoading     = "loading"     // 查询正在主机上运行
	SDKSessPending     = "pending"     // 查询在等人批准
	SDKSessFailed      = "failed"      // 查询失败（Code / Message / Next 说明原因）
	SDKSessBlocked     = "blocked"     // 现在不能在这台主机上执行命令（离线、没开模型访问、已暂停、只读……）
	SDKSessUnsupported = "unsupported" // 这类主机不支持 Hub 一键管理（Windows、Android、SSH）
	SDKSessNoShim      = "no_shim"     // 主机上没有垫片
	SDKSessShimOld     = "shim_old"    // 垫片太旧，还不会列出会话
	SDKSessBusy        = "busy"        // 这台主机上正在安装 / 回退 / 更新，等它完成
	SDKSessNoPreset    = "no_preset"   // 这个工作流在这台主机上没有 SDK 预设：不知道该查哪个目录
)

// SDKSessionsView 是「会话」栏的全部内容。
type SDKSessionsView struct {
	State   string `json:"state"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
	Next    string `json:"next,omitempty"`

	MachineCode string `json:"machine_code"`
	WorkflowID  string `json:"workflow_id,omitempty"`
	// Dir 是这次查询的工作目录（主机上的绝对路径）；Dirs 是这台主机上（这个工作流的）SDK 预设用到的全部目录，多于一个时界面让人选。
	Dir  string   `json:"dir,omitempty"`
	Dirs []string `json:"dirs"`

	// Presets 是这个目录里的 SDK 预设，以及各自「下次接着哪个会话」。
	Presets  []SDKSessionPreset `json:"presets"`
	Sessions []SDKSessionItem   `json:"sessions"`

	// HostListed 为真表示主机上的会话列表拿到了（本次或缓存）；只有为真，「主机上找不到」才说得出口。
	HostListed bool `json:"host_listed"`
	// Truncated 为真表示主机上的会话比列表多（超过了一次查询的条数 / 体积上限）。
	Truncated bool `json:"truncated,omitempty"`
	// CheckedAt 是这份主机列表（或失败结论）的取得时间；RunID 是产生它的那次运行（可以去 ExecMesh 的历史里看原始输出）。
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	RunID     string     `json:"run_id,omitempty"`
	// Cached 为真表示回的是缓存；Throttled 为真表示这次手动刷新被节流（同一目录 sdkRefreshGap 内只认一次）。
	Cached    bool `json:"cached,omitempty"`
	Throttled bool `json:"throttled,omitempty"`
}

// SDKSessionPreset 是一条 SDK 预设在「会话」栏里的样子：下次运行会怎样接对话。
type SDKSessionPreset struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Mode 是下次运行接对话的方式（与 SessionLauncherView.Mode 同一口径）：resume（指定会话）/ new（新会话）/ continue（最近会话）。
	Mode string `json:"mode"`
	// Conv 是 resume 下次要接的对话：预设里固定的，或这个工作流里 SDK 记着的；还不知道是空（Problem 说明）。
	Conv string `json:"conversation_id,omitempty"`
	// Pinned 为真表示 Conv 是预设里固定的编号（不是 Hub 记着的）。
	Pinned bool `json:"pinned,omitempty"`
	// NextConv 只用于 continue：按主机上的列表，垫片会接最近一个没归档的；没拿到列表或列表里没有时为空。
	NextConv string `json:"next_conversation_id,omitempty"`
	// Problem 是这条预设此刻没法按这个方式运行的原因（目前只有「还不知道要接着哪个对话」）。
	Problem string `json:"problem,omitempty"`
}

// SDKSessionItem 是表里的一行：一个 SDK 会话。
type SDKSessionItem struct {
	ID           string     `json:"id"`
	Name         string     `json:"name,omitempty"`
	LastModified *time.Time `json:"last_modified,omitempty"` // 主机报的最近使用时间
	CreatedAt    *time.Time `json:"created_at,omitempty"`
	Archived     bool       `json:"archived,omitempty"`
	// Source 是这一行从哪来：host（只在主机的列表里）/ hub（只在 Hub 的记录里）/ both（两边都有）。
	Source string `json:"source"`
	// HubUsedAt 是 Hub 最近一次用它跑过的时间；Remembered 为真表示它是这个工作流现在记着的 SDK 对话。
	HubUsedAt  *time.Time `json:"hub_used_at,omitempty"`
	Remembered bool       `json:"remembered,omitempty"`
	// NextFor 是「下次接着它」的预设名字（resume 固定的 / 记着的，或 continue 的最近一个）。
	NextFor []string `json:"next_for,omitempty"`
	// Missing 为真表示 Hub 记着它，但主机的列表里没有（只在列表完整时才下这个结论）：对话可能被删了、换了目录，或桥的状态被清过。
	Missing bool `json:"missing,omitempty"`
}

// ---------- 垫片输出的解析与翻译 ----------

// sdkAgentRow 是主机列表里的一个会话（已清理）。
type sdkAgentRow struct {
	ID           string
	Name         string
	LastModified *time.Time
	CreatedAt    *time.Time
	Archived     bool
}

// sdkAgentsResult 是垫片 `agents --json` 的 result（已清理）。
type sdkAgentsResult struct {
	Agents    []sdkAgentRow
	Truncated bool
}

// sdkSessionsResult 是一次查询的终态（已翻成人话）。State 只会是 ok / failed / no_shim / shim_old。
type sdkSessionsResult struct {
	State   string
	Code    string
	Message string
	Next    string
	Agents  *sdkAgentsResult
	RunID   string
	At      time.Time
}

// sdkAgentsWire 是垫片 done 行里 result 的形状（internal/sdkbridge.AgentsResult）。
type sdkAgentsWire struct {
	Workspace string `json:"workspace"`
	Agents    []struct {
		AgentID      string `json:"agent_id"`
		Name         string `json:"name"`
		LastModified string `json:"last_modified"`
		CreatedAt    string `json:"created_at"`
		Archived     bool   `json:"archived"`
	} `json:"agents"`
	Truncated bool `json:"truncated"`
}

// parseSDKTime 读垫片转来的时间（桥给的 RFC 3339 字符串）：太长的、认不出的都当没有。
func parseSDKTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	t = t.UTC()
	return &t
}

// parseSDKAgents 读 done 行的 result。每一项都是不可信的：编号必须是 Hub 自己认的对话编号写法（否则 Hub 没法拿它拼 --resume，列出来也没用），
// 重复的只留第一个，名字过清理并限长，条数封顶 sdkSessionsMaxItems。agents 不是数组（缺失 / null）当作读不懂。
func parseSDKAgents(raw json.RawMessage) (*sdkAgentsResult, bool) {
	var w sdkAgentsWire
	if len(raw) == 0 || json.Unmarshal(raw, &w) != nil || w.Agents == nil {
		return nil, false
	}
	res := &sdkAgentsResult{Truncated: w.Truncated, Agents: make([]sdkAgentRow, 0, min(len(w.Agents), sdkSessionsMaxItems))}
	seen := make(map[string]bool, len(w.Agents))
	for _, a := range w.Agents {
		if !headlessChatRe.MatchString(a.AgentID) || seen[a.AgentID] {
			continue
		}
		if len(res.Agents) >= sdkSessionsMaxItems {
			res.Truncated = true
			break
		}
		seen[a.AgentID] = true
		res.Agents = append(res.Agents, sdkAgentRow{
			ID: a.AgentID, Name: sdkText(a.Name, sdkSessionNameRunes),
			LastModified: parseSDKTime(a.LastModified), CreatedAt: parseSDKTime(a.CreatedAt), Archived: a.Archived,
		})
	}
	return res, true
}

// sdkSessionGuides 是 agents 子命令的错误码（垫片稳定的码，见 cmd/relaymesh-sdk-agent/agents_cmd.go）对应的人话与下一步。
// 码是约定（别改名），文字可以改；不认识的码（新版垫片新增的）照实说，不编造含义。
var sdkSessionGuides = map[string]sdkGuide{
	"no_key":               {"这台主机上找不到 Cursor API Key", "在主机上设置 CURSOR_API_KEY 环境变量或密钥文件；或在 SDK 页的「环境与设置」里设置「Hub 保管的 Key」，并把预设的 Key 来源改成「Hub 保管」。"},
	"invalid_key_file":     {"主机上的 Key 文件不能用（权限不安全或内容不对）", "把 Key 文件改成只有你自己能读写（chmod 600），内容只放一把 Key。"},
	"key_ticket_rejected":  {"Hub 没有交出 Key（票据过期、已用过，或 Hub 里没有可用的 Key）", "点「刷新」重试；仍然不行就到「环境与设置」检查 Hub 保管的 Key 与 Hub 对外地址。"},
	"workspace_missing":    {"这个工作目录在主机上不存在", "检查预设里的工作目录；目录被删除或改名后，里面的 SDK 会话也就找不到了。"},
	"timeout":              {"查询超时", "桥刚启动时可能很慢，或主机很忙；稍后点「刷新」重试。"},
	"bridge_missing":       {"这台主机上没有官方桥", "到上方的「SDK 桥」里点「安装」。"},
	"bridge_incompatible":  {"桥的版本与垫片不兼容", "到上方的「SDK 桥」里更新桥（或回退到上一个版本）。"},
	"bridge_start_timeout": {"桥没能在规定时间内启动", "稍后重试；反复出现就到「SDK 桥」里重新安装。"},
	"bridge_crashed":       {"桥启动后意外退出", "到主机上手动运行同样的命令看 stderr；必要时重新安装桥。"},
	"unauthenticated":      {"Cursor 拒绝了这把 Key", "检查 Key 是否有效、是否过期。"},
	"permission_denied":    {"这把 Key 没有权限列出会话", "换一把有权限的 Key。"},
	"unavailable":          {"Cursor 服务暂时不可用", "稍后重试。"},
	"invalid_argument":     {"垫片不接受这次的参数", "更新主机上的垫片后再试。"},
}

// shimRejectedAgents 判断一次运行是不是旧垫片对 `agents --json …` 的反应：不认识 --json，读参数时就以用法错误退出（退出码 2）。
func shimRejectedAgents(o sdkRunOutcome) bool {
	return o.ExitCode != nil && *o.ExitCode == 2 && strings.Contains(o.Stderr, "不认识的参数")
}

// deriveSDKSessions 把一次会话查询的运行结果翻成终态。
func deriveSDKSessions(o sdkRunOutcome) sdkSessionsResult {
	if r, ended := deriveRunEnded(o); ended {
		return sdkSessionsResult{State: SDKSessFailed, Code: r.Code, Message: r.Message, Next: r.Next}
	}
	out := parseSDKOutput(o.Stdout)
	f := out.Final
	switch {
	case out.Probe == "no_shim":
		return sdkSessionsResult{State: SDKSessNoShim, Message: "这台主机上没有 SDK 垫片，没法查询会话", Next: "到上方的「环境与设置」里点「安装垫片」。"}
	case f == nil:
		if shimRejectedAgents(o) {
			return sdkSessionsResult{State: SDKSessShimOld, Message: "这台主机上的垫片太旧，还不会列出会话", Next: "到上方的「环境与设置」里点「更新垫片」。"}
		}
		r := deriveNoFinal(o)
		return sdkSessionsResult{State: SDKSessFailed, Code: r.Code, Message: r.Message, Next: r.Next}
	case f.Event == "error":
		g, msg := guideFailureText(sdkSessionGuides, f.Code, f.Message)
		return sdkSessionsResult{State: SDKSessFailed, Code: f.Code, Message: msg, Next: g.Next}
	case f.Action != "agents":
		g := sdkGuides["unparseable"]
		return sdkSessionsResult{State: SDKSessFailed, Code: "unparseable", Message: "垫片的回应与请求的操作对不上（" + sdkText(f.Action, 16) + "）", Next: g.Next}
	}
	agents, ok := parseSDKAgents(f.Result)
	if !ok {
		g := sdkGuides["unparseable"]
		return sdkSessionsResult{State: SDKSessFailed, Code: "unparseable", Message: g.Title, Next: g.Next}
	}
	return sdkSessionsResult{State: SDKSessOK, Agents: agents}
}

// newestActiveAgent 是垫片 `--continue` 会接的那个会话：主机列表里最近使用的、没归档的；时间认不出的排在最后。没有返回空串。
func newestActiveAgent(host *sdkAgentsResult) string {
	if host == nil {
		return ""
	}
	best, bestAt := "", time.Time{}
	for _, a := range host.Agents {
		if a.Archived {
			continue
		}
		var at time.Time
		if a.LastModified != nil {
			at = *a.LastModified
		}
		if best == "" || at.After(bestAt) {
			best, bestAt = a.ID, at
		}
	}
	return best
}

// ---------- 合并 ----------

// sdkHubSession 是 Hub 自己记得的一个 SDK 会话：工作流在这台主机这个目录里接过它。
type sdkHubSession struct {
	ID     string
	UsedAt *time.Time // 最近一次运行开始的时间；只在记忆里（没有对应的运行记录）时为空
}

// mergeSDKSessions 把主机上的列表、Hub 记得的会话与各预设的「下次接哪个」并成一张表。
//
// host 为空表示这次没拿到主机列表（失败 / 被挡 / 还没查）：只列 Hub 记得的，也不下「主机上找不到」的结论。
// host 被截断（主机上的比列表多）时同样不下这个结论——Hub 记着的那个可能就在没列出来的那部分里。
// 排序：被预设「下次接着」的在前，其余按最近使用（主机时间与 Hub 用过的时间取较晚者）从新到旧，认不出时间的排最后。
func mergeSDKSessions(host *sdkAgentsResult, hub []sdkHubSession, remembered string, presets []SDKSessionPreset) []SDKSessionItem {
	type acc struct {
		item          SDKSessionItem
		inHost, inHub bool
	}
	accs := map[string]*acc{}
	var order []string
	get := func(id string) *acc {
		a := accs[id]
		if a == nil {
			a = &acc{item: SDKSessionItem{ID: id}}
			accs[id] = a
			order = append(order, id)
		}
		return a
	}
	if host != nil {
		for _, r := range host.Agents {
			a := get(r.ID)
			a.inHost = true
			a.item.Name, a.item.LastModified, a.item.CreatedAt, a.item.Archived = r.Name, r.LastModified, r.CreatedAt, r.Archived
		}
	}
	for _, h := range hub {
		a := get(h.ID)
		a.inHub = true
		if h.UsedAt != nil && (a.item.HubUsedAt == nil || h.UsedAt.After(*a.item.HubUsedAt)) {
			a.item.HubUsedAt = h.UsedAt
		}
	}
	if remembered != "" {
		a := get(remembered)
		a.inHub = true
		a.item.Remembered = true
	}
	for _, p := range presets {
		id := ""
		switch p.Mode {
		case store.HeadlessSourceResume:
			id = p.Conv
		case store.HeadlessSourceContinue:
			id = p.NextConv
		}
		if id == "" {
			continue
		}
		a := get(id)
		if p.Mode == store.HeadlessSourceResume {
			a.inHub = true // 预设（或工作流）自己记着这个编号
		}
		a.item.NextFor = append(a.item.NextFor, p.Name)
	}

	items := make([]SDKSessionItem, 0, len(order))
	for _, id := range order {
		a := accs[id]
		it := a.item
		switch {
		case a.inHost && a.inHub:
			it.Source = "both"
		case a.inHost:
			it.Source = "host"
		default:
			it.Source = "hub"
		}
		it.Missing = !a.inHost && host != nil && !host.Truncated
		items = append(items, it)
	}
	latest := func(it SDKSessionItem) time.Time {
		var t time.Time
		if it.LastModified != nil {
			t = *it.LastModified
		}
		if it.HubUsedAt != nil && it.HubUsedAt.After(t) {
			t = *it.HubUsedAt
		}
		return t
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if (len(a.NextFor) > 0) != (len(b.NextFor) > 0) {
			return len(a.NextFor) > 0
		}
		if ta, tb := latest(a), latest(b); !ta.Equal(tb) {
			return ta.After(tb)
		}
		return a.ID < b.ID
	})
	if len(items) > sdkSessionsMaxItems {
		items = items[:sdkSessionsMaxItems]
	}
	return items
}
