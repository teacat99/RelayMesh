package embedding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeStore 是 Persistence 的内存实现；预留 / 结算的语义与 store 包里的真实实现保持一致（store 另有自己的测试）。
type fakeStore struct {
	mu    sync.Mutex
	cfg   *Config
	cred  *Credential
	usage map[string]*UsageDay
}

func newFakeStore() *fakeStore { return &fakeStore{usage: map[string]*UsageDay{}} }

func (f *fakeStore) GetEmbeddingConfig(context.Context) (Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cfg == nil {
		return DefaultConfig(), nil
	}
	return *f.cfg, nil
}

func (f *fakeStore) UpdateEmbeddingConfig(_ context.Context, mutate func(Config) Config, validate func(Config) error) (Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur := DefaultConfig()
	if f.cfg != nil {
		cur = *f.cfg
	}
	next := mutate(cur).Normalize()
	if validate != nil {
		if err := validate(next); err != nil {
			return Config{}, err
		}
	}
	f.cfg = &next
	return next, nil
}

func (f *fakeStore) GetEmbeddingCredential(context.Context) (Credential, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cred == nil {
		return Credential{}, false, nil
	}
	return *f.cred, true, nil
}

func (f *fakeStore) PutEmbeddingCredential(_ context.Context, c Credential) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cred = &c
	return nil
}

func (f *fakeStore) DeleteEmbeddingCredential(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cred = nil
	return nil
}

func (f *fakeStore) ReserveEmbeddingTokens(_ context.Context, day string, estimate, cap int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.usage[day]
	if row == nil {
		row = &UsageDay{Day: day}
	}
	if cap > 0 && row.Tokens+estimate > cap {
		return false, nil
	}
	row.Requests++
	row.Tokens += estimate
	f.usage[day] = row
	return true, nil
}

func (f *fakeStore) SettleEmbeddingTokens(_ context.Context, day string, estimate, actual int64, failed bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.usage[day]
	if row == nil {
		row = &UsageDay{Day: day}
	}
	row.Tokens += actual - estimate
	if row.Tokens < 0 {
		row.Tokens = 0
	}
	if failed {
		row.Errors++
	}
	f.usage[day] = row
	return nil
}

func (f *fakeStore) EmbeddingUsageDays(_ context.Context, from, to string) ([]UsageDay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []UsageDay
	for d, r := range f.usage {
		if d >= from && d <= to {
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out, nil
}

func (f *fakeStore) EmbeddingUsageTotals(context.Context) (UsageTotals, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var t UsageTotals
	for _, r := range f.usage {
		t.Requests += r.Requests
		t.Tokens += r.Tokens
		t.Errors += r.Errors
	}
	return t, nil
}

// testClock 是可拨动的时钟。
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type svcEnv struct {
	svc   *Service
	store *fakeStore
	dir   string
	clock *testClock
}

func newSvc(t *testing.T) *svcEnv {
	t.Helper()
	fs := newFakeStore()
	clock := &testClock{t: time.Date(2026, 10, 26, 10, 0, 0, 0, time.Local)}
	dir := t.TempDir()
	return &svcEnv{
		svc:   NewService(Options{Persistence: fs, DataDir: dir, UserAgent: "RelayMesh/test", Now: clock.Now, TestInterval: 3 * time.Second}),
		store: fs, dir: dir, clock: clock,
	}
}

// point 让服务指向本地假服务（一次更新里同时打开允许内网，保证校验通过）。
func (e *svcEnv) point(t *testing.T, srvURL string, mutate ...func(*Update)) {
	t.Helper()
	base, allow, dims := srvURL+"/v1", true, 16
	u := Update{BaseURL: &base, AllowPrivate: &allow, Dimensions: &dims}
	for _, m := range mutate {
		m(&u)
	}
	if _, err := e.svc.UpdateConfig(context.Background(), u); err != nil {
		t.Fatalf("配置假服务地址失败: %v", err)
	}
}

func (e *svcEnv) keyFile() string { return filepath.Join(e.dir, "master.key") }

// tokenHandler 返回一个「每条输入固定回 tokensPerInput 个 token」的假服务处理器。
func tokenHandler(dims, tokensPerInput int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]item, 0, len(body.Input))
		for i := range body.Input {
			vec := make([]float32, dims)
			for j := range vec {
				vec[j] = 0.1
			}
			data = append(data, item{Index: i, Embedding: vec})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": data, "model": "fake", "usage": map[string]any{"total_tokens": tokensPerInput * len(body.Input)},
		})
	}
}

