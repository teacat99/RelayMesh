//go:build unix

package sdkbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 整条链路上的 Max 守卫：假桥的 ListModels 与真实桥同形（有变体与默认标记、没有 isMaxMode），
// 公开目录是 httptest 起的假服务，内容是真实账号截下来的 8 个模型（testdata/rest_models_trimmed.json）。
// 断言的是垫片对外的行为：发给桥的 CreateAgent 里到底写了哪些参数、拒绝时的退出码与末行、REST 请求有没有发、发了几次、带没带 Key。

// fixtureFakeModels 把夹具变成假桥的模型目录（去掉 aliases / isMaxMode / 空 params，和真实桥的响应一致）。
func fixtureFakeModels(t *testing.T) []fakebridge.Model {
	t.Helper()
	var doc struct {
		Items []fakebridge.Model `json:"items"`
	}
	if err := json.Unmarshal(bridgeJSON(t, fixtureRaw(t)), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Items) == 0 {
		t.Fatal("夹具里没有模型")
	}
	return doc.Items
}

type maxLab struct {
	*runLab
	rest *restLab
}

// newMaxLab 起一个假桥加一个假的公开目录；h 为 nil 时目录就是夹具原文。
func newMaxLab(t *testing.T, h http.HandlerFunc) *maxLab {
	t.Helper()
	if h == nil {
		h = serveBody(200, string(fixtureRaw(t)))
	}
	return &maxLab{runLab: newRunLab(t, fakebridge.Scenario{Models: fixtureFakeModels(t)}), rest: newRESTLab(t, h)}
}

// strictCfg 给出核对 Max 的配置（和命令行默认一致）。
func (l *maxLab) strictCfg(model string, max MaxMode, params ...ModelParam) RunConfig {
	cfg := l.runLab.cfg("hi")
	cfg.Model, cfg.Max, cfg.Params = model, max, params
	cfg.MaxCheck, cfg.BackendURL = MaxCheckStrict, l.rest.URL
	return cfg
}

func paramList(kv ...string) []any {
	var out []any
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, map[string]any{"id": kv[i], "value": kv[i+1]})
	}
	return out
}

func createdModel(t *testing.T, l *runLab) map[string]any {
	t.Helper()
	bodies := l.rpcBodies(mCreate)
	if len(bodies) != 1 {
		t.Fatalf("应有 1 次 CreateAgent，实际 %d 次：%v", len(bodies), l.methods())
	}
	m, _ := dig(bodies[0], "options", "model").(map[string]any)
	return m
}

func TestRunMaxCheckPicksTheNonMaxVariantAndSendsFullParams(t *testing.T) {
	cases := []struct {
		name     string
		explicit []ModelParam
		want     []any
		notes    []string
	}{
		{"用户要的组合：300k + max 推理力度", mp("reasoning_effort", "max", "context", "300k"), paramList("context", "300k", "reasoning_effort", "max"),
			[]string{"Max off：选了变体", "目录标明它不是 Max Mode"}},
		{"只写 effort=max：漏写的 context 按目录补成 300k，而不是落到默认的 1M Max", mp("reasoning_effort", "max"), paramList("context", "300k", "reasoning_effort", "max"),
			[]string{"没写的参数按目录补齐：context=300k"}},
		{"什么也不写：取最接近默认变体的非 Max 档位", nil, paramList("context", "300k", "reasoning_effort", "high"),
			[]string{"没写的参数按目录补齐：context=300k reasoning_effort=high"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newMaxLab(t, nil)
			if code := lab.runCfg(lab.strictCfg("claude-sonnet-5-5", MaxOff, tc.explicit...)); code != ExitOK {
				t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
			}
			reqs := lab.rest.requests()
			if len(reqs) != 1 || reqs[0].Auth != "Bearer "+testKey || reqs[0].Path != "/v1/models" {
				t.Fatalf("公开目录应当只被问一次，且带 Key：%+v", reqs)
			}
			want := map[string]any{"id": "claude-sonnet-5-5", "params": tc.want}
			if got := createdModel(t, lab.runLab); !reflect.DeepEqual(got, want) {
				t.Errorf("CreateAgent 的 model = %v，想要 %v", got, want)
			}
			stderr := lab.errb.String()
			for _, n := range tc.notes {
				if !strings.Contains(stderr, n) {
					t.Errorf("stderr 里应有 %q：\n%s", n, stderr)
				}
			}
			if all := lab.out.String() + stderr; strings.Contains(all, testKey) {
				t.Errorf("输出里出现了 Key")
			}
			lab.assertBridgesGone()
		})
	}
}

