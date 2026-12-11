package terminal

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agentstate"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// Hub 保管的 Key 在预设运行里的送达（#384 二期 3c-2）：预设的「Key 来源」、命令里的一次性票据、
// 运行前的前置检查（有没有 Key、有没有 https 的对外地址、垫片支不支持）、票据只在提交时签发、命令存档里票据被抹掉。

const keyRunHub = "https://hub.example.com"

// keyRunFixture 配好一条 Key 来源是 Hub 的 SDK 预设 p1（对话编号写死 chat-9）：Hub 里有 Key、有 https 的对外地址。
// withKey 为假时不保存 Key。opts 排在默认之后，所以能覆盖保险库与对外地址。
func keyRunFixture(t *testing.T, withKey bool, opts ...envOption) (*execFixture, string) {
	t.Helper()
	f := newExecFixture(t, append([]envOption{withKeyVault(t.TempDir()), withPublicBase(keyRunHub, "env")}, opts...)...)
	f.saveLauncher(t, "p1", "续聊", map[string]any{
		"workflow_id": launcherWF, "engine": "sdk", "posture": "force", "conversation_id": "chat-9",
		"sdk": map[string]any{"key_source": "hub"},
	})
	f.seedLauncherWorkflow()
	if withKey {
		if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
			t.Fatalf("保存 Key：%d %s", r.Status, r.Raw)
		}
	}
	return f, "p1"
}

// seedLauncherWorkflow 让工作流 launcherWF 有 hook 汇报过的对话 chat-9（与 launcherFixture 一样）。
func (f *execFixture) seedLauncherWorkflow() {
	now := time.Now()
	f.env.store.RecordHookSeen(launcherWF, now)
	f.env.store.RecordAgentEvent(context.Background(), launcherWF, store.AgentEvent{Kind: store.AgentEventTool, ConversationID: "chat-9"}, now)
}

// seedShimStatus 把这台主机最近一次核对的结果写成：垫片声明了 caps，核对时间是 at。
func (f *execFixture) seedShimStatus(caps []string, at time.Time) {
	m := f.env.hub.sdk
	m.mu.Lock()
	defer m.mu.Unlock()
	hs := m.hostLocked(f.a.code)
	hs.status = &SDKStatusView{Shim: &SDKShimView{Capabilities: caps}}
	hs.statusAt = at
}

// keyArgsRe 匹配命令里票据与地址那一段：它们紧挨着提示词，排在 SDK 其余开关之后。
var keyArgsRe = regexp.MustCompile(` --name '[^']*' --key-ticket '([A-Za-z0-9_-]{16,256})' --key-url '([^']+)' '`)

// 取假主机收到的最后一条运行命令里的票据与 Hub 地址。
func (f *execFixture) ticketOfLastRun(t *testing.T) (ticket, hubURL, cmd string) {
	t.Helper()
	cmd = f.sim.lastRun().Cmd
	m := keyArgsRe.FindStringSubmatch(cmd)
	if m == nil {
		t.Fatalf("命令里没有票据与地址：%s", cmd)
	}
	return m[1], m[2], cmd
}

// ---------- 命令 ----------

func TestHeadlessCmdSDKKeyTicketGolden(t *testing.T) {
	sdk := store.HeadlessRun{Engine: "sdk", WorkflowID: "wf-1"}.EffectiveSDK()
	base := headlessCmd{Bin: "~/.local/bin/relaymesh-sdk-agent", ChatID: "chat-1", Dir: "/work/app", Prompt: "hello", SDK: &sdk}
	plain, err := base.build()
	if err != nil {
		t.Fatal(err)
	}
	const (
		ticket = "abcdefghijklmnop_-ABC123"
		url    = "https://hub.example.com"
	)
	c := base
	c.KeyTicket, c.KeyURL = ticket, url
	got, err := c.build()
	if err != nil {
		t.Fatal(err)
	}
	const want = "~/.local/bin/relaymesh-sdk-agent -p --resume chat-1 --approve-mcps --trust --workspace '/work/app' --output-format stream-json " +
		"--mode agent --mcp all --settings on --sub-agents off --rss-limit-mb 4096 --name 'RelayMesh wf-1' " +
		"--key-ticket 'abcdefghijklmnop_-ABC123' --key-url 'https://hub.example.com' 'hello'"
	if got != want {
		t.Fatalf("带票据的命令不对：\n got %s\nwant %s", got, want)
	}
	// 去掉票据与地址，剩下的与不带票据的命令一字不差（没有票据时命令与以前完全一样）。
	if stripped := strings.Replace(got, " --key-ticket '"+ticket+"' --key-url '"+url+"'", "", 1); stripped != plain {
		t.Fatalf("去掉票据后应与不带票据的命令相同：\n got %s\nwant %s", stripped, plain)
	}
	// 与别的开关并存：票据与地址始终排在最后（提示词之前）。
	all := store.HeadlessSDK{Mode: "plan", MCP: "workflow", Settings: sdkBool(false), SubAgents: true, Max: true, ModelParams: []string{"a=1"}, Name: "n", RSSLimitMB: intp(1024), KeySource: "hub"}
	c.SDK = &all
	got, err = c.build()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, " --max on --model-param 'a=1' --name 'n' --key-ticket '"+ticket+"' --key-url '"+url+"' 'hello'") {
		t.Fatalf("票据应排在全部开关之后：%s", got)
	}
	// Key 来源本身不写进命令（命令里只有票据与地址）。
	if strings.Contains(got, "key_source") || strings.Contains(got, "--key-source") {
		t.Fatalf("命令里不该有 Key 来源：%s", got)
	}
}