func TestServiceStatusDefaults(t *testing.T) {
	e := newSvc(t)
	v, err := e.svc.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v.Config != DefaultConfig() || v.Defaults != DefaultConfig() {
		t.Fatalf("从未配置时应是默认值: %+v", v.Config)
	}
	if v.Key.State != KeyNone || v.Key.HasKey || !v.Key.VaultAvailable || v.Key.Last4 != "" {
		t.Fatalf("没有密钥: %+v", v.Key)
	}
	if v.Guard.Mode != "strict" {
		t.Fatalf("默认应是严格模式: %+v", v.Guard)
	}
	if v.Usage.Today.Tokens != 0 || v.Usage.Totals != (UsageTotals{}) || v.Usage.Cap != 1_000_000 || v.Usage.Remaining == nil || *v.Usage.Remaining != 1_000_000 {
		t.Fatalf("用量应为零且剩余 = 上限: %+v", v.Usage)
	}
	if v.Limits != DefaultLimits() {
		t.Fatalf("范围应随响应给出")
	}
	if _, err := os.Stat(e.keyFile()); !os.IsNotExist(err) {
		t.Fatalf("只读状态不得创建主密钥文件")
	}
}

func TestServiceUpdateConfigPartialAndInvalid(t *testing.T) {
	e := newSvc(t)
	ctx := context.Background()
	model, batch := "text-embedding-v4", 5
	v, err := e.svc.UpdateConfig(ctx, Update{Model: &model, BatchSize: &batch})
	if err != nil {
		t.Fatal(err)
	}
	if v.Config.Model != model || v.Config.BatchSize != 5 || v.Config.BaseURL != DefaultBaseURL {
		t.Fatalf("部分更新: %+v", v.Config)
	}
	bad := "http://example.com/v1"
	if _, err := e.svc.UpdateConfig(ctx, Update{BaseURL: &bad}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("非法配置应被拒绝: %v", err)
	}
	got, _ := e.svc.Status(ctx)
	if got.Config.BaseURL != DefaultBaseURL || got.Config.Model != model {
		t.Fatalf("被拒绝的更新不得改动任何字段: %+v", got.Config)
	}
}