func TestRunMaxCheckMaxOnSelectsOnlyMaxVariants(t *testing.T) {
	lab := newMaxLab(t, nil)
	if code := lab.runCfg(lab.strictCfg("claude-sonnet-5-5", MaxOn, mp("reasoning_effort", "max")...)); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	want := map[string]any{"id": "claude-sonnet-5-5", "params": paramList("context", "1m", "reasoning_effort", "max")}
	if got := createdModel(t, lab.runLab); !reflect.DeepEqual(got, want) {
		t.Errorf("--max on 应当选 1M 档位：%v", got)
	}
	if !strings.Contains(lab.errb.String(), "Max on：选了变体") || !strings.Contains(lab.errb.String(), "目录标明它是 Max Mode") {
		t.Errorf("诊断里应说明选的是 Max 变体：\n%s", lab.errb.String())
	}
}

func TestRunMaxCheckModelsWithoutMaxVariantsNeedNoParams(t *testing.T) {
	lab := newMaxLab(t, nil)
	if code := lab.runCfg(lab.strictCfg("gpt-5-mini", MaxOff)); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if got := createdModel(t, lab.runLab); !reflect.DeepEqual(got, map[string]any{"id": "gpt-5-mini"}) {
		t.Errorf("没有参数的模型不该带 params：%v", got)
	}
}

func TestRunMaxCheckRefusesWhatCannotRunWithMaxOff(t *testing.T) {
	cases := []struct {
		name     string
		model    string
		max      MaxMode
		explicit []ModelParam
		contains []string
	}{
		{"唯一变体就是 Max 的模型", "kimi-k2.7-code", MaxOff, nil, []string{`"kimi-k2.7-code"`, "所有变体都是 Max Mode", "--max on"}},
		{"全是 Max 变体的模型", "claude-opus-5-5", MaxOff, nil, []string{`"claude-opus-5-5"`, "所有变体都是 Max Mode"}},
		{"参数限定到 1M（Max 档位）", "claude-sonnet-5-5", MaxOff, mp("context", "1m"), []string{"context=1m", "需要 Max Mode", "非 Max 档位", "--max on"}},
		{"--max on 却限定到非 Max 档位", "claude-sonnet-5-5", MaxOn, mp("context", "300k"), []string{"context=300k", "非 Max 变体", "与 --max on 冲突"}},
		{"--max on 但模型没有 Max 变体", "gpt-5-mini", MaxOn, nil, []string{`"gpt-5-mini"`, "没有 Max 变体", "--max on 无法生效"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newMaxLab(t, nil)
			if code := lab.runCfg(lab.strictCfg(tc.model, tc.max, tc.explicit...)); code != ExitUsage {
				t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitUsage, lab.errb.String())
			}
			wantErrorLine(t, lab.errb.String(), "NonRetriableError: [invalid_argument] ", tc.contains...)
			if lab.out.String() != "" {
				t.Errorf("拒绝时 stdout 应为空：%q", lab.out.String())
			}
			if n := lab.count(mCreate) + lab.count(mResume) + lab.count(mSend); n != 0 {
				t.Errorf("被拒绝的运行不该创建 / 续接智能体或发消息，却收到 %d 个请求", n)
			}
			lab.assertBridgesGone()
		})
	}
}

func TestRunMaxCheckOffKeepsTheOldBehaviorAndNeverAsksTheCatalog(t *testing.T) {
	lab := newMaxLab(t, nil)
	cfg := lab.strictCfg("claude-sonnet-5-5", MaxOff)
	cfg.MaxCheck, cfg.BackendURL = MaxCheckOff, ""
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if n := len(lab.rest.requests()); n != 0 {
		t.Errorf("off 不该访问公开目录，实际 %d 次", n)
	}
	// 旧写法：用户没写的参数就不写——后端按默认变体处理（这正是 strict 要防的情形，off 是用户明确选择的退路）。
	if got := createdModel(t, lab.runLab); !reflect.DeepEqual(got, map[string]any{"id": "claude-sonnet-5-5"}) {
		t.Errorf("off 时用户没写的参数不补：%v", got)
	}
	if !strings.Contains(lab.errb.String(), "没有核对 Max 状态（"+EnvMaxCheck+"=off）") {
		t.Errorf("off 时必须在诊断里说明没有核对：\n%s", lab.errb.String())
	}

	// 用户写全了参数，则原样发出。
	lab2 := newMaxLab(t, nil)
	cfg2 := lab2.strictCfg("claude-sonnet-5-5", MaxOff, mp("context", "300k", "reasoning_effort", "max")...)
	cfg2.MaxCheck = MaxCheckOff
	if code := lab2.runCfg(cfg2); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab2.errb.String())
	}
	want := map[string]any{"id": "claude-sonnet-5-5", "params": paramList("context", "300k", "reasoning_effort", "max")}
	if got := createdModel(t, lab2.runLab); !reflect.DeepEqual(got, want) {
		t.Errorf("off 时写全的参数原样发出：%v", got)
	}
	if n := len(lab2.rest.requests()); n != 0 {
		t.Errorf("off 不该访问公开目录，实际 %d 次", n)
	}
}

