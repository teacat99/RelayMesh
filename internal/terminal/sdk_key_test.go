package terminal

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/secure"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// ---------- 测试辅助 ----------

// keyCanary 是测试里的假 Key：它的任何片段都不该出现在响应、审计、日志与库里的密文中。
const keyCanary = "sk-CANARY-0123456789abcdefXYZ"

const sdkKeyPath = "/api/v1/terminal/sdk/key"

// withKeyVault 给 Hub 装一个真的保险库：主密钥文件在 dir 里（空串 = 没有数据目录，保险库不可用）。
func withKeyVault(dir string) envOption {
	return func(o *Options, _ *testEnv) { o.KeyVault = NewSDKKeyVault(dir) }
}

func (f *execFixture) sdkKeyPut(key string) apiResult {
	return f.env.call("PUT", sdkKeyPath, map[string]any{"key": key}, f.adm...)
}

func (f *execFixture) sdkKeyDelete() apiResult {
	return f.env.call("DELETE", sdkKeyPath, nil, f.adm...)
}

// keyState 读设置页里「Hub 保管的 Key」那一块。
func keyState(t *testing.T, r apiResult) map[string]any {
	t.Helper()
	k, ok := r.Body["key"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有 key 状态：%s", r.Raw)
	}
	return k
}

// redeem 模拟垫片：POST 兑换入口，票据放在 Authorization: Bearer 头里（headers 以「名, 值」成对给出）。
func (f *execFixture) redeem(t *testing.T, headers ...string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest("POST", f.env.srv.URL+SDKKeyRoute, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(raw)
}

func bearer(ticket string) []string { return []string{"Authorization", "Bearer " + ticket} }

func (f *execFixture) issueKeyTicket(t *testing.T, bind string) string {
	t.Helper()
	tk, err := f.env.hub.issueSDKKeyTicket(context.Background(), f.a.code, bind)
	if err != nil {
		t.Fatalf("签发票据：%v", err)
	}
	return tk
}

// noKeyAnywhere 断言：所有审计行里都没有 Key 的任何片段。
func (f *execFixture) noKeyAnywhere(t *testing.T) {
	t.Helper()
	for _, a := range f.audits(t) {
		for _, s := range []string{a.Actor, a.IP, a.Detail, a.Event, a.MachineCode} {
			if strings.Contains(s, "CANARY") || strings.Contains(s, keyCanary) {
				t.Fatalf("审计里不该有 Key 的片段：%+v", a)
			}
		}
	}
}

const unauthorizedBody = `{"error":"unauthorized"}`

// ---------- 保存与状态 ----------

func TestSDKKeyIsStoredSealedAndNeverShown(t *testing.T) {
	dir := t.TempDir()
	f := newExecFixture(t, withKeyVault(dir))

	// 还没保存：状态说清楚「没有」，并告诉界面这个 Hub 能保管 Key。
	r := f.sdkSettingsGet()
	k := keyState(t, r)
	if r.Status != 200 || k["set"] != false || k["vault_ok"] != true || k["readable"] != false || k["saved_at"] != nil {
		t.Fatalf("没保存时的状态 = %s", r.Raw)
	}

	// 保存：两端的空白不算；响应只有状态。
	r = f.sdkKeyPut("  " + keyCanary + "\n")
	if r.Status != 200 {
		t.Fatalf("保存应 200：%d %s", r.Status, r.Raw)
	}
	k = keyState(t, r)
	if k["set"] != true || k["readable"] != true || k["vault_ok"] != true || k["saved_at"] == nil {
		t.Fatalf("保存后的状态 = %s", r.Raw)
	}
	if strings.Contains(r.Raw, "CANARY") {
		t.Fatalf("响应里不该有 Key：%s", r.Raw)
	}
	if r.Body["settings"] == nil || r.Body["hub"] == nil || r.Body["limits"] == nil {
		t.Fatalf("保存后返回的应是完整的设置页内容：%s", r.Raw)
	}

	// 库里是密文：不含明文，用保险库能解回去（去了空白的那一份）。
	blob, at, ok, err := f.env.store.GetTerminalSDKKeyBlob(context.Background())
	if err != nil || !ok || at.IsZero() {
		t.Fatalf("库里应有密文：%v %v %v", ok, at, err)
	}
	if strings.Contains(blob, "CANARY") || strings.Contains(blob, keyCanary) || blob == keyCanary {
		t.Fatalf("库里不该是明文：%s", blob)
	}
	if got, err := NewSDKKeyVault(dir).Open(blob); err != nil || got != keyCanary {
		t.Fatalf("保险库应能解开：%q %v", got, err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "master.key")); err != nil || len(strings.TrimSpace(string(raw))) != 64 {
		t.Fatalf("主密钥文件应在数据目录里：%v", err)
	}

	// 之后每次读设置页都只有状态。
	r = f.sdkSettingsGet()
	if k := keyState(t, r); k["set"] != true || k["readable"] != true || strings.Contains(r.Raw, "CANARY") {
		t.Fatalf("读设置页 = %s", r.Raw)
	}

	// 审计：谁在什么时候保存了；不含 Key 的任何部分。
	rows := f.auditsOf(t, EvSDKKeySet)
	if len(rows) != 1 || rows[0].Result != ResultOK || rows[0].Actor != testUser || rows[0].ActorKind != ActorHuman || rows[0].Detail != "saved" {
		t.Fatalf("审计 = %+v", rows)
	}
	f.noKeyAnywhere(t)

	// 清除：状态回到没有，库里的密文没了；重复清除也成功。
	r = f.sdkKeyDelete()
	if r.Status != 200 || keyState(t, r)["set"] != false {
		t.Fatalf("清除 = %d %s", r.Status, r.Raw)
	}
	if _, _, ok, _ := f.env.store.GetTerminalSDKKeyBlob(context.Background()); ok {
		t.Fatal("清除后库里不该还有密文")
	}
	if r = f.sdkKeyDelete(); r.Status != 200 {
		t.Fatalf("没保存过也该清除成功：%d %s", r.Status, r.Raw)
	}
	rows = f.auditsOf(t, EvSDKKeyDelete)
	if len(rows) != 2 || rows[0].Result != ResultOK || rows[0].Actor != testUser || rows[0].ActorKind != ActorHuman || rows[0].Detail != "deleted" {
		t.Fatalf("清除的审计 = %+v", rows)
	}
	f.noKeyAnywhere(t)
}

func TestSDKKeyPutValidatesAndNeedsAVault(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()))
	for name, key := range map[string]string{
		"空":            "",
		"只有空白":         "  \n\t ",
		"中间有空格":        "SECRET-with space",
		"中间有换行":        "SECRET\nsecond-line",
		"带控制字符":        "SECRET\x00nul",
		"太长":           strings.Repeat("k", 4097),
		"带 KEY= 前缀和空格": "KEY=SECRET with space",
	} {
		r := f.sdkKeyPut(key)
		if r.Status != 400 || r.str("code") != "bad_request" || r.str("error") == "" {
			t.Errorf("%s：应 400：%d %s", name, r.Status, r.Raw)
		}
		if strings.Contains(r.Raw, "SECRET") {
			t.Errorf("%s：错误里不该带出 Key 的内容：%s", name, r.Raw)
		}
	}
	// 请求体不是 JSON / 没有 key 字段 / 类型不对。
	for name, body := range map[string]string{"不是 JSON": "{not json", "没有字段": `{}`, "类型不对": `{"key": 5}`} {
		st, raw := f.rawBody(t, "PUT", sdkKeyPath, body, f.adm...)
		if st != 400 || !strings.Contains(raw, "bad_request") {
			t.Errorf("%s：%d %s", name, st, raw)
		}
	}
	if _, _, ok, _ := f.env.store.GetTerminalSDKKeyBlob(context.Background()); ok {
		t.Fatal("被拒绝的请求不该存下任何东西")
	}
	if n := len(f.auditsOf(t, EvSDKKeySet)); n != 0 {
		t.Fatalf("被拒绝的请求不该写成功审计：%d 条", n)
	}
	// 恰好 4096 字节可以。
	if r := f.sdkKeyPut(strings.Repeat("k", 4096)); r.Status != 200 {
		t.Fatalf("4096 字节应可保存：%d %s", r.Status, r.Raw)
	}

	// 没有保险库（没配置，或没有持久的数据目录）：保存被拒绝，并说清楚；状态里 vault_ok 为 false。
	for name, opt := range map[string]envOption{"没配置": func(*Options, *testEnv) {}, "没有数据目录": withKeyVault("")} {
		g := newExecFixture(t, opt)
		r := g.sdkKeyPut(keyCanary)
		if r.Status != 409 || r.str("code") != "vault_unavailable" || r.str("error") == "" {
			t.Errorf("%s：应 409 vault_unavailable：%d %s", name, r.Status, r.Raw)
		}
		if _, _, ok, _ := g.env.store.GetTerminalSDKKeyBlob(context.Background()); ok {
			t.Errorf("%s：不该存下任何东西", name)
		}
		if k := keyState(t, g.sdkSettingsGet()); k["vault_ok"] != false || k["set"] != false {
			t.Errorf("%s：状态 = %v", name, k)
		}
	}
}