func TestServiceKeyLifecycle(t *testing.T) {
	e := newSvc(t)
	ctx := context.Background()
	v, err := e.svc.SetKey(ctx, "  "+canary+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if !v.Key.HasKey || v.Key.State != KeyOK || v.Key.Last4 != "fXYZ" || v.Key.BoundHost != "dashscope.aliyuncs.com:443" || v.Key.UpdatedAt == nil {
		t.Fatalf("保存后的状态: %+v", v.Key)
	}
	cred, ok, _ := e.store.GetEmbeddingCredential(ctx)
	if !ok || strings.Contains(cred.Sealed, canary) || strings.Contains(cred.Sealed, "CANARY") || !strings.HasPrefix(cred.Sealed, "v1:") {
		t.Fatalf("库里只能有密文: %+v", cred)
	}
	fi, err := os.Stat(e.keyFile())
	if err != nil {
		t.Fatalf("首次保存应创建主密钥文件: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("权限应为 0600: %v", fi.Mode().Perm())
	}

	// 替换：末四位变，仍然可用。
	v, err = e.svc.SetKey(ctx, "sk-another-0123456789-ABCD")
	if err != nil || v.Key.Last4 != "ABCD" || v.Key.State != KeyOK {
		t.Fatalf("替换: %+v %v", v.Key, err)
	}

	// 清除：回到 none；主密钥文件保留。
	v, err = e.svc.ClearKey(ctx)
	if err != nil || v.Key.HasKey || v.Key.State != KeyNone {
		t.Fatalf("清除: %+v %v", v.Key, err)
	}
	if _, ok, _ := e.store.GetEmbeddingCredential(ctx); ok {
		t.Fatalf("清除后库里不应再有密文")
	}
	if _, err := os.Stat(e.keyFile()); err != nil {
		t.Fatalf("清除密钥不应删除主密钥文件: %v", err)
	}
	// 重复清除不是错误。
	if _, err := e.svc.ClearKey(ctx); err != nil {
		t.Fatalf("重复清除: %v", err)
	}
}

func TestServiceShortKeyShowsNoLastFour(t *testing.T) {
	e := newSvc(t)
	v, err := e.svc.SetKey(context.Background(), "short-key-12")
	if err != nil {
		t.Fatal(err)
	}
	if !v.Key.HasKey || v.Key.Last4 != "" {
		t.Fatalf("太短的密钥不应露出任何字符: %+v", v.Key)
	}
}

func TestServiceSetKeyRejectsBadInputWithoutSideEffects(t *testing.T) {
	e := newSvc(t)
	ctx := context.Background()
	for _, bad := range []string{"", "   ", "short", "has space inside key 123", "中文密钥中文密钥中文密钥", strings.Repeat("k", 600)} {
		if _, err := e.svc.SetKey(ctx, bad); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("%q 应被拒绝: %v", bad, err)
		}
	}
	if _, ok, _ := e.store.GetEmbeddingCredential(ctx); ok {
		t.Fatalf("被拒绝的密钥不得入库")
	}
	if _, err := os.Stat(e.keyFile()); !os.IsNotExist(err) {
		t.Fatalf("S1：被拒绝的保存不得创建主密钥文件")
	}
	// 服务地址本身非法（比如库里存了坏数据）时，保存密钥给出明确提示。
	f := newFakeStore()
	broken := DefaultConfig()
	broken.BaseURL = "ftp://nowhere"
	f.cfg = &broken
	svc := NewService(Options{Persistence: f, DataDir: t.TempDir()})
	if _, err := svc.SetKey(ctx, canary); !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "服务地址") {
		t.Fatalf("服务地址非法时应提示先改地址: %v", err)
	}
}

func TestServiceVaultUnavailable(t *testing.T) {
	svc := NewService(Options{Persistence: newFakeStore(), DataDir: ""})
	if _, err := svc.SetKey(context.Background(), canary); !errors.Is(err, ErrVaultUnavailable) {
		t.Fatalf("没有数据目录应拒绝保存: %v", err)
	}
	v, _ := svc.Status(context.Background())
	if v.Key.VaultAvailable {
		t.Fatalf("状态应反映保管库不可用")
	}
	res, err := svc.Test(context.Background(), nil)
	if err != nil || res.OK || res.Kind != "vault_unavailable" {
		t.Fatalf("测试连接应提示保管库不可用: %+v %v", res, err)
	}
}

// S3：密钥只发往它绑定的主机。
func TestServiceKeyIsBoundToHost(t *testing.T) {
	srvA, hitsA, _ := fakeEmbedServer(t, 16, nil)
	srvB, hitsB, _ := fakeEmbedServer(t, 16, nil)
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srvA.URL)
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}

	// 改成另一台服务（不同端口 = 不同主机标识）。
	e.point(t, srvB.URL)
	v, _ := e.svc.Status(ctx)
	if v.Key.State != KeyHostMismatch || !v.Key.HasKey {
		t.Fatalf("换了主机应是 host_mismatch: %+v", v.Key)
	}
	res, err := e.svc.Test(ctx, nil)
	if err != nil || res.OK || res.Kind != "host_mismatch" {
		t.Fatalf("测试应被绑定拦下: %+v %v", res, err)
	}
	if !strings.Contains(res.Message, "重新粘贴") {
		t.Fatalf("提示应告诉用户重新粘贴: %s", res.Message)
	}
	if _, err := e.svc.Embed(ctx, []string{"x"}); !errors.Is(err, ErrKeyNotReady) {
		t.Fatalf("Embed 也必须拒绝: %v", err)
	}
	if hitsA.Load() != 0 || hitsB.Load() != 0 {
		t.Fatalf("密钥不得发给任何服务: A=%d B=%d", hitsA.Load(), hitsB.Load())
	}

	// 改回原主机：密钥自动恢复可用（密文没动过）。
	e.point(t, srvA.URL)
	if v, _ := e.svc.Status(ctx); v.Key.State != KeyOK {
		t.Fatalf("改回后应恢复: %+v", v.Key)
	}

	// 同主机换路径不算换主机。
	path := srvA.URL + "/another/prefix"
	if _, err := e.svc.UpdateConfig(ctx, Update{BaseURL: &path}); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.svc.Status(ctx); v.Key.State != KeyOK {
		t.Fatalf("换路径应仍可用: %+v", v.Key)
	}
}

