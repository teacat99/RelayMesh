//go:build unix

package sdkbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// #406：`agents` 子命令的库部分——经假桥的 ListAgents 列出一个工作目录里的本地 SDK 会话。
// 关心的都是边角：按目录再筛一遍、已归档的怎么标、翻页与页数上限、limit 截断取的是最新的那些、没有 Key / 目录不存在 / 桥缺失 /
// 超时 / 取消各自的错误、名字里的机密与控制字符。

func agentIDs(res AgentsResult) []string {
	ids := make([]string, 0, len(res.Agents))
	for _, a := range res.Agents {
		ids = append(ids, a.AgentID)
	}
	return ids
}

func TestListAgentsListsTheWorkspaceNewestFirst(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{ListIgnoresCwd: true}) // 桥不按目录筛：别的目录的会话要靠垫片挡掉
	named := seedAgent("agent-b", lab.ws, 20, false)
	named["name"] = "第二个会话"
	seedAgents(t, lab,
		seedAgent("agent-a", lab.ws, 10, false), named, seedAgent("agent-c", lab.ws, 30, true),
		seedAgent("agent-foreign", "/somewhere/else", 40, false))

	res, err := ListAgents(context.Background(), lab.cfg(""), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := agentIDs(res), []string{"agent-c", "agent-b", "agent-a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("会话 = %v，想要 %v（最近使用的在前，别的目录的不列）", got, want)
	}
	if res.Workspace != lab.ws || res.Truncated {
		t.Errorf("结果 = %+v", res)
	}
	byID := map[string]AgentSummary{}
	for _, a := range res.Agents {
		byID[a.AgentID] = a
	}
	if !byID["agent-c"].Archived || byID["agent-b"].Archived || byID["agent-a"].Archived {
		t.Errorf("只有 agent-c 是已归档的：%+v", res.Agents)
	}
	if byID["agent-b"].Name != "第二个会话" || byID["agent-a"].Name != "" {
		t.Errorf("名称不对：%+v", res.Agents)
	}
	if got := byID["agent-b"].LastModified; got != "2026-12-01T00:00:20Z" {
		t.Errorf("last_modified = %q", got)
	}
	if got := byID["agent-b"].CreatedAt; got != "2026-12-01T00:00:20Z" {
		t.Errorf("created_at = %q", got)
	}
	if got := lab.count(mList); got != 1 {
		t.Errorf("ListAgents 调了 %d 次，想要 1", got)
	}
	if lab.count(mCreate)+lab.count(mResume)+lab.count(mSend) != 0 {
		t.Errorf("列会话是只读的，不能新建 / 续接 / 发消息：%v", lab.methods())
	}
	lab.assertBridgesGone()
}

func TestListAgentsEmptyWorkspaceIsAnEmptyListNotNull(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	res, err := ListAgents(context.Background(), lab.cfg(""), 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Agents == nil || len(res.Agents) != 0 || res.Truncated {
		t.Fatalf("没有会话应当是空数组且没有截断：%+v", res)
	}
}

func TestListAgentsPagingAndLimits(t *testing.T) {
	seedN := func(ws string, n int) []map[string]any {
		var out []map[string]any
		for i := 0; i < n; i++ {
			out = append(out, map[string]any{
				"agentId": fmt.Sprintf("agent-%03d", i), "cwd": ws,
				"createdAt":    time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second).Format(time.RFC3339),
				"lastModified": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second).Format(time.RFC3339),
			})
		}
		return out
	}
	cases := []struct {
		name      string
		sc        fakebridge.Scenario
		n, limit  int
		wantLen   int
		wantFirst string
		lists     int
		truncated bool
	}{
		{"翻页收齐", fakebridge.Scenario{ListPageSize: 2}, 5, 0, 5, "agent-004", 3, false},
		{"翻到页数上限桥还有下一页：标截断", fakebridge.Scenario{ListPageSize: 1}, 7, 0, maxListAgentPages, "agent-006", maxListAgentPages, true},
		{"正好翻完最后一页：不算截断", fakebridge.Scenario{ListPageSize: 1}, maxListAgentPages, 0, maxListAgentPages, "agent-004", maxListAgentPages, false},
		{"超过 limit：留最新的那些并标截断", fakebridge.Scenario{}, 4, 2, 2, "agent-003", 1, true},
		{"正好等于 limit：不截断", fakebridge.Scenario{}, 4, 4, 4, "agent-003", 1, false},
		{"limit 超过上限按上限算", fakebridge.Scenario{}, MaxAgentsLimit + 1, MaxAgentsLimit + 50, MaxAgentsLimit, fmt.Sprintf("agent-%03d", MaxAgentsLimit), 1, true},
		{"没给 limit 用默认值", fakebridge.Scenario{}, DefaultAgentsLimit + 1, 0, DefaultAgentsLimit, fmt.Sprintf("agent-%03d", DefaultAgentsLimit), 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newRunLab(t, tc.sc)
			seedAgents(t, lab, seedN(lab.ws, tc.n)...)
			res, err := ListAgents(context.Background(), lab.cfg(""), tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Agents) != tc.wantLen || res.Truncated != tc.truncated {
				t.Fatalf("列出 %d 个、truncated=%v；想要 %d 个、truncated=%v", len(res.Agents), res.Truncated, tc.wantLen, tc.truncated)
			}
			if res.Agents[0].AgentID != tc.wantFirst {
				t.Errorf("第一个 = %s，想要 %s（最近使用的在前）", res.Agents[0].AgentID, tc.wantFirst)
			}
			if got := lab.count(mList); got != tc.lists {
				t.Errorf("ListAgents 调了 %d 次，想要 %d", got, tc.lists)
			}
		})
	}
}