func TestHeadlessCmdSDKKeyTicketRejectsBadValues(t *testing.T) {
	sdk := store.HeadlessRun{Engine: "sdk", WorkflowID: "wf"}.EffectiveSDK()
	base := headlessCmd{Bin: "x", ChatID: "c", Dir: "/w", Prompt: "p", SDK: &sdk, KeyTicket: "abcdefghijklmnop", KeyURL: "https://hub.example.com"}
	if _, err := base.build(); err != nil {
		t.Fatalf("合格的票据与地址应当通过：%v", err)
	}
	for _, tc := range []struct {
		name, ticket, url string
	}{
		{"票据为空", "", "https://hub.example.com"},
		{"地址为空", "abcdefghijklmnop", ""},
		{"票据太短（15 个字符）", strings.Repeat("a", 15), "https://hub.example.com"},
		{"票据太长（257 个字符）", strings.Repeat("a", 257), "https://hub.example.com"},
		{"票据里有单引号", "abcdefghijkl'; id; '", "https://hub.example.com"},
		{"票据里有空格", "abcdefgh ijklmnop", "https://hub.example.com"},
		{"票据里有换行", "abcdefghijklmnop\nx", "https://hub.example.com"},
		{"票据里有美元符", "abcdefghijklmn$(id)", "https://hub.example.com"},
		{"地址没规整（末尾斜杠）", "abcdefghijklmnop", "https://hub.example.com/"},
		{"地址带空白", "abcdefghijklmnop", " https://hub.example.com"},
		{"地址是 http 且不是环回", "abcdefghijklmnop", "http://hub.example.com"},
		{"地址带账号", "abcdefghijklmnop", "https://u:p@hub.example.com"},
		{"地址带查询串", "abcdefghijklmnop", "https://hub.example.com/?a=1"},
		{"地址里有单引号", "abcdefghijklmnop", "https://hub.example.com/a'b"},
		{"地址太长（超过 512）", "abcdefghijklmnop", "https://hub.example.com/" + strings.Repeat("a", 600)},
		{"地址不是网址", "abcdefghijklmnop", "ftp://hub.example.com"},
	} {
		c := base
		c.KeyTicket, c.KeyURL = tc.ticket, tc.url
		got, err := c.build()
		if err == nil || got != "" {
			t.Errorf("%s：应当拒绝，得到 %q (%v)", tc.name, got, err)
			continue
		}
		if tc.ticket != "" && strings.Contains(err.Error(), tc.ticket) {
			t.Errorf("%s：错误里不该带出票据：%v", tc.name, err)
		}
	}
	// 「没给地址」与「地址写错了」是两种说法：前者要明说为空（后面的规整检查对空串也会拒绝，但那句话说的是写法不对）。
	{
		c := base
		c.KeyURL = ""
		if _, err := c.build(); err == nil || !strings.Contains(err.Error(), "为空") {
			t.Errorf("地址为空应当明说为空：%v", err)
		}
	}
	// 环回地址可以用 http（本机试验用）；其余写法照旧通过。
	for _, u := range []string{"http://127.0.0.1:18775", "http://localhost:18775/hub", "http://[::1]:18775", "https://hub.example.com:8443/sub/dir"} {
		c := base
		c.KeyURL = u
		if _, err := c.build(); err != nil {
			t.Errorf("%s 应当通过：%v", u, err)
		}
	}
	// 只有 SDK 引擎才取 Key：CLI 命令带票据是代码错误，要拒绝而不是悄悄丢掉。
	// 只给票据、只给地址、两样都给，都一样：哪一样出现在 CLI 命令上都说明调用方搞错了引擎。
	for _, tc := range []struct{ name, ticket, url string }{
		{"票据与地址", "abcdefghijklmnop", "https://hub.example.com"},
		{"只有票据", "abcdefghijklmnop", ""},
		{"只有地址", "", "https://hub.example.com"},
	} {
		cli := headlessCmd{Bin: "agent", ChatID: "c", Dir: "/w", Prompt: "p", KeyTicket: tc.ticket, KeyURL: tc.url}
		if got, err := cli.build(); err == nil || got != "" || !strings.Contains(err.Error(), "SDK") {
			t.Fatalf("CLI 命令带%s应被拒绝并说明原因：%q %v", tc.name, got, err)
		}
	}
	// Windows 主机照旧拒绝 SDK 引擎（带不带票据都一样）。
	win := base
	win.Windows = true
	if _, err := win.build(); err == nil || !strings.Contains(err.Error(), "Windows") {
		t.Fatalf("Windows 主机上带票据的 SDK 命令也应拒绝：%v", err)
	}
}