// 「把地址改成别人的服务再点测试」的攻击：用草稿指向另一台服务，密钥同样送不出去。
func TestServiceDraftPointingElsewhereCannotExfiltrateKey(t *testing.T) {
	srvA, _, _ := fakeEmbedServer(t, 16, nil)
	evil, evilHits, _ := fakeEmbedServer(t, 16, nil)
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srvA.URL)
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	evilURL := evil.URL + "/v1"
	res, err := e.svc.Test(ctx, &Update{BaseURL: &evilURL})
	if err != nil || res.OK || res.Kind != "host_mismatch" {
		t.Fatalf("草稿指向别的主机应被绑定拦下: %+v %v", res, err)
	}
	if evilHits.Load() != 0 {
		t.Fatalf("对方服务不应收到任何请求（更不能收到密钥）")
	}
}

func TestServiceUnreadableKeyStates(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 16, nil)
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srv.URL)
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}

	// 主密钥文件丢了（只恢复了数据库）。
	original, _ := os.ReadFile(e.keyFile())
	if err := os.Remove(e.keyFile()); err != nil {
		t.Fatal(err)
	}
	v, _ := e.svc.Status(ctx)
	if v.Key.State != KeyUnreadable || v.Key.Reason != "no_master_key" || !v.Key.HasKey {
		t.Fatalf("缺文件: %+v", v.Key)
	}
	if _, err := os.Stat(e.keyFile()); !os.IsNotExist(err) {
		t.Fatalf("K2：读状态不得把丢失的主密钥文件悄悄补上")
	}
	res, _ := e.svc.Test(ctx, nil)
	if res.OK || res.Kind != "unreadable" || !strings.Contains(res.Message, "主密钥文件不存在") {
		t.Fatalf("测试应提示主密钥文件不存在: %+v", res)
	}

	// 主密钥文件被写坏。
	if err := os.WriteFile(e.keyFile(), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, _ = e.svc.Status(ctx)
	if v.Key.State != KeyUnreadable || v.Key.Reason != "bad_master_key" {
		t.Fatalf("写坏: %+v", v.Key)
	}
	if got, _ := os.ReadFile(e.keyFile()); string(got) != "garbage" {
		t.Fatalf("不得覆盖无效的主密钥文件")
	}

	// 换成另一把有效的主密钥：打不开。
	other := t.TempDir()
	if _, err := NewVault(other).Seal("x-another-key-123456", "h:443"); err != nil {
		t.Fatal(err)
	}
	foreign, _ := os.ReadFile(filepath.Join(other, "master.key"))
	if err := os.WriteFile(e.keyFile(), foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	if v, _ = e.svc.Status(ctx); v.Key.State != KeyUnreadable || v.Key.Reason != "cannot_open" {
		t.Fatalf("换主密钥: %+v", v.Key)
	}

	// 恢复原文件：恢复可用。
	if err := os.WriteFile(e.keyFile(), original, 0o600); err != nil {
		t.Fatal(err)
	}
	if v, _ = e.svc.Status(ctx); v.Key.State != KeyOK {
		t.Fatalf("恢复后应可用: %+v", v.Key)
	}
	if hits.Load() != 0 {
		t.Fatalf("整个过程没有任何外呼")
	}
	// 重新粘贴即可修复（此时主密钥文件被无效内容占着：必须先处理文件，不会被悄悄覆盖——上面已验证）。
}

func TestServiceTestConnectionSuccess(t *testing.T) {
	srv, hits, last := fakeEmbedServer(t, 16, nil)
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srv.URL)
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.Test(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Kind != "ok" || res.Dimensions != 16 || res.Tokens != 3 || res.Model != "fake-model" || res.HTTPStatus != 200 || res.Warning != "" {
		t.Fatalf("结果: %+v", res)
	}
	if !strings.Contains(res.Message, "连接成功") || !strings.Contains(res.Message, "16 维") {
		t.Fatalf("提示: %s", res.Message)
	}
	if hits.Load() != 1 {
		t.Fatalf("应恰好一次外呼: %d", hits.Load())
	}
	got := last.Load().(captured)
	in, _ := got.body["input"].([]any)
	if len(in) != 1 || in[0] != TestSentence {
		t.Fatalf("测试只能发那句固定英文，实际 %v", in)
	}
	if got.auth != "Bearer "+canary || got.ua != "RelayMesh/test" {
		t.Fatalf("请求头: %+v", got)
	}
	u, _ := e.svc.Status(ctx)
	if u.Usage.Today.Requests != 1 || u.Usage.Today.Tokens != 3 || u.Usage.Today.Errors != 0 || u.Usage.Totals.Requests != 1 {
		t.Fatalf("用量应记一笔且 token 以服务报告的为准: %+v", u.Usage)
	}
}

func TestServiceTestConnectionWarnsOnDimensionMismatch(t *testing.T) {
	srv, _, _ := fakeEmbedServer(t, 16, nil)
	e := newSvc(t)
	e.point(t, srv.URL, func(u *Update) { d := 32; u.Dimensions = &d })
	if _, err := e.svc.SetKey(context.Background(), canary); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.Test(context.Background(), nil)
	if err != nil || !res.OK {
		t.Fatalf("维度不符不影响连通: %+v %v", res, err)
	}
	if !strings.Contains(res.Warning, "16 维") || !strings.Contains(res.Warning, "32 维") {
		t.Fatalf("应给出维度警告: %q", res.Warning)
	}
}

func TestServiceTestConnectionFailureIsRecordedAndRefunded(t *testing.T) {
	srv, _, _ := fakeEmbedServer(t, 16, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: ` + canary + `"}}`))
	})
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srv.URL)
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.Test(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Kind != "auth" || res.HTTPStatus != 401 {
		t.Fatalf("结果: %+v", res)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), canary) || strings.Contains(string(raw), "CANARY") {
		t.Fatalf("结果里不得含密钥（服务回显了它）: %s", raw)
	}
	u, _ := e.svc.Status(ctx)
	if u.Usage.Today.Requests != 1 || u.Usage.Today.Errors != 1 || u.Usage.Today.Tokens != 0 {
		t.Fatalf("失败也记一次外呼与一次失败，预留的 token 要退回: %+v", u.Usage.Today)
	}
}