func TestSDKKeyBecomesUnreadableWhenTheMasterKeyIsReplaced(t *testing.T) {
	dir := t.TempDir()
	f := newExecFixture(t, withKeyVault(dir))
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	masterPath := filepath.Join(dir, "master.key")
	orig, err := os.ReadFile(masterPath)
	if err != nil {
		t.Fatal(err)
	}

	// 主密钥文件被换了（数据库被搬到别的机器、文件丢了重建）：已保存的 Key 解不开，状态要明说，不能装作没有。
	if err := os.WriteFile(masterPath, []byte(strings.Repeat("cd", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k := keyState(t, f.sdkSettingsGet())
	if k["set"] != true || k["readable"] != false || k["saved_at"] == nil {
		t.Fatalf("解不开时的状态 = %v", k)
	}
	if _, err := f.env.hub.issueSDKKeyTicket(context.Background(), f.a.code, "1"); err != errSDKKeyUnreadable {
		t.Fatalf("解不开时不该签发票据：%v", err)
	}

	// 重新设置一次就好了（用的是现在这把主密钥）。
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 || keyState(t, r)["readable"] != true {
		t.Fatalf("重新设置 = %d %s", r.Status, r.Raw)
	}
	// 文件换回来：新密文又解不开了（旧主密钥不在了），状态如实反映。
	if err := os.WriteFile(masterPath, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	if k := keyState(t, f.sdkSettingsGet()); k["set"] != true || k["readable"] != false {
		t.Fatalf("主密钥又换回去之后的状态 = %v", k)
	}
}

// Key 的密文是「为这个用途、这个绑定对象」封的：换一个用途或绑定对象就解不开。
// 这条域隔离让别处（如嵌入提供方）的密文不能被挪进这个位置当 Hub 的 Cursor Key 用，反过来也一样。
// 期望值写字面量而不引用常量：常量被改了，测试要跟着报错，而不是跟着改（变异检查 B01/B02 找到的缺口）。
func TestSDKKeyIsSealedForItsOwnPurposeAndBound(t *testing.T) {
	dir := t.TempDir()
	f := newExecFixture(t, withKeyVault(dir))
	ctx := context.Background()
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	blob, _, ok, err := f.env.store.GetTerminalSDKKeyBlob(ctx)
	if err != nil || !ok {
		t.Fatalf("库里应有密文：%v %v", ok, err)
	}
	v := embedding.NewVault(dir)
	if got, err := v.OpenFor("sdk-cursor-api-key", blob, "cursor-sdk"); err != nil || got != keyCanary {
		t.Fatalf("应在 SDK 的用途与绑定对象下解开：%q %v", got, err)
	}
	for name, c := range map[string][2]string{
		"换用途（嵌入提供方的 Key）": {"embedding-api-key", "cursor-sdk"},
		"换绑定对象":           {"sdk-cursor-api-key", "cursor"},
		"没有绑定对象":          {"sdk-cursor-api-key", ""},
	} {
		if got, err := v.OpenFor(c[0], blob, c[1]); err == nil || got != "" {
			t.Errorf("%s：不该解开：%q %v", name, got, err)
		}
	}

	// 反过来：别处封的密文被挪进这个位置，不能当 Key 用——状态如实说解不开，不签发票据。
	for name, c := range map[string][2]string{
		"嵌入提供方的用途": {"embedding-api-key", "cursor-sdk"},
		"别的绑定对象":   {"sdk-cursor-api-key", "cursor"},
	} {
		foreign, err := v.SealFor(c[0], keyCanary, c[1])
		if err != nil {
			t.Fatalf("%s：封存：%v", name, err)
		}
		if err := f.env.store.SetTerminalSDKKeyBlob(ctx, foreign); err != nil {
			t.Fatal(err)
		}
		if k := keyState(t, f.sdkSettingsGet()); k["set"] != true || k["readable"] != false {
			t.Errorf("%s：状态 = %v", name, k)
		}
		if _, err := f.env.hub.issueSDKKeyTicket(ctx, f.a.code, "1"); err != errSDKKeyUnreadable {
			t.Errorf("%s：不该签发票据：%v", name, err)
		}
	}
}

// 保存设置之后返回的，与读设置页拿到的是同一份完整内容：界面直接拿它刷新整页，所以 Key 状态也要在里面。
func TestSDKSettingsSaveResponseCarriesTheKeyState(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()))
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	r := f.sdkSettingsPut(map[string]any{"detect": "off"})
	if r.Status != 200 {
		t.Fatalf("保存设置：%d %s", r.Status, r.Raw)
	}
	if k := keyState(t, r); k["set"] != true || k["readable"] != true || k["vault_ok"] != true || k["saved_at"] == nil {
		t.Fatalf("保存设置的响应里 Key 状态 = %s", r.Raw)
	}
	if strings.Contains(r.Raw, "CANARY") {
		t.Fatalf("响应里不该有 Key：%s", r.Raw)
	}
}

// 库里有密文、但这个 Hub 没有保险库（没配置，或数据目录不可用了）：状态如实说「解不开」，不签发票据，也不 panic。
func TestSDKKeyWithoutAVaultIsUnreadableNotAPanic(t *testing.T) {
	f := newExecFixture(t) // 没有保险库
	ctx := context.Background()
	if err := f.env.store.SetTerminalSDKKeyBlob(ctx, "sealed-by-an-earlier-run"); err != nil {
		t.Fatal(err)
	}
	if k := keyState(t, f.sdkSettingsGet()); k["set"] != true || k["readable"] != false || k["vault_ok"] != false {
		t.Fatalf("没有保险库时的状态 = %v", k)
	}
	if _, err := f.env.hub.issueSDKKeyTicket(ctx, f.a.code, "1"); err != errSDKKeyUnreadable {
		t.Fatalf("没有保险库不该签发票据：%v", err)
	}
}

// 解开的结果是空串也不算读到：不能让 Hub 把一个空 Key 兑换给垫片。保险库自己不会封存空串，所以用底层封存器造一份。
func TestSDKKeyEmptyPlaintextIsUnreadable(t *testing.T) {
	dir := t.TempDir()
	f := newExecFixture(t, withKeyVault(dir))
	ctx := context.Background()
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 { // 让主密钥文件存在
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := secure.NewSealer(strings.TrimSpace(string(raw)), "sdk-cursor-api-key")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := sealer.Seal([]byte(""), "sdk-cursor-api-key|cursor-sdk")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := embedding.NewVault(dir).OpenFor("sdk-cursor-api-key", blob, "cursor-sdk"); err != nil || got != "" {
		t.Fatalf("前提：保险库应能解开这份空串密文：%q %v", got, err) // 否则下面测的就不是「空串」这条守卫
	}
	if err := f.env.store.SetTerminalSDKKeyBlob(ctx, blob); err != nil {
		t.Fatal(err)
	}
	if k := keyState(t, f.sdkSettingsGet()); k["set"] != true || k["readable"] != false {
		t.Fatalf("空串密文的状态 = %v", k)
	}
	if _, err := f.env.hub.issueSDKKeyTicket(ctx, f.a.code, "1"); err != errSDKKeyUnreadable {
		t.Fatalf("空串密文不该签发票据：%v", err)
	}
}

// ---------- 票据：签发与兑换 ----------

func TestSDKKeyTicketIsRedeemedOnceAndAudited(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()))
	hub := f.env.hub
	ctx := context.Background()

	// 没有 Key 不签发（运行在启动前就能说清楚原因）。
	if _, err := hub.issueSDKKeyTicket(ctx, f.a.code, "7"); err != errSDKKeyNotSet {
		t.Fatalf("没保存 Key 不该签发：%v", err)
	}
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}

	ticket := f.issueKeyTicket(t, "7")
	if ticket == "" || strings.Contains(ticket, keyCanary) {
		t.Fatalf("票据 = %q", ticket)
	}
	st, hdr, raw := f.redeem(t, bearer(ticket)...)
	if st != 200 || raw != `{"key":"`+keyCanary+`"}` {
		t.Fatalf("兑换 = %d %s", st, raw)
	}
	if got := hdr.Get("Cache-Control"); got != "no-store" || hdr.Get("Pragma") != "no-cache" {
		t.Fatalf("响应头应禁止缓存：%v", hdr)
	}
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q", ct)
	}
	rows := f.auditsOf(t, EvSDKKeyRedeem)
	if len(rows) != 1 || rows[0].Result != ResultOK || rows[0].Actor != "system" || rows[0].ActorKind != ActorSystem ||
		rows[0].MachineCode != f.a.code || rows[0].Detail != "redeemed preset=7" || rows[0].IP == "" {
		t.Fatalf("兑换审计 = %+v", rows)
	}
	f.noKeyAnywhere(t)

	// 同一张票据只能用一次。
	st, hdr, raw = f.redeem(t, bearer(ticket)...)
	if st != 401 || raw != unauthorizedBody || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("第二次兑换应 401：%d %s %v", st, raw, hdr)
	}
	rows = f.auditsOf(t, EvSDKKeyRedeem)
	if len(rows) != 2 || rows[0].Result != ResultDeny || rows[0].Actor != "system" || rows[0].ActorKind != ActorSystem ||
		rows[0].MachineCode != "" || !strings.Contains(rows[0].Detail, "ticket invalid, expired or already used") {
		t.Fatalf("拒绝审计 = %+v", rows)
	}

	// 签发出来的票据，写法要是垫片肯收的那种（直接用垫片源码里的正则）。
	shimRe := regexp.MustCompile(goStringLit(t, filepath.Join("..", "..", "cmd", "relaymesh-sdk-agent", "keyticket.go"), "ticketRe"))
	for i := 0; i < 5; i++ {
		if tk := f.issueKeyTicket(t, ""); !shimRe.MatchString(tk) {
			t.Fatalf("票据 %q 不合垫片的写法 %s", tk, shimRe)
		}
	}
}