// 抹掉命令里的机密：票据的值不进存档，地址（不是机密）留着。
func TestRedactSecretsHidesTheKeyTicketOnly(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"单引号", "x --key-ticket 'abcdefghijklmnop' --key-url 'https://hub.example.com' 'hi'", "x --key-ticket [REDACTED] --key-url 'https://hub.example.com' 'hi'"},
		{"等号", "x --key-ticket=abcdefghijklmnop --key-url=https://hub.example.com", "x --key-ticket=[REDACTED] --key-url=https://hub.example.com"},
		{"大小写", "x --KEY-TICKET 'abcdefghijklmnop'", "x --KEY-TICKET [REDACTED]"},
	} {
		if got := redactSecrets(tc.in); got != tc.want {
			t.Errorf("%s：\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

// ---------- 预设的存取 ----------

func TestSDKPresetKeySourceIsSavedNormalizedAndValidated(t *testing.T) {
	f := newExecFixture(t)
	f.saveLauncher(t, "p1", "Hub Key", map[string]any{"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"key_source": " HUB "}})
	if run := f.presetRun(t, "p1"); run.SDK == nil || run.SDK.KeySource != "hub" || run.EffectiveSDK().EffectiveKeySource() != "hub" {
		t.Fatalf("hub 应规整后存下：%+v", run.SDK)
	}
	f.saveLauncher(t, "p2", "明写 host", map[string]any{"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"key_source": "host"}})
	if run := f.presetRun(t, "p2"); run.SDK != nil {
		t.Fatalf("明写 host 与默认相同，不该留在存档里：%+v", run.SDK)
	}
	f.saveLauncher(t, "p3", "CLI", map[string]any{"workflow_id": "w", "engine": "cli", "sdk": map[string]any{"key_source": "hub"}})
	if run := f.presetRun(t, "p3"); run.SDK != nil || run.Engine != "" {
		t.Fatalf("CLI 预设不该留下 Key 来源：%+v", run)
	}
	res := f.env.putLauncher("/api/v1/terminal/launchers/bad", map[string]any{
		"name": "x", "host": f.a.code, "dir": "/work/app", "kind": "headless",
		"run": map[string]any{"workflow_id": "w", "engine": "sdk", "sdk": map[string]any{"key_source": "vault"}},
	}, f.adm...)
	if res.Status != 400 || !strings.Contains(res.Raw, "Key 来源") {
		t.Fatalf("写错的 Key 来源应 400 并说明：%d %s", res.Status, res.Raw)
	}
}

// ---------- 运行 ----------

func TestHubKeyRunCarriesAOneShotTicket(t *testing.T) {
	f, id := keyRunFixture(t, true)
	f.completeWith(launcherResultOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.KeyHub || plan.Engine != "sdk" {
		t.Fatalf("运行计划应标明 Key 由 Hub 保管：%+v", plan)
	}
	ticket, hubURL, cmd := f.ticketOfLastRun(t)
	if hubURL != keyRunHub || !isSDKCommand(cmd) {
		t.Fatalf("命令里的地址 = %q，命令 = %s", hubURL, cmd)
	}
	if ticket == sdkKeyPreviewTicket || strings.Contains(cmd, keyCanary) {
		t.Fatalf("提交给主机的应是真票据，命令里不能有 Key：%s", cmd)
	}

	// 存档的命令里票据被抹掉（地址留着）；计划的 JSON 里没有票据。
	rec := f.dbRun(t, plan.RunID)
	if strings.Contains(rec.Command, ticket) || !strings.Contains(rec.Command, "--key-ticket [REDACTED] --key-url 'https://hub.example.com'") {
		t.Fatalf("存档的命令里票据应被抹掉：%s", rec.Command)
	}
	if b, _ := json.Marshal(plan); strings.Contains(string(b), ticket) || !strings.Contains(string(b), `"key_hub":true`) {
		t.Fatalf("计划的 JSON 不对：%s", b)
	}
	f.waitRunFinal(t, plan.RunID)

	// 票据兑换一次得到 Key；审计记下主机与预设，不含 Key；第二次兑换被拒绝。
	if st, _, raw := f.redeem(t, bearer(ticket)...); st != 200 || raw != `{"key":"`+keyCanary+`"}` {
		t.Fatalf("兑换 = %d %s", st, raw)
	}
	if st, _, raw := f.redeem(t, bearer(ticket)...); st != 401 || raw != unauthorizedBody {
		t.Fatalf("同一张票据第二次兑换应 401：%d %s", st, raw)
	}
	rows := f.auditsOf(t, EvSDKKeyRedeem)
	if len(rows) != 2 || rows[1].Result != ResultOK || rows[1].MachineCode != f.a.code || rows[1].Detail != "redeemed preset=p1" {
		t.Fatalf("兑换审计 = %+v", rows)
	}
	f.noKeyAnywhere(t)
	for _, a := range f.audits(t) {
		if strings.Contains(a.Detail, ticket) {
			t.Fatalf("审计里不该有票据：%+v", a)
		}
	}
}

// 每次运行各签一张票据：两次运行的票据不同，且互不影响（第二张没兑换时第一张兑换过也不受牵连）。
func TestHubKeyRunMintsAFreshTicketPerRun(t *testing.T) {
	f, id := keyRunFixture(t, true)
	f.completeWith(launcherResultOut)
	first, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	t1, _, _ := f.ticketOfLastRun(t)
	f.waitRunFinal(t, first.RunID)
	second, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "假主机收到第二次运行", func() bool { return f.sim.runCount() == 2 })
	t2, _, _ := f.ticketOfLastRun(t)
	f.waitRunFinal(t, second.RunID)
	if t1 == t2 {
		t.Fatal("两次运行不该用同一张票据")
	}
	if st, _, _ := f.redeem(t, bearer(t2)...); st != 200 {
		t.Fatalf("第二张兑换 = %d", st)
	}
	if st, _, _ := f.redeem(t, bearer(t1)...); st != 200 {
		t.Fatalf("第一张没兑换过，应还能兑换：%d", st)
	}
}

// 来源是主机上的 Key（默认）：命令与以前一字不差，Hub 里有没有 Key 都与它无关，也不签发任何票据。
func TestHostKeyRunCarriesNoTicket(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()), withPublicBase(keyRunHub, "env"))
	f.seedLauncherWorkflow()
	f.saveLauncher(t, "p1", "续聊", map[string]any{"workflow_id": launcherWF, "engine": "sdk", "posture": "force", "conversation_id": "chat-9"})
	f.saveLauncher(t, "p2", "明写主机", map[string]any{"workflow_id": launcherWF, "engine": "sdk", "posture": "force", "conversation_id": "chat-9", "sdk": map[string]any{"key_source": "host", "mode": "plan"}})
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	f.completeWith(launcherResultOut)
	for i, id := range []string{"p1", "p2"} {
		plan, err := f.runLauncher(id)
		if err != nil {
			t.Fatal(err)
		}
		if plan.KeyHub {
			t.Fatalf("%s：Key 在主机上，计划里不该标 key_hub：%+v", id, plan)
		}
		eventually(t, 2*time.Second, "假主机收到运行", func() bool { return f.sim.runCount() == i+1 })
		if cmd := f.sim.lastRun().Cmd; strings.Contains(cmd, "--key-ticket") || strings.Contains(cmd, "--key-url") {
			t.Fatalf("%s：命令里不该有票据与地址：%s", id, cmd)
		}
		f.waitRunFinal(t, plan.RunID)
	}
	if n := len(f.auditsOf(t, EvSDKKeyRedeem)); n != 0 {
		t.Fatalf("不该有兑换：%d", n)
	}
	// 没有任何票据被签发：票据的容量一张都没被占用（签满上限张都成功）。
	for i := 0; i < sdkKeyTicketMax; i++ {
		if _, err := f.env.hub.issueSDKKeyTicket(context.Background(), f.a.code, "x"); err != nil {
			t.Fatalf("第 %d 张就签发失败，说明运行占用了票据容量：%v", i+1, err)
		}
	}
}

// 预览（预设清单、运行前检查）反复被调用，从不签发票据：命令里是占位票据，兑换它只会得到统一的 401。
func TestHubKeyPreviewNeverMintsATicket(t *testing.T) {
	f, id := keyRunFixture(t, true)
	g := f.env.hub.guardian
	ctx := context.Background()
	p := mustPreset(t, f, id)
	for i := 0; i < sdkKeyTicketMax+44; i++ {
		in := g.inspectLauncher(ctx, p, time.Now())
		if len(in.errs) != 0 {
			t.Fatalf("预览不该有错误：%v", in.errs[0])
		}
		if !strings.Contains(in.command, " --key-ticket '"+sdkKeyPreviewTicket+"' --key-url '"+keyRunHub+"' '") {
			t.Fatalf("预览里应是占位票据与 Hub 地址：%s", in.command)
		}
	}
	if st, _, raw := f.redeem(t, bearer(sdkKeyPreviewTicket)...); st != 401 || raw != unauthorizedBody {
		t.Fatalf("占位票据不该能兑换：%d %s", st, raw)
	}
	// 反复预览之后，真正签发的容量一张都没少。
	for i := 0; i < sdkKeyTicketMax; i++ {
		if _, err := f.env.hub.issueSDKKeyTicket(ctx, f.a.code, "x"); err != nil {
			t.Fatalf("预览占用了票据容量（第 %d 张）：%v", i+1, err)
		}
	}
}

// 提交前的前置检查：每一种「现在不能带上 Key」都在运行前明说原因与下一步，不到达主机，也不留下运行记录或票据。
func TestHubKeyRunIsRefusedBeforeSubmittingWhenTheKeyCannotBeDelivered(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name     string
		withKey  bool
		opts     func(t *testing.T) []envOption
		seed     func(f *execFixture)
		wantCode string
		wantText string
	}{
		{"Hub 里没有保存 Key", false, nil, nil, "sdk_key_not_set", "SDK 页"},
		// 「没有地址」与「地址是 http」是两种情况、两句话：没配地址时不能说成「对外地址是 http（空）」。
		{"Hub 没有对外地址", true, func(*testing.T) []envOption { return []envOption{withPublicBase("", "")} }, nil, "sdk_key_hub_url", "还没有对外地址"},
		{"对外地址是 http", true, func(*testing.T) []envOption { return []envOption{withPublicBase("http://hub.example.com", "env")} }, nil, "sdk_key_hub_url", "https"},
		{"垫片明确缺少票据能力", true, nil, func(f *execFixture) {
			f.seedShimStatus([]string{"bridge-install-v1"}, f.env.hub.now().Add(-5*time.Minute))
		}, "sdk_key_shim_old", "更新垫片"},
		{"垫片的能力列表是空的（核对过）", true, nil, func(f *execFixture) {
			f.seedShimStatus(nil, f.env.hub.now().Add(-time.Minute))
		}, "sdk_key_shim_old", "更新垫片"},
		// 30 分钟的时效要两头都钉：29 分钟前的核对仍作数（这里），31 分钟前的不作数（下面「不拦」那张表）。
		{"29 分钟前的核对仍作数（缺少票据能力）", true, nil, func(f *execFixture) {
			f.seedShimStatus([]string{"bridge-install-v1"}, f.env.hub.now().Add(-29*time.Minute))
		}, "sdk_key_shim_old", "更新垫片"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opts []envOption
			if tc.opts != nil {
				opts = tc.opts(t)
			}
			f, id := keyRunFixture(t, tc.withKey, opts...)
			if tc.seed != nil {
				tc.seed(f)
			}
			f.completeWith(launcherResultOut)

			// 预览：能力检查与 Key 检查一样，原因列在 Issues 里，CanRun 为假，命令里没有票据。
			in := f.env.hub.guardian.inspectLauncher(context.Background(), mustPreset(t, f, id), now)
			if len(in.errs) != 1 || in.errs[0].Code != tc.wantCode || !strings.Contains(in.errs[0].Message, tc.wantText) {
				t.Fatalf("预览的原因不对：%v", in.errs)
			}
			if strings.Contains(in.command, "--key-ticket") {
				t.Fatalf("不能带票据时命令预览里不该有票据：%s", in.command)
			}

			// 提交（REST）：409 + 原因；没有运行、没有审计、没有票据被签发。
			res := f.env.call("POST", "/api/v1/terminal/launchers/"+id+"/run", nil, f.adm...)
			if res.Status != 409 || res.str("code") != tc.wantCode || !strings.Contains(res.str("error"), tc.wantText) {
				t.Fatalf("提交应 409 %s：%d %s", tc.wantCode, res.Status, res.Raw)
			}
			if views, _ := f.env.hub.guardian.launcherRunViews(context.Background(), now); len(views) != 0 {
				t.Fatalf("被拒绝的运行不该留下记录：%+v", views)
			}
			if n := len(f.env.auditEvents(EvLauncherRun)); n != 0 {
				t.Fatalf("被拒绝的运行不该写 launcher_run 审计：%d", n)
			}
			if strings.Contains(res.Raw, keyCanary) {
				t.Fatalf("错误里不该有 Key：%s", res.Raw)
			}
			if f.sim.runCount() != 0 {
				t.Fatalf("不该有运行到达主机：%d", f.sim.runCount())
			}
			if tc.withKey { // 没有票据被签发：容量一张都没少
				for i := 0; i < sdkKeyTicketMax; i++ {
					if _, err := f.env.hub.issueSDKKeyTicket(context.Background(), f.a.code, "x"); err != nil {
						t.Fatalf("被拒绝的运行占用了票据容量（第 %d 张）：%v", i+1, err)
					}
				}
			}
		})
	}
}

// Key 解不开（主密钥文件被换了）：运行前说明，并指向「重新设置」。
func TestHubKeyRunIsRefusedWhenTheSavedKeyCannotBeOpened(t *testing.T) {
	dir := t.TempDir()
	f, id := keyRunFixture(t, true, withKeyVault(dir))
	if err := os.WriteFile(filepath.Join(dir, "master.key"), []byte(strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := f.runLauncher(id)
	we := wantWake(t, err, "sdk_key_unreadable")
	if !strings.Contains(we.Message, "重新设置") || we.Status != 409 {
		t.Fatalf("应指向重新设置：%+v", we)
	}
	if f.sim.runCount() != 0 {
		t.Fatalf("不该有运行到达主机：%d", f.sim.runCount())
	}
}

// 等着兑换的票据到了上限（256 张）：运行在提交前被挡下并说明稍后再试（429），不留运行记录；兑换掉一张就又能运行。
func TestHubKeyRunIsRefusedWhileTooManyTicketsAreOutstanding(t *testing.T) {
	f, id := keyRunFixture(t, true)
	f.completeWith(launcherResultOut)
	ctx := context.Background()
	var first string
	for i := 0; i < 256; i++ {
		tk, err := f.env.hub.issueSDKKeyTicket(ctx, f.a.code, "x")
		if err != nil {
			t.Fatalf("第 %d 张：%v", i+1, err)
		}
		if i == 0 {
			first = tk
		}
	}
	res := f.env.call("POST", "/api/v1/terminal/launchers/"+id+"/run", nil, f.adm...)
	if res.Status != 429 || res.str("code") != "sdk_key_busy" || !strings.Contains(res.str("error"), "稍后再试") {
		t.Fatalf("票据满了应 429 sdk_key_busy：%d %s", res.Status, res.Raw)
	}
	if views, _ := f.env.hub.guardian.launcherRunViews(ctx, time.Now()); len(views) != 0 || f.sim.runCount() != 0 {
		t.Fatalf("被拒绝的运行不该留下记录或到达主机：%+v runs=%d", views, f.sim.runCount())
	}
	if st, _, _ := f.redeem(t, bearer(first)...); st != 200 {
		t.Fatalf("兑换掉一张：%d", st)
	}
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatalf("腾出容量后应能运行：%v", err)
	}
	f.waitRunFinal(t, plan.RunID)
}

func wantWake(t *testing.T, err error, code string) *wakeError {
	t.Helper()
	we, ok := err.(*wakeError)
	if !ok || we.Code != code {
		t.Fatalf("期望运行错误码 %q，得到 %v", code, err)
	}
	return we
}

// 垫片的能力只在「最近核对过」时才作数：没核对过、或核对结果太旧（>30 分钟）都不挡运行，让垫片自己说；
// 核对过且声明了票据能力的当然放行；环回地址的 http 也放行（本机试验）。
func TestHubKeyRunIsNotBlockedWithoutFreshProofThatTheShimLacksTheCapability(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []envOption
		seed func(f *execFixture)
		hub  string
	}{
		{"没核对过", nil, nil, keyRunHub},
		{"核对结果太旧（31 分钟前）", nil, func(f *execFixture) {
			f.seedShimStatus([]string{"bridge-install-v1"}, f.env.hub.now().Add(-31*time.Minute))
		}, keyRunHub},
		{"核对过且有票据能力", nil, func(f *execFixture) {
			f.seedShimStatus([]string{"bridge-install-v1", "key-ticket-v1"}, f.env.hub.now().Add(-time.Minute))
		}, keyRunHub},
		{"核对结果在 29 分钟前且有票据能力", nil, func(f *execFixture) {
			f.seedShimStatus([]string{"key-ticket-v1"}, f.env.hub.now().Add(-29*time.Minute))
		}, keyRunHub},
		{"环回地址的 http", []envOption{withPublicBase("http://127.0.0.1:18775", "env")}, nil, "http://127.0.0.1:18775"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, id := keyRunFixture(t, true, tc.opts...)
			if tc.seed != nil {
				tc.seed(f)
			}
			f.completeWith(launcherResultOut)
			plan, err := f.runLauncher(id)
			if err != nil {
				t.Fatalf("应当放行：%v", err)
			}
			if _, hubURL, _ := f.ticketOfLastRun(t); hubURL != tc.hub {
				t.Fatalf("命令里的地址 = %q，想要 %q", hubURL, tc.hub)
			}
			f.waitRunFinal(t, plan.RunID)
		})
	}
}

// Hub 的地址：设置页的 hub_url 优先于环境变量 / 对外地址（与「桥管理」同一个口径），命令里带的是规整后的地址。
func TestHubKeyRunUsesTheConfiguredHubAddress(t *testing.T) {
	f, id := keyRunFixture(t, true)
	if p := f.sdkSettingsPut(map[string]any{"hub_url": "https://sdk.example.com/hub/"}); p.Status != 200 {
		t.Fatalf("保存设置：%d %s", p.Status, p.Raw)
	}
	f.completeWith(launcherResultOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, hubURL, _ := f.ticketOfLastRun(t); hubURL != "https://sdk.example.com/hub" {
		t.Fatalf("应用设置页里规整后的地址：%q", hubURL)
	}
	f.waitRunFinal(t, plan.RunID)
}

// 「需批准」的主机：命令要等人批准才下发，票据的有效期把等待算进去——批准晚了几分钟，Key 仍取得到。
func TestHubKeyTicketOutlivesTheApprovalWaitOnApproveHosts(t *testing.T) {
	f, id := keyRunFixture(t, true, withFakeClock())
	f.setModel(t, map[string]any{"allow_model": true, "exec_mode": "approve"})
	f.completeWith(launcherResultOut)
	plan, err := f.runLauncher(id)
	if err != nil {
		t.Fatal(err)
	}
	if plan.RunState != model.RunAwaitingApproval || f.sim.runCount() != 0 {
		t.Fatalf("应停在待批准：%+v runs=%d", plan, f.sim.runCount())
	}
	f.env.clock.Advance(5 * time.Minute) // 超过自动主机上票据的 3 分钟，但没超过批准的 10 分钟期限
	if r := f.env.call("POST", "/api/v1/terminal/exec/runs/"+plan.RunID+"/approve", nil, f.adm...); r.Status != 200 {
		t.Fatalf("批准：%d %s", r.Status, r.Raw)
	}
	ticket, _, _ := f.ticketOfLastRun(t)
	if st, _, raw := f.redeem(t, bearer(ticket)...); st != 200 || !strings.Contains(raw, keyCanary) {
		t.Fatalf("批准之后（等了 5 分钟）票据应还有效：%d %s", st, raw)
	}
	f.waitRunFinal(t, plan.RunID)
}

// 会话页的预设清单：标出 Key 由谁保管；命令预览里是占位票据；Key 不能送达时清单里直接写明原因（CanRun 为假），不等点了运行才发现。
func TestSessionLaunchersShowWhereTheKeyComesFrom(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()), withPublicBase(keyRunHub, "env"))
	now := time.Now()
	f.sessionEvent(t, sessWF, sessConv, "exec-host", "/work/app", "cli", agentstate.EvPrompt, now.Add(-2*time.Second))
	f.sessionEvent(t, sessWF, sessConv, "exec-host", "/work/app", "cli", agentstate.EvStop, now.Add(-time.Second))
	f.saveLauncherAt(t, "phub", "Hub Key", f.a.code, "/work/app", map[string]any{"workflow_id": sessWF, "engine": "sdk", "conversation_id": sessConv, "sdk": map[string]any{"key_source": "hub"}})
	f.saveLauncherAt(t, "phost", "主机 Key", f.a.code, "/work/app", map[string]any{"workflow_id": sessWF, "engine": "sdk", "conversation_id": sessConv})
	f.saveLauncherAt(t, "pcli", "CLI", f.a.code, "/work/app", map[string]any{"workflow_id": sessWF})
	byID := func() map[string]SessionLauncherView {
		out := map[string]SessionLauncherView{}
		for _, p := range f.sessionLaunchers(t, sessWF).Presets {
			out[p.ID] = p
		}
		return out
	}

	// Hub 里还没有 Key：Hub Key 预设不能运行，原因在清单里；别的预设不受影响。
	got := byID()
	hub, host, cli := got["phub"], got["phost"], got["pcli"]
	if hub.ID == "" || host.ID == "" || cli.ID == "" {
		t.Fatalf("三条预设都应出现：%+v", got)
	}
	if !hub.KeyHub || host.KeyHub || cli.KeyHub {
		t.Fatalf("只有 Hub Key 预设标 key_hub：%v %v %v", hub.KeyHub, host.KeyHub, cli.KeyHub)
	}
	if hub.CanRun || len(hub.Issues) != 1 || hub.Issues[0].Code != "sdk_key_not_set" || !host.CanRun || !cli.CanRun {
		t.Fatalf("Hub 里没有 Key 时：hub=%+v host.CanRun=%v cli.CanRun=%v", hub.Issues, host.CanRun, cli.CanRun)
	}
	if strings.Contains(hub.Command, "--key-ticket") || strings.Contains(host.Command, "--key-ticket") || strings.Contains(cli.Command, "--key-ticket") {
		t.Fatalf("没有票据可带时预览里不该有票据：\nhub=%s", hub.Command)
	}

	// 保存 Key 之后：Hub Key 预设能运行了，预览里是占位票据与 Hub 地址；别的预设的命令一字不变。
	hostBefore, cliBefore := host.Command, cli.Command
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	got = byID()
	hub = got["phub"]
	if !hub.CanRun || len(hub.Issues) != 0 || !strings.Contains(hub.Command, " --key-ticket '"+sdkKeyPreviewTicket+"' --key-url '"+keyRunHub+"' '") {
		t.Fatalf("有 Key 之后：%+v", hub)
	}
	if got["phost"].Command != hostBefore || got["pcli"].Command != cliBefore || strings.Contains(got["phost"].Command, "--key-") {
		t.Fatalf("别的预设的命令不该变：\nhost=%s\ncli=%s", got["phost"].Command, got["pcli"].Command)
	}
	if b, _ := json.Marshal(got["phost"]); strings.Contains(string(b), "key_hub") {
		t.Fatalf("主机 Key 预设的清单项里不该出现 key_hub：%s", b)
	}
	if b, _ := json.Marshal(got["phub"]); strings.Contains(string(b), "CANARY") {
		t.Fatalf("清单里不该有 Key：%s", b)
	}
}

// 票据有效期：自动执行的主机只给 3 分钟；「需批准」的主机再加上批准的最长等待（10 分钟）；没有主机信息按 3 分钟。
func TestSDKKeyTicketTTLForHostMode(t *testing.T) {
	for _, tc := range []struct {
		name string
		host *model.TerminalHost
		want time.Duration
	}{
		{"没有主机信息", nil, 3 * time.Minute},
		{"默认模式", &model.TerminalHost{}, 3 * time.Minute},
		{"自动", &model.TerminalHost{ExecMode: model.TerminalModeAuto}, 3 * time.Minute},
		{"只读", &model.TerminalHost{ExecMode: model.TerminalModeReadonly}, 3 * time.Minute},
		{"需批准", &model.TerminalHost{ExecMode: model.TerminalModeApprove}, 13 * time.Minute},
	} {
		if got := sdkKeyTicketTTLFor(tc.host); got != tc.want {
			t.Errorf("%s：有效期 = %v，想要 %v", tc.name, got, tc.want)
		}
	}
}

// 兑换之外，运行这一条链路也不泄露 Key：响应、计划、审计里都不出现 Key 的片段（CANARY）或票据；审计写明 key=hub。
func TestHubKeyRunNeverLeaksTheKeyIntoViewsOrAudit(t *testing.T) {
	f, id := keyRunFixture(t, true)
	f.completeWith(launcherResultOut)
	res := f.env.call("POST", "/api/v1/terminal/launchers/"+id+"/run", nil, f.adm...)
	if res.Status != 200 || strings.Contains(res.Raw, "CANARY") {
		t.Fatalf("运行响应：%d %s", res.Status, res.Raw)
	}
	run, _ := res.Body["run"].(map[string]any)
	if run["key_hub"] != true || run["engine"] != "sdk" {
		t.Fatalf("响应里应标明 Key 由 Hub 保管：%s", res.Raw)
	}
	rows := f.env.auditEvents(EvLauncherRun)
	if len(rows) != 1 || rows[0].Detail != "preset=p1 posture=force engine=sdk key=hub" {
		t.Fatalf("launcher_run 审计应写明 key=hub：%+v", rows)
	}
	ticket, _, _ := f.ticketOfLastRun(t)
	f.waitRunFinal(t, run["run_id"].(string))
	for _, a := range f.audits(t) {
		for _, s := range []string{a.Actor, a.IP, a.Detail, a.Event, a.MachineCode} {
			if strings.Contains(s, "CANARY") || strings.Contains(s, ticket) {
				t.Fatalf("审计里不该有 Key 或票据：%+v", a)
			}
		}
	}
}