func TestServiceTestThrottle(t *testing.T) {
	release := make(chan struct{})
	var blockNext atomic.Bool
	srv, hits, _ := fakeEmbedServer(t, 16, func(w http.ResponseWriter, r *http.Request) {
		if blockNext.Load() {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		tokenHandler(16, 1)(w, r)
	})
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srv.URL)
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	if res, err := e.svc.Test(ctx, nil); err != nil || !res.OK {
		t.Fatalf("第一次: %+v %v", res, err)
	}
	if _, err := e.svc.Test(ctx, nil); !errors.Is(err, ErrThrottled) {
		t.Fatalf("紧接着的第二次应被节流: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("被节流的测试不得外呼: %d", hits.Load())
	}
	e.clock.Advance(3 * time.Second)
	if res, err := e.svc.Test(ctx, nil); err != nil || !res.OK {
		t.Fatalf("过了间隔应放行: %+v %v", res, err)
	}

	// 上一次还没结束时，即使时钟走过了间隔，也不允许并发再测。
	e.clock.Advance(10 * time.Second)
	blockNext.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = e.svc.Test(ctx, nil)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for hits.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	e.clock.Advance(10 * time.Second)
	if _, err := e.svc.Test(ctx, nil); !errors.Is(err, ErrThrottled) {
		t.Fatalf("上一次未结束时应被拒绝: %v", err)
	}
	close(release)
	<-done
}

func TestServiceTestRejectsInvalidDraftWithoutSideEffects(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 16, nil)
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srv.URL)
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	badModel := "has space"
	if _, err := e.svc.Test(ctx, &Update{Model: &badModel}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("非法草稿: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("非法草稿不得外呼")
	}
	// 非法草稿不占用节流名额：紧接着的合法测试照常放行。
	if res, err := e.svc.Test(ctx, nil); err != nil || !res.OK {
		t.Fatalf("合法测试应放行: %+v %v", res, err)
	}
}