func TestRunMaxCheckCatalogProblemsFailTheRunBeforeAnythingIsCreated(t *testing.T) {
	echo := `{"message":"Invalid User API Key ` + testKey + `"}`
	cases := []struct {
		name     string
		handler  http.HandlerFunc
		close    bool
		prefix   string
		contains []string
	}{
		{"401（Key 无效，响应里还回显了 Key）", serveBody(401, echo), false, "ActionRequiredError: [unauthenticated] ", []string{"无法核对 Max 状态", "HTTP 401", "Invalid User API Key ***", EnvMaxCheck + "=off"}},
		{"403", serveBody(403, `{"message":"no"}`), false, "ActionRequiredError: [permission_denied] ", []string{"HTTP 403"}},
		{"404", serveBody(404, `{"message":"gone"}`), false, "NonRetriableError: [not_found] ", []string{"HTTP 404"}},
		{"429", serveBody(429, `{"message":"slow"}`), false, "RetriableError: [resource_exhausted] ", []string{"HTTP 429", "slow"}},
		{"500", serveBody(500, `oops`), false, "RetriableError: [unavailable] ", []string{"HTTP 500", "oops"}},
		{"200 但不是目录", serveBody(200, `not json`), false, "NonRetriableError: [internal] ", []string{"响应不是模型目录"}},
		{"连不上", serveBody(200, ``), true, "RetriableError: [unavailable] ", []string{"公开目录接口不可用", EnvMaxCheck + "=off"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newMaxLab(t, tc.handler)
			cfg := lab.strictCfg("claude-sonnet-5-5", MaxOff)
			if tc.close {
				lab.rest.Close()
			}
			if code := lab.runCfg(cfg); code != ExitFailure {
				t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
			}
			wantErrorLine(t, lab.errb.String(), tc.prefix, tc.contains...)
			if lab.out.String() != "" {
				t.Errorf("stdout 应为空：%q", lab.out.String())
			}
			if n := lab.count(mCreate) + lab.count(mResume) + lab.count(mSend); n != 0 {
				t.Errorf("核对失败时不该创建智能体或发消息，却收到 %d 个请求", n)
			}
			if all := lab.out.String() + lab.errb.String(); strings.Contains(all, testKey) {
				t.Errorf("输出里出现了 Key：\n%s", lab.errb.String())
			}
			lab.assertBridgesGone()
		})
	}
}

func TestRunMaxCheckBadBackendURLIsAUsageError(t *testing.T) {
	for _, base := range []string{"", "http://example.com", "https://user:pw@example.com", "https://example.com?x=1"} {
		lab := newMaxLab(t, nil)
		cfg := lab.strictCfg("claude-sonnet-5-5", MaxOff)
		cfg.BackendURL = base
		if code := lab.runCfg(cfg); code != ExitUsage {
			t.Fatalf("%q：退出码 = %d，想要 %d\n%s", base, code, ExitUsage, lab.errb.String())
		}
		wantErrorLine(t, lab.errb.String(), "NonRetriableError: [invalid_argument] ", EnvBackendURL)
		if strings.Contains(lab.errb.String(), "pw@") {
			t.Errorf("报错不该回显用户名密码：%s", lab.errb.String())
		}
		lab.assertNoBridgeStarted() // 地址不对在启动桥之前就拒绝
		if n := len(lab.rest.requests()); n != 0 {
			t.Errorf("%q：不该访问公开目录，实际 %d 次", base, n)
		}
	}
}

