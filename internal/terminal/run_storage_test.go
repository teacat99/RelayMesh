package terminal

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/termexec"
)

// 模型运行记录的存储与保护（#329 第 1 期）：设置页状态、条数上限清理、文本列加密在 Hub 里的接线。

func randomSeedB64(t *testing.T) string {
	t.Helper()
	seed := make([]byte, 32)
	if _, err := rand.Read(seed); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(seed)
}

func withRunStorage(runMax int, keeper *recordkey.Keeper) envOption {
	return func(o *Options, _ *testEnv) {
		o.RunMax = runMax
		o.RecordKeeper = keeper
	}
}

func runRow(id string, state string, ended bool, created time.Time) *model.TerminalRun {
	r := &model.TerminalRun{
		RunID: id, ThreadKey: "t", Target: "hostA", State: state, CredentialID: 1, CredentialName: "tok",
		Command: "echo " + id, ActorKind: "model", CreatedAt: created,
	}
	if ended {
		at := created.Add(time.Second)
		r.EndedAt = &at
	}
	return r
}

func runStorageOf(t *testing.T, e *testEnv) map[string]any {
	t.Helper()
	res := e.call("GET", "/api/v1/terminal/status", nil, "Authorization", humanAuth(testUser))
	if res.Status != 200 {
		t.Fatalf("status: %d %s", res.Status, res.Raw)
	}
	rs, _ := res.Body["run_storage"].(map[string]any)
	if rs == nil {
		t.Fatalf("status 应带 run_storage: %s", res.Raw)
	}
	return rs
}

func TestStatusRunStorageDefaultsToOff(t *testing.T) {
	e := newTestEnv(t)
	rs := runStorageOf(t, e)
	enc, _ := rs["encryption"].(map[string]any)
	if rs["run_max"] != float64(0) || enc["switch"] != false || enc["state"] != recordkey.StateOff || enc["key_id"] != "" || enc["seal_failures"] != float64(0) {
		t.Fatalf("没配置时应是「关、无上限」: %v", rs)
	}
	usage, _ := rs["usage"].(map[string]any)
	if usage["total"] != float64(0) || usage["sealed"] != float64(0) {
		t.Fatalf("空库占用: %v", rs)
	}
}

func TestStatusRunStorageReportsEncryptionAndUsage(t *testing.T) {
	seed := randomSeedB64(t)
	keeper := recordkey.New(recordkey.Options{Enabled: true, EnvKey: seed})
	e := newTestEnv(t, withRunStorage(1000, keeper))
	e.store.SetRunTextCrypto(keeper) // 生产里由 api.newTerminalHub 装；测试环境手动装

	ctx := context.Background()
	old := time.Now().Add(-72 * time.Hour).Truncate(time.Second)
	if err := e.store.CreateTerminalRun(ctx, runRow("sealed-1", model.RunSucceeded, true, old)); err != nil {
		t.Fatal(err)
	}
	if err := e.store.CreateTerminalRun(ctx, runRow("sealed-2", model.RunRunning, false, time.Now())); err != nil {
		t.Fatal(err)
	}

	res := e.call("GET", "/api/v1/terminal/status", nil, "Authorization", humanAuth(testUser))
	rs, _ := res.Body["run_storage"].(map[string]any)
	enc, _ := rs["encryption"].(map[string]any)
	if rs["run_max"] != float64(1000) || enc["switch"] != true || enc["state"] != recordkey.StateActive || enc["source"] != recordkey.SourceEnv {
		t.Fatalf("加密应为开启、来源环境变量: %v", rs)
	}
	kid, _ := enc["key_id"].(string)
	if len(kid) != 19 || strings.Count(kid, "-") != 3 {
		t.Fatalf("指纹应排成 XXXX-XXXX-XXXX-XXXX: %q", kid)
	}
	usage, _ := rs["usage"].(map[string]any)
	if usage["total"] != float64(2) || usage["active"] != float64(1) || usage["sealed"] != float64(2) || usage["oldest"] == nil {
		t.Fatalf("占用: %v", usage)
	}
	// 密钥本身（种子及其派生物）绝不出现在任何回包里。
	if strings.Contains(res.Raw, seed) || strings.Contains(res.Raw, strings.TrimRight(seed, "=")) {
		t.Fatal("status 回包里不该出现密钥种子")
	}
}