func TestServiceTestDraftOverlaysWithoutSaving(t *testing.T) {
	srv, _, last := fakeEmbedServer(t, 16, nil)
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srv.URL)
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	model := "draft-model-v9"
	if res, err := e.svc.Test(ctx, &Update{Model: &model}); err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	if got := last.Load().(captured).body["model"]; got != model {
		t.Fatalf("测试应使用草稿里的模型: %v", got)
	}
	if v, _ := e.svc.Status(ctx); v.Config.Model != DefaultModel {
		t.Fatalf("草稿不得被保存: %s", v.Config.Model)
	}
}

func TestServiceNoKeyTestDoesNotCallOut(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 16, nil)
	e := newSvc(t)
	e.point(t, srv.URL)
	res, err := e.svc.Test(context.Background(), nil)
	if err != nil || res.OK || res.Kind != "no_key" {
		t.Fatalf("没有密钥: %+v %v", res, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("没有密钥不得外呼")
	}
}

// 测试连接不受每日上限拦截，但计入用量。
func TestServiceTestBypassesDailyCapButIsCounted(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 16, nil)
	e := newSvc(t)
	ctx := context.Background()
	capv := int64(1000)
	e.point(t, srv.URL, func(u *Update) { u.DailyTokenCap = &capv })
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	day := e.clock.Now().Format("2006-01-02")
	if ok, _ := e.store.ReserveEmbeddingTokens(ctx, day, 1000, 0); !ok {
		t.Fatal("预置用量失败")
	}
	res, err := e.svc.Test(ctx, nil)
	if err != nil || !res.OK || hits.Load() != 1 {
		t.Fatalf("预算用尽时测试连接仍应能做: %+v %v hits=%d", res, err, hits.Load())
	}
	if u, _ := e.svc.Status(ctx); u.Usage.Today.Tokens != 1003 || u.Usage.Remaining == nil || *u.Usage.Remaining != 0 {
		t.Fatalf("测试计入用量，剩余不为负: %+v", u.Usage)
	}
}

// S5：预算先查后发；单线程用尽之后不再外呼，换天恢复。
func TestServiceEmbedBudget(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 16, tokenHandler(16, 100))
	e := newSvc(t)
	ctx := context.Background()
	capv, batch := int64(1000), 4
	e.point(t, srv.URL, func(u *Update) { u.DailyTokenCap = &capv; u.BatchSize = &batch })
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	input := []string{strings.Repeat("字", 100)} // 估计 100，服务也报 100
	for i := 0; i < 10; i++ {
		if _, err := e.svc.Embed(ctx, input); err != nil {
			t.Fatalf("第 %d 次应在预算内: %v", i+1, err)
		}
	}
	if _, err := e.svc.Embed(ctx, input); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("第 11 次应超预算: %v", err)
	}
	if hits.Load() != 10 {
		t.Fatalf("超预算的调用不得外呼: %d", hits.Load())
	}
	u, _ := e.svc.Status(ctx)
	if u.Usage.Today.Tokens != 1000 || u.Usage.Today.Requests != 10 || u.Usage.Today.Errors != 0 {
		t.Fatalf("用量: %+v", u.Usage.Today)
	}
	if u.Usage.Remaining == nil || *u.Usage.Remaining != 0 {
		t.Fatalf("剩余应为 0: %+v", u.Usage.Remaining)
	}
	// 换到第二天，预算恢复。
	e.clock.Advance(24 * time.Hour)
	if _, err := e.svc.Embed(ctx, input); err != nil {
		t.Fatalf("第二天应恢复: %v", err)
	}
	// 上限改成不限（0）后不再拦截。
	zero := int64(0)
	if _, err := e.svc.UpdateConfig(ctx, Update{DailyTokenCap: &zero}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 15; i++ {
		if _, err := e.svc.Embed(ctx, input); err != nil {
			t.Fatalf("不限时不应拦截: %v", err)
		}
	}
	if v, _ := e.svc.Status(ctx); v.Usage.Remaining != nil {
		t.Fatalf("不限时 remaining 应为 null")
	}
}