func TestListAgentsRefusesBeforeLaunchingTheBridge(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	good := lab.cfg("")
	mut := func(f func(*RunConfig)) RunConfig { c := good; f(&c); return c }
	cases := []struct {
		name string
		cfg  RunConfig
		is   error
		text string
	}{
		{"没有 Key", mut(func(c *RunConfig) { c.APIKey = "  " }), ErrNoKey, ""},
		{"没有状态目录", mut(func(c *RunConfig) { c.StateDir = "" }), nil, "没有状态目录"},
		{"工作目录不是绝对路径", mut(func(c *RunConfig) { c.Workspace = "relative/dir" }), nil, "必须是绝对路径"},
		{"工作目录是空的", mut(func(c *RunConfig) { c.Workspace = "" }), nil, "必须是绝对路径"},
		{"工作目录不存在", mut(func(c *RunConfig) { c.Workspace = filepath.Join(c.Workspace, "no-such-dir") }), ErrWorkspaceMissing, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ListAgents(context.Background(), tc.cfg, 0)
			if err == nil {
				t.Fatal("应该拒绝")
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("错误 = %v，想要 %v", err, tc.is)
			}
			if tc.text != "" && !strings.Contains(err.Error(), tc.text) {
				t.Errorf("错误 = %v，应含 %q", err, tc.text)
			}
		})
	}
	if lab.count(mList) != 0 {
		t.Errorf("这些情况都不该走到 ListAgents：%v", lab.methods())
	}
	// 工作目录是个文件而不是目录：也算不存在
	file := filepath.Join(lab.dir, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListAgents(context.Background(), mut(func(c *RunConfig) { c.Workspace = file }), 0); !errors.Is(err, ErrWorkspaceMissing) {
		t.Errorf("工作目录是个文件：错误 = %v", err)
	}
}

func TestListAgentsBridgeMissingIsClassified(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	cfg := lab.cfg("")
	cfg.BridgeBin = filepath.Join(lab.dir, "no-such-bridge")
	_, err := ListAgents(context.Background(), cfg, 0)
	if !errors.Is(err, ErrBridgeMissing) {
		t.Fatalf("错误 = %v，想要 ErrBridgeMissing", err)
	}
	if f := Classify(err); f.Code != CodeBridgeMissing {
		t.Errorf("分类 = %+v", f)
	}
}