func TestRunMaxCheckModelMissingFromThePublicCatalogIsRefused(t *testing.T) {
	var doc struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(fixtureRaw(t), &doc); err != nil {
		t.Fatal(err)
	}
	var kept []map[string]any
	for _, m := range doc.Items {
		if m["id"] != "claude-sonnet-5-5" {
			kept = append(kept, m)
		}
	}
	if len(kept) != len(doc.Items)-1 {
		t.Fatalf("夹具里应恰有一个 claude-sonnet-5-5")
	}
	body, err := json.Marshal(map[string]any{"items": kept})
	if err != nil {
		t.Fatal(err)
	}
	lab := newMaxLab(t, serveBody(200, string(body)))
	if code := lab.runCfg(lab.strictCfg("claude-sonnet-5-5", MaxOff, mp("context", "300k")...)); code != ExitUsage {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitUsage, lab.errb.String())
	}
	wantErrorLine(t, lab.errb.String(), "NonRetriableError: [invalid_argument] ", `"claude-sonnet-5-5"`, "没有可核对的变体信息", EnvMaxCheck+"=off")
	if lab.count(mCreate)+lab.count(mSend) != 0 {
		t.Errorf("认不出就拒绝：不该创建智能体")
	}
	lab.assertBridgesGone()
}

// 公开目录与桥的启动是并行的：目录服务一直等到桥已经启动才回应——如果垫片是先等目录、再启动桥，
// 这里会等到超时（把总时限缩到 3 秒），运行以「无法核对 Max 状态」失败。
func TestRunMaxCheckAsksTheCatalogWhileTheBridgeIsStarting(t *testing.T) {
	old := restTimeout
	restTimeout = 3 * time.Second
	t.Cleanup(func() { restTimeout = old })

	var labPtr atomic.Pointer[maxLab]
	var sawBridge atomic.Bool
	handler := func(w http.ResponseWriter, r *http.Request) {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if l := labPtr.Load(); l != nil && l.first("start") != nil {
				sawBridge.Store(true)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		serveBody(200, string(fixtureRaw(t)))(w, r)
	}
	lab := newMaxLab(t, handler)
	labPtr.Store(lab)
	if code := lab.runCfg(lab.strictCfg("claude-sonnet-5-5", MaxOff, mp("context", "300k")...)); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if !sawBridge.Load() {
		t.Errorf("目录请求到达时桥应该已经（或正在）启动")
	}
	if n := len(lab.rest.requests()); n != 1 {
		t.Errorf("公开目录应只被问一次，实际 %d 次", n)
	}
}

func TestRunMaxCheckCancelWhileWaitingForTheCatalog(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	lab := newMaxLab(t, handler)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		// 桥已经回答完 ListModels、目录请求也到了，垫片正卡在等目录：这时取消。
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if lab.count(mListModels) >= 1 && len(lab.rest.requests()) >= 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	start := time.Now()
	if code := lab.runCtx(ctx, lab.strictCfg("claude-sonnet-5-5", MaxOff)); code != ExitCancelled {
		t.Fatalf("退出码 = %d，想要 %d（等目录时被取消不算失败）\n%s", code, ExitCancelled, lab.errb.String())
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("取消之后过了 %v 才返回", d)
	}
	if strings.Contains(lab.errb.String(), "无法核对") {
		t.Errorf("取消不该被报成核对失败：\n%s", lab.errb.String())
	}
	if lab.count(mCreate)+lab.count(mSend) != 0 || lab.out.String() != "" {
		t.Errorf("取消时不该创建智能体或有 stdout")
	}
	lab.assertBridgesGone()
}

func TestRunMaxCheckResumeResolvesTheSameWay(t *testing.T) {
	lab := newMaxLab(t, nil)
	if code := lab.runCfg(lab.strictCfg("claude-sonnet-5-5", MaxOff, mp("reasoning_effort", "max")...)); code != ExitOK {
		t.Fatalf("第一轮退出码 = %d\n%s", code, lab.errb.String())
	}
	agent := initSession(t, lab.out.String())

	lab.out, lab.errb = &syncBuf{}, &syncBuf{}
	cfg := lab.strictCfg("claude-sonnet-5-5", MaxOff, mp("reasoning_effort", "max")...)
	cfg.Resume = agent
	if code := lab.runCfg(cfg); code != ExitOK {
		t.Fatalf("续接退出码 = %d\n%s", code, lab.errb.String())
	}
	if n := len(lab.rest.requests()); n != 2 {
		t.Errorf("每次运行各问一次公开目录，实际 %d 次", n)
	}
	want := map[string]any{"id": "claude-sonnet-5-5", "params": paramList("context", "300k", "reasoning_effort", "max")}
	resume := lab.rpcBodies(mResume)
	if len(resume) != 1 {
		t.Fatalf("应有 1 次 ResumeAgent：%v", lab.methods())
	}
	if got, _ := dig(resume[0], "options", "model").(map[string]any); !reflect.DeepEqual(got, want) {
		t.Errorf("ResumeAgent 的 model = %v，想要 %v（续接也必须补全参数，SDK 不记这些）", got, want)
	}
}