// 并发提交不超卖：预算够 10 次，30 个并发里恰好 10 个放行。
func TestServiceEmbedBudgetDoesNotOversellUnderConcurrency(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 16, tokenHandler(16, 100))
	e := newSvc(t)
	ctx := context.Background()
	capv := int64(1000)
	e.point(t, srv.URL, func(u *Update) { u.DailyTokenCap = &capv })
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	input := []string{strings.Repeat("字", 100)}
	var okN, overN atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.svc.Embed(ctx, input)
			switch {
			case err == nil:
				okN.Add(1)
			case errors.Is(err, ErrBudgetExceeded):
				overN.Add(1)
			default:
				t.Errorf("意外错误: %v", err)
			}
		}()
	}
	wg.Wait()
	if okN.Load() != 10 || overN.Load() != 20 || hits.Load() != 10 {
		t.Fatalf("放行 %d / 拦截 %d / 外呼 %d，应为 10 / 20 / 10", okN.Load(), overN.Load(), hits.Load())
	}
	if u, _ := e.svc.Status(ctx); u.Usage.Today.Tokens != 1000 {
		t.Fatalf("总用量应恰为上限: %+v", u.Usage.Today)
	}
}

func TestServiceEmbedFailureRefundsReservation(t *testing.T) {
	srv, _, _ := fakeEmbedServer(t, 16, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srv.URL)
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Embed(ctx, []string{"hello"})
	var ce *CallError
	if !errors.As(err, &ce) || ce.Kind != KindServer {
		t.Fatalf("%v", err)
	}
	if u, _ := e.svc.Status(ctx); u.Usage.Today.Tokens != 0 || u.Usage.Today.Requests != 1 || u.Usage.Today.Errors != 1 {
		t.Fatalf("失败应退回预留并记一次失败: %+v", u.Usage.Today)
	}
}

func TestServiceEmbedBatchAndDimensionChecks(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 16, tokenHandler(16, 5))
	e := newSvc(t)
	ctx := context.Background()
	batch := 2
	e.point(t, srv.URL, func(u *Update) { u.BatchSize = &batch })
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	var ce *CallError
	if _, err := e.svc.Embed(ctx, []string{"a", "b", "c"}); !errors.As(err, &ce) || ce.Kind != KindBadRequest {
		t.Fatalf("超过批大小: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("超批不得外呼")
	}
	if u, _ := e.svc.Status(ctx); u.Usage.Today.Requests != 0 {
		t.Fatalf("没有外呼就不记次数: %+v", u.Usage.Today)
	}

	// 服务返回的维度与配置不符：丢弃结果，但 token 已经花了，要记账。
	dims := 32
	if _, err := e.svc.UpdateConfig(ctx, Update{Dimensions: &dims}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Embed(ctx, []string{"a"}); !errors.As(err, &ce) || ce.Kind != KindBadResponse || !strings.Contains(ce.Message, "16 维") {
		t.Fatalf("维度不符: %v", err)
	}
	if u, _ := e.svc.Status(ctx); u.Usage.Today.Tokens != 5 {
		t.Fatalf("已发生的消耗要记账: %+v", u.Usage.Today)
	}

	// 维度配置为 0（服务默认）时不检查。
	zero := 0
	if _, err := e.svc.UpdateConfig(ctx, Update{Dimensions: &zero}); err != nil {
		t.Fatal(err)
	}
	if res, err := e.svc.Embed(ctx, []string{"a", "b"}); err != nil || len(res.Vectors) != 2 {
		t.Fatalf("%v", err)
	}
}

func TestServiceUsageHistory(t *testing.T) {
	e := newSvc(t)
	ctx := context.Background()
	for i, tokens := range []int64{10, 20, 30} {
		day := e.clock.Now().AddDate(0, 0, -i).Format("2006-01-02")
		if ok, _ := e.store.ReserveEmbeddingTokens(ctx, day, tokens, 0); !ok {
			t.Fatal("预置失败")
		}
	}
	days, err := e.svc.Usage(ctx, 14)
	if err != nil || len(days) != 3 || days[0].Tokens != 30 || days[2].Tokens != 10 {
		t.Fatalf("按日期升序: %+v %v", days, err)
	}
	if days, _ := e.svc.Usage(ctx, 2); len(days) != 2 {
		t.Fatalf("只取最近 2 天: %+v", days)
	}
	if days, _ := e.svc.Usage(ctx, 0); len(days) != 1 {
		t.Fatalf("天数下限为 1: %+v", days)
	}
	if v, _ := e.svc.Status(ctx); v.Usage.Totals.Tokens != 60 || v.Usage.Today.Tokens != 10 {
		t.Fatalf("累计与今日: %+v", v.Usage)
	}
}

// S1：没人点「测试连接」就是零外呼、零后台协程、不碰主密钥文件。
func TestServiceOffMeansNoOutcallsNoGoroutinesNoKeyFile(t *testing.T) {
	srv, hits, _ := fakeEmbedServer(t, 16, nil)
	runtime.GC()
	before := runtime.NumGoroutine()

	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srv.URL)
	_, _ = e.svc.Status(ctx)
	_, _ = e.svc.Usage(ctx, 14)
	model := "m1"
	_, _ = e.svc.UpdateConfig(ctx, Update{Model: &model})
	if _, err := os.Stat(e.keyFile()); !os.IsNotExist(err) {
		t.Fatalf("还没保存密钥，不应有主密钥文件")
	}
	if _, err := e.svc.SetKey(ctx, canary); err != nil {
		t.Fatal(err)
	}
	_, _ = e.svc.ClearKey(ctx)
	_, _ = e.svc.Status(ctx)

	if hits.Load() != 0 {
		t.Fatalf("没有测试 / 嵌入调用就不应有任何外呼，实际 %d", hits.Load())
	}
	runtime.GC()
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("服务不得启动后台协程：%d → %d", before, after)
	}
}