func TestListAgentsTimeoutAndCancelAreDistinct(t *testing.T) {
	old := agentsTimeout
	agentsTimeout = 1500 * time.Millisecond
	t.Cleanup(func() { agentsTimeout = old })

	lab := newRunLab(t, fakebridge.Scenario{ReadyDelayMs: 30000}) // 桥迟迟不 ready
	start := time.Now()
	_, err := ListAgents(context.Background(), lab.cfg(""), 0)
	if !errors.Is(err, ErrAgentsTimeout) {
		t.Fatalf("自己的时限到了：错误 = %v，想要 ErrAgentsTimeout", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("超时之后 %v 才返回", d)
	}
	lab.assertBridgesGone()

	// 调用方自己取消：不能被说成超时（Classify 认成取消，退出码 130）
	lab2 := newRunLab(t, fakebridge.Scenario{ReadyDelayMs: 30000})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }() // 远早于 agentsTimeout（1.5 秒）
	_, err = ListAgents(ctx, lab2.cfg(""), 0)
	if err == nil || errors.Is(err, ErrAgentsTimeout) {
		t.Fatalf("被取消：错误 = %v，不该是超时", err)
	}
	if !Classify(err).Cancelled {
		t.Errorf("被取消应当认成取消：%+v", Classify(err))
	}
	lab2.assertBridgesGone()
}

func TestListAgentsBridgeErrorIsPassedThrough(t *testing.T) {
	// ListAgents 本身失败（Key 无效、桥不支持……）要原样分类，不能被吞成「没有会话」。
	lab := newRunLab(t, fakebridge.Scenario{ListError: &fakebridge.ErrSpec{Code: "unauthenticated", Message: "bad key"}})
	_, err := ListAgents(context.Background(), lab.cfg(""), 0)
	if err == nil {
		t.Fatal("桥返回了错误，不能当成空列表")
	}
	if f := Classify(err); f.Code != "unauthenticated" {
		t.Errorf("分类 = %+v", f)
	}
}

func TestSummarizeAgents(t *testing.T) {
	const secret = "sk-secret-key-123"
	r := &runner{redact: NewRedactor(secret)}
	long := strings.Repeat("长", maxListedNameRunes+20)
	items := []agentInfo{
		{AgentID: "a1", LastModified: "2026-12-01T00:00:10Z", CreatedAt: " 2026-12-01T00:00:01Z ", Name: "  含\n换行\t和\x00控制符 " + secret + "  "},
		{AgentID: "a1", LastModified: "2026-12-01T00:00:99Z", Name: "重复的编号只留第一次出现的"},
		{AgentID: "bad id", LastModified: "2026-12-01T00:00:50Z"},
		{AgentID: strings.Repeat("x", maxListedIDBytes+1), LastModified: "2026-12-01T00:00:51Z"},
		{AgentID: "ctrl\x01", LastModified: "2026-12-01T00:00:52Z"},
		{AgentID: "bad\xffutf8", LastModified: "2026-12-01T00:00:53Z"},
		{AgentID: "", LastModified: "2026-12-01T00:00:54Z"},
		{AgentID: "a2", LastModified: "不是时间", Name: long},
		{AgentID: "a3", LastModified: "2026-12-01T00:00:30Z", Archived: true},
		{AgentID: "a4", LastModified: "也不是时间"},
		{AgentID: "a5", LastModified: "2026-12-01T00:00:30Z"},
	}
	out, cut := r.summarize(items, 10)
	if cut {
		t.Error("没超过 limit 不该标截断")
	}
	var ids []string
	for _, a := range out {
		ids = append(ids, a.AgentID)
	}
	// 同时间保持桥给的顺序（a3 在 a5 前）；认不出时间的排最后、彼此保持原顺序（a2 在 a4 前）
	if want := []string{"a3", "a5", "a1", "a2", "a4"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("顺序 = %v，想要 %v", ids, want)
	}
	byID := map[string]AgentSummary{}
	for _, a := range out {
		byID[a.AgentID] = a
	}
	if got, want := byID["a1"].Name, "含 换行 和 控制符 ***"; got != want {
		t.Errorf("名字 = %q，想要 %q（机密抹掉、控制字符与换行变空格、压成一行）", got, want)
	}
	if byID["a1"].CreatedAt != "2026-12-01T00:00:01Z" || byID["a1"].LastModified != "2026-12-01T00:00:10Z" {
		t.Errorf("时间应去掉首尾空白：%+v", byID["a1"])
	}
	if !byID["a3"].Archived {
		t.Error("a3 应标已归档")
	}
	n := []rune(byID["a2"].Name)
	if len(n) != maxListedNameRunes || n[len(n)-1] != '…' {
		t.Errorf("超长的名字应截到 %d 个字符并以省略号结尾：%d %q", maxListedNameRunes, len(n), byID["a2"].Name)
	}
	for _, a := range out {
		if strings.Contains(a.Name, secret) {
			t.Errorf("名字里漏了机密：%q", a.Name)
		}
	}

	// limit：截断发生在「已经装满、后面还有合格的」时；后面只剩不合格的 / 重复的不算截断
	if out, cut := r.summarize(items, 3); len(out) != 3 || !cut {
		t.Errorf("limit 3：%d 个、cut=%v", len(out), cut)
	}
	if out, cut := r.summarize(items, 5); len(out) != 5 || cut {
		t.Errorf("limit 5 正好装下：%d 个、cut=%v", len(out), cut)
	}
	if out, cut := r.summarize([]agentInfo{{AgentID: "z1"}, {AgentID: "z1"}, {AgentID: "bad id"}}, 1); len(out) != 1 || cut {
		t.Errorf("后面只剩重复与不合格的不算截断：%d 个、cut=%v", len(out), cut)
	}
	// 不改调用方给的切片（排序在副本上做）
	if items[0].AgentID != "a1" || items[1].LastModified != "2026-12-01T00:00:99Z" {
		t.Error("summarize 不该改动传入的切片")
	}
}