func TestSDKKeyTicketBindsPresetOnlyWhenGiven(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()))
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if st, _, _ := f.redeem(t, bearer(f.issueKeyTicket(t, ""))...); st != 200 {
		t.Fatalf("兑换 = %d", st)
	}
	rows := f.auditsOf(t, EvSDKKeyRedeem)
	if len(rows) != 1 || rows[0].Detail != "redeemed" {
		t.Fatalf("没有预设时详情只有 redeemed：%+v", rows)
	}
}

func TestSDKKeyTicketLivesThreeMinutes(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()), withFakeClock())
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	early, late := f.issueKeyTicket(t, "1"), f.issueKeyTicket(t, "2")

	f.env.clock.Advance(3*time.Minute - time.Second)
	if st, _, raw := f.redeem(t, bearer(early)...); st != 200 {
		t.Fatalf("到期前一秒应还能兑换：%d %s", st, raw)
	}
	f.env.clock.Advance(2 * time.Second)
	if st, _, raw := f.redeem(t, bearer(late)...); st != 401 || raw != unauthorizedBody {
		t.Fatalf("过期的票据应 401：%d %s", st, raw)
	}
}

// 所有失败的响应一模一样：没有票据、票据不对、已用过、过期、没保存 Key、Key 解不开——外面分不出区别。
func TestSDKKeyRedeemFailuresAreIndistinguishable(t *testing.T) {
	dir := t.TempDir()
	f := newExecFixture(t, withKeyVault(dir), withFakeClock())
	hub := f.env.hub
	hub.SetFreshUnlockWindow(time.Hour) // 下面要拨动时钟，别让解锁令牌因此「不够新」
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	good := f.issueKeyTicket(t, "1")

	// 终端 WebSocket 票据（另一个票据库、另一种用途）拿来兑换：不认。
	wsTicket, err := hub.tickets.Issue(ticketPurposeTerm, testUser, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// 同一个票据库里别的用途的票据：不认，也不会因此被销毁。
	otherPurpose, err := hub.sdkKeyTickets.Issue("something-else", f.a.code, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		headers []string
	}{
		{"没有 Authorization", nil},
		{"空票据", []string{"Authorization", "Bearer "}},
		{"不是 Bearer", []string{"Authorization", "Basic " + good}},
		{"票据放在别的头里", []string{"X-Ticket", good}},
		{"乱写的票据", bearer("not-a-ticket")},
		{"终端 WebSocket 票据", bearer(wsTicket)},
		{"别的用途的票据", bearer(otherPurpose)},
	}
	for _, c := range cases {
		st, hdr, raw := f.redeem(t, c.headers...)
		if st != 401 || raw != unauthorizedBody || hdr.Get("Cache-Control") != "no-store" {
			t.Errorf("%s：应是统一的 401：%d %s %v", c.name, st, raw, hdr)
		}
	}
	if _, ok := hub.sdkKeyTickets.Redeem(otherPurpose, "something-else"); !ok {
		t.Error("用途不对的兑换不该销毁别人的票据")
	}
	// 票据在地址里或请求体里都不认。
	for _, path := range []string{SDKKeyRoute + "?ticket=" + good, SDKKeyRoute + "?token=" + good} {
		req, _ := http.NewRequest("POST", f.env.srv.URL+path, strings.NewReader(`{"ticket":"`+good+`"}`))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 401 || string(b) != unauthorizedBody {
			t.Errorf("%s：票据放在地址或请求体里不该被认：%d %s", path, resp.StatusCode, b)
		}
	}
	// 只有 POST 有这个入口。
	getReq, _ := http.NewRequest("GET", f.env.srv.URL+SDKKeyRoute, nil)
	getReq.Header.Set("Authorization", "Bearer "+good)
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != 404 {
		t.Errorf("GET 不该有这个入口：%d", getResp.StatusCode)
	}

	// 过期：好票据此前一次都没被用过（上面所有失败都不消耗它），时钟拨过 4 分钟之后同样是统一的 401。
	f.env.clock.Advance(4 * time.Minute)
	if st, _, raw := f.redeem(t, bearer(good)...); st != 401 || raw != unauthorizedBody {
		t.Errorf("过期的票据应是统一的 401：%d %s", st, raw)
	}

	// 没保存 Key / Key 解不开：票据本身是好的，响应仍然一样；票据被消耗；原因只进审计。
	for _, scenario := range []struct {
		name, why string
		prepare   func()
	}{
		{"Key 被清除", "no key saved", func() {
			if err := f.env.store.DeleteTerminalSDKKeyBlob(context.Background()); err != nil {
				t.Fatal(err)
			}
		}},
		{"Key 解不开", "key unreadable", func() {
			if err := os.WriteFile(filepath.Join(dir, "master.key"), []byte(strings.Repeat("cd", 32)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		// 先让 Key 处在好的状态再签发（签发要求能解开），然后让它出问题。
		if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
			t.Fatalf("%s：%d %s", scenario.name, r.Status, r.Raw)
		}
		tk := f.issueKeyTicket(t, "9")
		scenario.prepare()
		st, _, raw := f.redeem(t, bearer(tk)...)
		if st != 401 || raw != unauthorizedBody {
			t.Errorf("%s：应是统一的 401：%d %s", scenario.name, st, raw)
		}
		rows := f.auditsOf(t, EvSDKKeyRedeem)
		if len(rows) == 0 || rows[0].Result != ResultDeny || rows[0].MachineCode != f.a.code ||
			rows[0].Detail != "denied: "+scenario.why+" preset=9" {
			t.Errorf("%s：审计 = %+v", scenario.name, rows)
		}
		if st, _, _ := f.redeem(t, bearer(tk)...); st != 401 {
			t.Errorf("%s：票据应已被消耗：%d", scenario.name, st)
		}
	}
	f.noKeyAnywhere(t)
}

// 兑换入口是公开的：有人拿乱写的票据反复撞，拒绝审计不能把审计表刷满——同一来源地址的同类拒绝一分钟内只落盘有限几条（其余合并）。
// 限速（每分钟 30 次）管的是请求，审计限流管的是落盘，两道各有各的用处：换着地址撞的人绕得开前者，绕不开后者的合并。
func TestSDKKeyRedeemDenialsDoNotFloodTheAudit(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()), withFakeClock())
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	const attempts = 25 // 低于每分钟 30 次的限速：每一次都真的走到兑换逻辑
	for i := 0; i < attempts; i++ {
		if st, _, raw := f.redeem(t, bearer("not-a-ticket")...); st != 401 || raw != unauthorizedBody {
			t.Fatalf("第 %d 次应是统一的 401：%d %s", i+1, st, raw)
		}
	}
	rows := f.auditsOf(t, EvSDKKeyRedeem)
	if len(rows) == 0 || len(rows) > auditRateBurst {
		t.Fatalf("%d 次乱撞应只落盘 1 到 %d 条拒绝审计，实际 %d 条", attempts, auditRateBurst, len(rows))
	}
	for _, r := range rows {
		if r.Result != ResultDeny {
			t.Errorf("乱撞的审计应是拒绝：%+v", r)
		}
	}
}

// 清除 Key 时尚未兑换的票据一并作废：之后再保存的 Key，不会被清除之前签发的票据取走。
func TestSDKKeyDeleteRevokesOutstandingTickets(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()))
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	old := f.issueKeyTicket(t, "1")
	if r := f.sdkKeyDelete(); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if r := f.sdkKeyPut("sk-another-key-0123456789"); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if st, _, raw := f.redeem(t, bearer(old)...); st != 401 || raw != unauthorizedBody {
		t.Fatalf("清除之前签发的票据应已作废：%d %s", st, raw)
	}
	// 新签发的票据取到的是现在的 Key。
	if st, _, raw := f.redeem(t, bearer(f.issueKeyTicket(t, "2"))...); st != 200 || !strings.Contains(raw, "sk-another-key-0123456789") {
		t.Fatalf("新票据应取到现在的 Key：%d %s", st, raw)
	}
}