// S2：把一把「金丝雀密钥」走完 保存 → 测试成功 / 失败（服务回显密钥）→ 替换 → 清除，
// 所有对外的视图、结果、日志里都不得出现它的明文或转义形式。
func TestServiceNeverLeaksKey(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	failing := atomic.Bool{}
	srv, _, _ := fakeEmbedServer(t, 16, func(w http.ResponseWriter, r *http.Request) {
		if failing.Load() {
			w.WriteHeader(401)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "bad key " + canary + " / " + url.QueryEscape(canary)}})
			return
		}
		tokenHandler(16, 1)(w, r)
	})
	e := newSvc(t)
	ctx := context.Background()
	e.point(t, srv.URL)

	var seen []string
	record := func(label string, v any) {
		b, _ := json.Marshal(v)
		seen = append(seen, label+": "+string(b))
	}
	v, err := e.svc.SetKey(ctx, canary)
	if err != nil {
		t.Fatal(err)
	}
	record("SetKey", v)
	res, _ := e.svc.Test(ctx, nil)
	record("Test ok", res)
	e.clock.Advance(10 * time.Second)
	failing.Store(true)
	res, _ = e.svc.Test(ctx, nil)
	record("Test failing", res)
	v, _ = e.svc.SetKey(ctx, canary+"-v2")
	record("SetKey v2", v)
	v, _ = e.svc.Status(ctx)
	record("Status", v)
	if _, err := e.svc.SetKey(ctx, "bad key with spaces"); err == nil {
		t.Fatal("应被拒绝")
	} else {
		seen = append(seen, "err: "+err.Error())
	}
	v, _ = e.svc.ClearKey(ctx)
	record("ClearKey", v)
	days, _ := e.svc.Usage(ctx, 7)
	record("Usage", days)

	forbidden := []string{canary, "CANARY", url.QueryEscape(canary)}
	for _, line := range seen {
		for _, f := range forbidden {
			if strings.Contains(line, f) {
				t.Fatalf("对外输出里出现了密钥（%q）：%s", f, line)
			}
		}
	}
	for _, f := range forbidden {
		if strings.Contains(logs.String(), f) {
			t.Fatalf("日志里出现了密钥（%q）：%s", f, logs.String())
		}
	}
	// 配置里也不该有（它本来就不存密钥）。
	cfg, _ := e.store.GetEmbeddingConfig(ctx)
	raw, _ := json.Marshal(cfg)
	if strings.Contains(string(raw), "CANARY") {
		t.Fatalf("配置里出现了密钥")
	}
}

func TestNewServiceDefaults(t *testing.T) {
	s := NewService(Options{Persistence: newFakeStore()})
	if s.now == nil || s.testEvery != defaultTestInterval || s.vault.Available() {
		t.Fatalf("默认参数不对: %+v", s)
	}
}