func TestStatusRunStorageReportsMissingKeyHonestly(t *testing.T) {
	// 开关开着但没有可用密钥（既无环境变量也无数据目录）：如实说 no_key，并带原因。
	keeper := recordkey.New(recordkey.Options{Enabled: true})
	e := newTestEnv(t, withRunStorage(0, keeper))
	enc, _ := runStorageOf(t, e)["encryption"].(map[string]any)
	if enc["switch"] != true || enc["state"] != recordkey.StateNoKey || enc["key_id"] != "" || enc["error"] == "" {
		t.Fatalf("没有密钥时应报 no_key: %v", enc)
	}
}

func TestRunUsageCacheExpiresAndSurvivesErrors(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	base := time.Now()
	var c runUsageCache

	u, ok := c.get(ctx, e.store, base)
	if !ok || u.Total != 0 {
		t.Fatalf("首次 = %+v %v", u, ok)
	}
	if err := e.store.CreateTerminalRun(ctx, runRow("c1", model.RunSucceeded, true, base)); err != nil {
		t.Fatal(err)
	}
	if u, _ := c.get(ctx, e.store, base.Add(runUsageTTL-time.Second)); u.Total != 0 {
		t.Fatalf("缓存期内应给旧值: %+v", u)
	}
	if u, _ := c.get(ctx, e.store, base.Add(runUsageTTL+time.Second)); u.Total != 1 {
		t.Fatalf("过期后应重新统计: %+v", u)
	}

	// 库不可用时：给出旧值，一次失败不把缓存冲掉；从没成功过则 ok=false。
	broken, err := store.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := broken.Close(); err != nil {
		t.Fatal(err)
	}
	if u, ok := c.get(ctx, broken, base.Add(10*runUsageTTL)); !ok || u.Total != 1 {
		t.Fatalf("统计失败应回落到旧值: %+v %v", u, ok)
	}
	var fresh runUsageCache
	if _, ok := fresh.get(ctx, broken, base); ok {
		t.Fatal("从没成功过时应报告不可用")
	}
}