// 替换 Key 不使尚未兑换的票据作废：票据取的是兑换那一刻保存着的 Key（运行刚启动时换 Key 不该让这次运行失败）。
func TestSDKKeyReplaceKeepsOutstandingTicketsValid(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()))
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	tk := f.issueKeyTicket(t, "1")
	if r := f.sdkKeyPut("sk-replacement-0123456789"); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if st, _, raw := f.redeem(t, bearer(tk)...); st != 200 || !strings.Contains(raw, "sk-replacement-0123456789") {
		t.Fatalf("替换 Key 之后，未兑换的票据取到的应是新 Key：%d %s", st, raw)
	}
}

func TestSDKKeyTicketStoreHasACapacity(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()))
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	for i := 0; i < sdkKeyTicketMax; i++ {
		if _, err := f.env.hub.issueSDKKeyTicket(context.Background(), f.a.code, ""); err != nil {
			t.Fatalf("第 %d 张票据：%v", i+1, err)
		}
	}
	if _, err := f.env.hub.issueSDKKeyTicket(context.Background(), f.a.code, ""); err != secure.ErrTooManyTickets {
		t.Fatalf("超过上限应拒绝：%v", err)
	}
}

// ---------- 兑换入口的限速 ----------

func TestSDKKeyRedeemIsRateLimitedPerSourceAddress(t *testing.T) {
	f := newExecFixture(t, withKeyVault(t.TempDir()), withFakeClock())
	if r := f.sdkKeyPut(keyCanary); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	// 每个来源地址每分钟 30 次是对外的约定（方案与手册里都这么写）：这里写死数字、不引用常量——
	// 引用常量的话，有人把上限悄悄改成 3000（等于没有限速），这个测试照样通过。
	for i := 0; i < 30; i++ {
		if st, _, _ := f.redeem(t, bearer("not-a-ticket")...); st != 401 {
			t.Fatalf("第 %d 次应 401：%d", i+1, st)
		}
	}
	// 超出之后一律 429（带 Retry-After），连好票据也不例外：限的是来源地址，不看内容；好票据没有被消耗。
	good := f.issueKeyTicket(t, "1")
	st, hdr, raw := f.redeem(t, bearer(good)...)
	if st != 429 || hdr.Get("Retry-After") != "60" || hdr.Get("Cache-Control") != "no-store" || strings.Contains(raw, "key") {
		t.Fatalf("超限应 429：%d %v %s", st, hdr, raw)
	}
	// 另一个来源地址不受影响（测试服务器信任转发头）。
	if st, _, raw := f.redeem(t, "Authorization", "Bearer not-a-ticket", "X-Forwarded-For", "203.0.113.9"); st != 401 {
		t.Fatalf("别的来源地址不该被限：%d %s", st, raw)
	}
	// 窗口过去之后恢复，好票据还在，可以用。
	f.env.clock.Advance(61 * time.Second)
	if st, _, raw := f.redeem(t, bearer(good)...); st != 200 || !strings.Contains(raw, keyCanary) {
		t.Fatalf("窗口过后应恢复：%d %s", st, raw)
	}
}