// 输出体积有硬上限：Exec 读输出只留 64 KB，done 行被截断 Hub 就读不懂；所以不管名字与编号多长、里面有多少要转义的字符，
// 所有会话项序列化后加起来不超过 maxAgentsPayload，超出的少列并标 truncated。
func TestSummarizeAgentsKeepsTheOutputUnderThePayloadBudget(t *testing.T) {
	r := &runner{redact: NewRedactor()}
	var items []agentInfo
	for i := 0; i < 300; i++ {
		// < 与 > 在 JSON 里会被转义成 \u003c（6 倍），是体积最坏的情形；编号取上限长度
		id := fmt.Sprintf("%04d", i) + strings.Repeat("<", maxListedIDBytes-4)
		items = append(items, agentInfo{
			AgentID: id, Name: strings.Repeat("<", maxListedNameRunes),
			LastModified: "2026-12-01T00:00:00.123456789+08:00", CreatedAt: "2026-12-01T00:00:00.123456789+08:00",
		})
	}
	out, cut := r.summarize(items, MaxAgentsLimit)
	if !cut {
		t.Fatal("超出体积上限必须标 truncated")
	}
	if len(out) < 20 || len(out) >= MaxAgentsLimit {
		t.Fatalf("应当列出一部分、又不是全部：%d 项", len(out))
	}
	b, err := json.Marshal(AgentsResult{Workspace: "/work/app", Agents: out, Truncated: cut})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > maxAgentsPayload+1024 {
		t.Fatalf("序列化后 %d 字节，超出预算 %d 太多", len(b), maxAgentsPayload)
	}

	// 正常大小的列表不受影响：满额 100 个、名字长度寻常，整个 result 远小于预算
	items = items[:0]
	for i := 0; i < 100; i++ {
		items = append(items, agentInfo{AgentID: fmt.Sprintf("agent-%036d", i), Name: "一个普通的会话名字", LastModified: "2026-12-01T00:00:00Z"})
	}
	if out, cut := r.summarize(items, DefaultAgentsLimit); len(out) != 100 || cut {
		t.Fatalf("寻常大小的 100 个应全部列出：%d 个、cut=%v", len(out), cut)
	}
}

func TestSummarizeAgentsDropsTimeStringsThatAreTooLong(t *testing.T) {
	r := &runner{redact: NewRedactor()}
	out, _ := r.summarize([]agentInfo{
		{AgentID: "a1", LastModified: strings.Repeat("9", maxListedTimeBytes+1), CreatedAt: strings.Repeat("9", maxListedTimeBytes)},
	}, 10)
	if len(out) != 1 || out[0].LastModified != "" || out[0].CreatedAt != strings.Repeat("9", maxListedTimeBytes) {
		t.Fatalf("超过 %d 字节的时间丢掉、恰好的保留：%+v", maxListedTimeBytes, out)
	}
}