func TestMaintainPrunesRunsOverCapButNeverActiveOnes(t *testing.T) {
	e := newTestEnv(t, withRunStorage(3, nil))
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	for i, id := range []string{"e1", "e2", "e3", "e4", "e5", "e6"} {
		if err := e.store.CreateTerminalRun(ctx, runRow(id, model.RunSucceeded, true, base.Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.store.CreateTerminalRun(ctx, runRow("live", model.RunRunning, false, base)); err != nil {
		t.Fatal(err)
	}

	e.hub.exec.maintain(e.clock.Now())

	left, err := e.store.ListTerminalRuns(ctx, store.RunFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, r := range left {
		ids[r.RunID] = true
	}
	if len(ids) != 3 || !ids["e5"] || !ids["e6"] || !ids["live"] {
		t.Fatalf("超出上限应只删最旧的已结束记录、进行中的永不删: %v", ids)
	}
}

// 整条链路：模型提交 → 主机执行 → 终结写库。库里的五个文本列是密文，经服务层与 REST 读到的是明文，其余元数据列不变。
func TestExecRunIsSealedAtRestAndPlainThroughServiceAndREST(t *testing.T) {
	seed := randomSeedB64(t)
	keeper := recordkey.New(recordkey.Options{Enabled: true, EnvKey: seed})
	f := newExecFixture(t, withRunStorage(0, keeper))
	f.env.store.SetRunTextCrypto(keeper)
	f.completeWith("TOPSECRET-OUTPUT line\n")

	req := waitSet(5)
	req.Target, req.Command, req.Description, req.Thread = "build box", "echo TOPSECRET-CMD", "TOPSECRET-DESC", "demo"
	res, err := f.exec(t, f.caller(nil), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != model.RunSucceeded || res.Stdout == nil || res.Stdout.Text != "TOPSECRET-OUTPUT line\n" {
		t.Fatalf("模型拿到的结果必须是明文: %+v", res)
	}
	eventually(t, 3*time.Second, "终态已写库", func() bool { return f.dbRun(t, res.RunID).State == model.RunSucceeded })

	// 库里的原始列：凡非空的文本列都是密文，且不含任何明文片段。
	var raw struct{ Command, Description, Cwd, PreviewHead, PreviewTail string }
	row := f.env.store.DB().Raw("SELECT command, description, cwd, preview_head, preview_tail FROM terminal_runs WHERE run_id = ?", res.RunID).Row()
	if err := row.Scan(&raw.Command, &raw.Description, &raw.Cwd, &raw.PreviewHead, &raw.PreviewTail); err != nil {
		t.Fatal(err)
	}
	for col, v := range map[string]string{"command": raw.Command, "description": raw.Description, "preview_head": raw.PreviewHead} {
		if !strings.HasPrefix(v, "rmenc1:v1:") || strings.Contains(v, "TOPSECRET") {
			t.Errorf("%s 在库里应是密文: %q", col, v)
		}
	}
	for col, v := range map[string]string{"cwd": raw.Cwd, "preview_tail": raw.PreviewTail} {
		if v != "" && (!strings.HasPrefix(v, "rmenc1:v1:") || strings.Contains(v, "TOPSECRET")) {
			t.Errorf("%s 在库里应是密文（或为空）: %q", col, v)
		}
	}

	// 存储层 / 服务层 / REST 都给明文。
	rec := f.dbRun(t, res.RunID)
	if rec.Command != "echo TOPSECRET-CMD" || rec.Description != "TOPSECRET-DESC" || !strings.Contains(rec.PreviewHead, "TOPSECRET-OUTPUT") {
		t.Fatalf("存储层读回应是明文: %+v", rec)
	}
	if rec.Target != f.a.code || rec.ThreadKey == "" || rec.CredentialName != "cursor-main" || rec.State != model.RunSucceeded {
		t.Fatalf("元数据列保持明文: %+v", rec)
	}
	st, err := f.svc.Run(context.Background(), f.caller(nil), termexec.RunRequest{Action: "status", RunID: res.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.(*termexec.RunResult); got.State != model.RunSucceeded {
		t.Fatalf("status = %+v", got)
	}
	one := f.env.call("GET", "/api/v1/terminal/exec/runs/"+res.RunID, nil, "Authorization", humanAuth(testUser))
	if one.Status != 200 || !strings.Contains(one.Raw, "echo TOPSECRET-CMD") || strings.Contains(one.Raw, "rmenc1:") {
		t.Fatalf("REST 详情应是明文: %d %s", one.Status, one.Raw)
	}
	list := f.env.call("GET", "/api/v1/terminal/exec/runs", nil, "Authorization", humanAuth(testUser))
	if list.Status != 200 || !strings.Contains(list.Raw, "TOPSECRET-DESC") || strings.Contains(list.Raw, "rmenc1:") {
		t.Fatalf("REST 列表应是明文: %d %s", list.Status, list.Raw)
	}
	if rs := runStorageOf(t, f.env); rs["usage"].(map[string]any)["sealed"] != float64(1) {
		t.Fatalf("设置页应数到 1 条已加密: %v", rs)
	}
}

func TestMaintainWithoutCapKeepsEverything(t *testing.T) {
	e := newTestEnv(t, withRunStorage(0, nil))
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	for i, id := range []string{"k1", "k2", "k3", "k4"} {
		if err := e.store.CreateTerminalRun(ctx, runRow(id, model.RunSucceeded, true, base.Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	e.hub.exec.maintain(e.clock.Now())
	if left, _ := e.store.ListTerminalRuns(ctx, store.RunFilter{Limit: 100}); len(left) != 4 {
		t.Fatalf("上限为 0 表示不限，不该删任何记录: %d", len(left))
	}
}