// ---------- 与垫片的契约 ----------

// goStringLit 取一个包级常量或变量的字符串字面量：`const x = "…"` 或 `var x = regexp.MustCompile("…")`。
func goStringLit(t *testing.T, path, name string) string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	lit := func(e ast.Expr) (string, bool) {
		if call, ok := e.(*ast.CallExpr); ok && len(call.Args) == 1 {
			e = call.Args[0]
		}
		bl, ok := e.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(bl.Value)
		return s, err == nil
	}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, sp := range gd.Specs {
			vs, ok := sp.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if n.Name == name && i < len(vs.Values) {
					if s, ok := lit(vs.Values[i]); ok {
						return s
					}
				}
			}
		}
	}
	t.Fatalf("%s 里没有字符串常量 / 变量 %s", path, name)
	return ""
}

// Hub 的兑换入口路径与垫片拼出来的路径必须是同一个：垫片是独立的 main 包不能直接引用，就对照源码里的字面量。
func TestSDKKeyRouteStaysInStepWithTheShim(t *testing.T) {
	shim := goStringLit(t, filepath.Join("..", "..", "cmd", "relaymesh-sdk-agent", "keyticket.go"), "keyTicketPath")
	if shim != SDKKeyRoute {
		t.Fatalf("垫片兑换 Key 的路径是 %q，Hub 挂的是 %q", shim, SDKKeyRoute)
	}
}

// goDeclValue 取一个包级常量或变量声明的值表达式。
func goDeclValue(t *testing.T, path, name string) ast.Expr {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, sp := range gd.Specs {
			vs, ok := sp.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if n.Name == name && i < len(vs.Values) {
					return vs.Values[i]
				}
			}
		}
	}
	t.Fatalf("%s 里没有包级声明 %s", path, name)
	return nil
}

// goIntLit 取一个整数常量的值。
func goIntLit(t *testing.T, path, name string) int {
	t.Helper()
	bl, ok := goDeclValue(t, path, name).(*ast.BasicLit)
	if !ok || bl.Kind != token.INT {
		t.Fatalf("%s 里的 %s 不是整数字面量", path, name)
	}
	n, err := strconv.Atoi(bl.Value)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// goStringSliceLit 取 `var x = []string{"a", "b"}` 里的字符串。
func goStringSliceLit(t *testing.T, path, name string) []string {
	t.Helper()
	cl, ok := goDeclValue(t, path, name).(*ast.CompositeLit)
	if !ok {
		t.Fatalf("%s 里的 %s 不是切片字面量", path, name)
	}
	var out []string
	for _, e := range cl.Elts {
		bl, ok := e.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			t.Fatalf("%s 里的 %s 有非字符串元素", path, name)
		}
		s, err := strconv.Unquote(bl.Value)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// 命令里的票据与地址要满足垫片接收时的校验：票据的写法、地址长度上限、能力名、两个参数名，都对照垫片源码里的字面量
// （垫片是独立的 main 包，Hub 不能引用它；改了一边忘了另一边，这里先报错，而不是等到主机上才发现垫片拒收）。
func TestSDKKeyArgsStayInStepWithTheShim(t *testing.T) {
	shimDir := filepath.Join("..", "..", "cmd", "relaymesh-sdk-agent")
	ticketFile := filepath.Join(shimDir, "keyticket.go")
	if re := goStringLit(t, ticketFile, "ticketRe"); re != sdkKeyTicketRe.String() {
		t.Errorf("垫片收的票据写法是 %s，Hub 检查的是 %s", re, sdkKeyTicketRe)
	}
	if n := goIntLit(t, ticketFile, "maxKeyURLLength"); n != sdkKeyURLMax {
		t.Errorf("垫片收的 --key-url 最长 %d，Hub 检查的是 %d", n, sdkKeyURLMax)
	}
	caps := goStringSliceLit(t, filepath.Join(shimDir, "bridge_cmd.go"), "shimCapabilities")
	for _, want := range []string{sdkCapBridge, sdkCapKeyTicket} {
		if !slices.Contains(caps, want) {
			t.Errorf("垫片声明的能力 %v 里没有 Hub 要认的 %q", caps, want)
		}
	}
	// 垫片的参数表里要有 Hub 往命令里写的两个参数（不认识的参数垫片会直接报错退出）。
	args, err := os.ReadFile(filepath.Join(shimDir, "args.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--key-ticket", "--key-url"} {
		if !regexp.MustCompile(`"` + regexp.QuoteMeta(flag) + `":\s+kindValue`).Match(args) {
			t.Errorf("垫片的参数表里没有带值的 %s", flag)
		}
	}
	// Hub 的地址上限不能比垫片的上限大：规整后的地址（<= MaxSDKHubURLLen）一定放得进 --key-url。
	if store.MaxSDKHubURLLen > goIntLit(t, ticketFile, "maxKeyURLLength") {
		t.Errorf("Hub 地址上限 %d 超过垫片 --key-url 的上限", store.MaxSDKHubURLLen)
	}
}
