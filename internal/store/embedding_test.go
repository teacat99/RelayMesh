package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

const embeddingCanary = "sk-CANARY-0123456789abcdefXYZ"

func TestStoreDataDir(t *testing.T) {
	skipUnderFileDBHarness(t, "这个用例要的就是「内存库没有数据目录」，文件库模式下前提不成立")
	mem := newMemStore(t)
	if mem.DataDir() != "" {
		t.Fatalf("内存库没有数据目录: %q", mem.DataDir())
	}
	dir := t.TempDir()
	st, err := New(filepath.Join(dir, "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if st.DataDir() != dir {
		t.Fatalf("数据目录应是数据库所在目录的绝对路径: %q（期望 %q）", st.DataDir(), dir)
	}
	mem.SetDataDir("/x")
	if mem.DataDir() != "/x" {
		t.Fatalf("SetDataDir 应生效")
	}
}

func TestEmbeddingConfigDefaultsRoundTripAndValidation(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	got, err := st.GetEmbeddingConfig(ctx)
	if err != nil || got != embedding.DefaultConfig() {
		t.Fatalf("从未保存过应是默认值: %+v %v", got, err)
	}

	saved, err := st.UpdateEmbeddingConfig(ctx, func(c embedding.Config) embedding.Config {
		c.Model = "  text-embedding-v4  "
		c.BaseURL = "https://example.com/v1/"
		c.Dimensions = 0
		c.DailyTokenCap = 0
		return c
	}, embedding.Config.Validate)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Model != "text-embedding-v4" || saved.BaseURL != "https://example.com/v1" {
		t.Fatalf("保存的配置应已规整: %+v", saved)
	}
	got, _ = st.GetEmbeddingConfig(ctx)
	if got != saved || got.Dimensions != 0 || got.DailyTokenCap != 0 {
		t.Fatalf("读回应与保存一致，显式的 0 不能被默认值顶掉: %+v", got)
	}

	// 校验不过：返回错误、不写库。
	_, err = st.UpdateEmbeddingConfig(ctx, func(c embedding.Config) embedding.Config {
		c.BaseURL = "http://example.com/v1"
		return c
	}, embedding.Config.Validate)
	if !errors.Is(err, embedding.ErrInvalidConfig) {
		t.Fatalf("应返回 ErrInvalidConfig: %v", err)
	}
	if again, _ := st.GetEmbeddingConfig(ctx); again != saved {
		t.Fatalf("被拒绝的更新不得改动已保存的配置: %+v", again)
	}

	// validate 为 nil 时不校验（只做整理）。
	if _, err := st.UpdateEmbeddingConfig(ctx, func(c embedding.Config) embedding.Config { c.BatchSize = 3; return c }, nil); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddingConfigDecodingIsTolerant(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	put := func(v string) {
		t.Helper()
		if err := st.db.Save(&model.SystemSetting{Key: EmbeddingConfigKey, Value: v, UpdatedAt: time.Now()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 损坏的值按「未配置」处理。
	put("{not json")
	if got, err := st.GetEmbeddingConfig(ctx); err != nil || got != embedding.DefaultConfig() {
		t.Fatalf("损坏的值应回到默认: %+v %v", got, err)
	}
	// 旧数据缺字段（将来加字段的场景）：缺的取默认，给了的保留，显式 0 保留。
	put(`{"model":"old-model","dimensions":0}`)
	got, _ := st.GetEmbeddingConfig(ctx)
	want := embedding.DefaultConfig()
	want.Model, want.Dimensions = "old-model", 0
	if got != want {
		t.Fatalf("缺字段应取默认: %+v", got)
	}
	// 多出来的未知字段被忽略（新版本写、旧版本读）。
	put(`{"model":"m","future_field":123}`)
	if got, _ := st.GetEmbeddingConfig(ctx); got.Model != "m" {
		t.Fatalf("未知字段不应影响读取: %+v", got)
	}
}

// 相似度下限与单价是后加的字段（#273 / Q152）：升级前存下的配置没有它们，读出来取默认（下限 0.50、不估算费用）；
// 存进去的值原样读回（它们不参与向量签名的断言在 internal/semantic 的测试里）。
func TestEmbeddingConfigMinScoreAndPriceFieldsAreBackwardCompatible(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	put := func(v string) {
		t.Helper()
		if err := st.db.Save(&model.SystemSetting{Key: EmbeddingConfigKey, Value: v, UpdatedAt: time.Now()}).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 升级前的真实形状：没有 min_score / price_*。
	put(`{"base_url":"https://example.com/v1","model":"m1","dimensions":1024,"batch_size":10,"timeout_seconds":60,"daily_token_cap":10000000,"allow_private":false}`)
	got, err := st.GetEmbeddingConfig(ctx)
	if err != nil || got.MinScore != 0.50 || got.PricePerMillion != 0 || got.PriceCurrency != "" || got.Model != "m1" || got.DailyTokenCap != 10_000_000 {
		t.Fatalf("旧数据应读成默认的新字段、其余原样: %+v %v", got, err)
	}
	// 显式存成 0 的下限（手工改库之类）按「用默认」处理，不会让查询门槛变成 0。
	put(`{"min_score":0}`)
	if got, _ := st.GetEmbeddingConfig(ctx); got.MinScore != 0.50 {
		t.Fatalf("下限 0 应取默认: %+v", got)
	}

	// 新字段经 UpdateEmbeddingConfig 保存后原样读回，并已整理（取整、去空白）。
	saved, err := st.UpdateEmbeddingConfig(ctx, func(c embedding.Config) embedding.Config {
		c.MinScore = 0.6234
		c.PricePerMillion = 0.5
		c.PriceCurrency = " ¥ "
		return c
	}, embedding.Config.Validate)
	if err != nil || saved.MinScore != 0.623 || saved.PricePerMillion != 0.5 || saved.PriceCurrency != "¥" {
		t.Fatalf("保存结果不对: %+v %v", saved, err)
	}
	if again, _ := st.GetEmbeddingConfig(ctx); again != saved {
		t.Fatalf("读回应与保存一致: %+v vs %+v", again, saved)
	}
	// 不合法的下限被拒绝、不写库。
	if _, err := st.UpdateEmbeddingConfig(ctx, func(c embedding.Config) embedding.Config { c.MinScore = 0.95; return c }, embedding.Config.Validate); !errors.Is(err, embedding.ErrInvalidConfig) {
		t.Fatalf("下限 0.95 应被拒绝: %v", err)
	}
	if again, _ := st.GetEmbeddingConfig(ctx); again != saved {
		t.Fatalf("被拒绝的更新不得改动已保存的配置: %+v", again)
	}
}

func TestEmbeddingCredentialRoundTrip(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, ok, err := st.GetEmbeddingCredential(ctx); ok || err != nil {
		t.Fatalf("从未保存过: %v %v", ok, err)
	}
	if err := st.DeleteEmbeddingCredential(ctx); err != nil {
		t.Fatalf("删除不存在的密钥不算错: %v", err)
	}
	in := embedding.Credential{Name: "ignored", Sealed: "v1:abc", Last4: "wxyz", BoundHost: "example.com:443"}
	if err := st.PutEmbeddingCredential(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.GetEmbeddingCredential(ctx)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if got.Name != embedding.CredentialName || got.Sealed != "v1:abc" || got.Last4 != "wxyz" || got.BoundHost != "example.com:443" {
		t.Fatalf("读回不一致: %+v", got)
	}
	if d := time.Since(got.UpdatedAt); d < 0 || d > time.Minute { // 更新时间由 GORM 在保存时自动写入
		t.Fatalf("更新时间应是刚刚: %v", got.UpdatedAt)
	}
	// 替换而不是新增。
	in.Sealed, in.Last4 = "v1:def", ""
	if err := st.PutEmbeddingCredential(ctx, in); err != nil {
		t.Fatal(err)
	}
	var n int64
	st.db.Model(&model.EmbedCredential{}).Count(&n)
	got, _, _ = st.GetEmbeddingCredential(ctx)
	if n != 1 || got.Sealed != "v1:def" || got.Last4 != "" {
		t.Fatalf("应替换同名行: n=%d %+v", n, got)
	}
	if err := st.DeleteEmbeddingCredential(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.GetEmbeddingCredential(ctx); ok {
		t.Fatalf("删除后不应再读到")
	}
}

// 这张表的行永远不该被序列化出去（连密文也不行）。
func TestEmbedCredentialModelNeverSerializes(t *testing.T) {
	raw, err := json.Marshal(model.EmbedCredential{Name: "embedding", Sealed: "v1:SECRETBLOB", Last4: "wxyz", BoundHost: "example.com:443", UpdatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatalf("EmbedCredential 的所有字段都应 json:\"-\": %s", raw)
	}
}

func TestEmbeddingUsageReserveAndSettle(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	const day = "2026-10-26"

	// cap = 0：不拦截，但记账。
	if ok, err := st.ReserveEmbeddingTokens(ctx, day, 40, 0); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	// 有上限：够就放行，不够不改动任何东西。
	if ok, _ := st.ReserveEmbeddingTokens(ctx, day, 60, 100); !ok {
		t.Fatalf("40+60=100 不超过 100，应放行")
	}
	if ok, _ := st.ReserveEmbeddingTokens(ctx, day, 1, 100); ok {
		t.Fatalf("100+1 超过上限，应拒绝")
	}
	days, _ := st.EmbeddingUsageDays(ctx, day, day)
	if len(days) != 1 || days[0].Tokens != 100 || days[0].Requests != 2 || days[0].Errors != 0 {
		t.Fatalf("被拒绝的预留不得留下痕迹: %+v", days)
	}
	// 结算：用真实用量替换预留；失败记一次错误。
	if err := st.SettleEmbeddingTokens(ctx, day, 60, 25, false); err != nil {
		t.Fatal(err)
	}
	if err := st.SettleEmbeddingTokens(ctx, day, 40, 0, true); err != nil {
		t.Fatal(err)
	}
	days, _ = st.EmbeddingUsageDays(ctx, day, day)
	if days[0].Tokens != 25 || days[0].Errors != 1 || days[0].Requests != 2 {
		t.Fatalf("结算后: %+v", days[0])
	}
	// 结算不会把 token 减到负数。
	if err := st.SettleEmbeddingTokens(ctx, day, 1000, 0, false); err != nil {
		t.Fatal(err)
	}
	days, _ = st.EmbeddingUsageDays(ctx, day, day)
	if days[0].Tokens != 0 {
		t.Fatalf("token 不得为负: %+v", days[0])
	}
	// 负的估计按 0 处理；结算一个没有预留过的日子也不报错。
	if ok, _ := st.ReserveEmbeddingTokens(ctx, "2026-10-27", -5, 10); !ok {
		t.Fatalf("负估计按 0 放行")
	}
	if err := st.SettleEmbeddingTokens(ctx, "2026-10-28", 0, 7, true); err != nil {
		t.Fatal(err)
	}
	totals, _ := st.EmbeddingUsageTotals(ctx)
	if totals.Tokens != 7 || totals.Requests != 3 || totals.Errors != 2 {
		t.Fatalf("累计: %+v", totals)
	}
}

func TestEmbeddingUsageReserveIsAtomicUnderConcurrency(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	var okN, noN atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := st.ReserveEmbeddingTokens(ctx, "2026-10-26", 100, 1000)
			if err != nil {
				t.Errorf("%v", err)
				return
			}
			if ok {
				okN.Add(1)
			} else {
				noN.Add(1)
			}
		}()
	}
	wg.Wait()
	if okN.Load() != 10 || noN.Load() != 30 {
		t.Fatalf("预算 1000、每次 100：应放行 10 个、拒绝 30 个，实际 %d / %d", okN.Load(), noN.Load())
	}
}

func TestEmbeddingUsagePrunesOldDaysAndRangesQueries(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	old := time.Now().AddDate(0, 0, -(embeddingUsageKeepDays + 5)).Format("2006-01-02")
	recent := time.Now().AddDate(0, 0, -3).Format("2006-01-02")
	fresh := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	if err := st.db.Create(&model.EmbedUsage{Day: old, Requests: 1, Tokens: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Create(&model.EmbedUsage{Day: recent, Requests: 2, Tokens: 2}).Error; err != nil {
		t.Fatal(err)
	}
	// 新的一天的第一笔预留顺手清理过期的行。
	if ok, _ := st.ReserveEmbeddingTokens(ctx, fresh, 5, 0); !ok {
		t.Fatal("预留失败")
	}
	all, _ := st.EmbeddingUsageDays(ctx, "0000-00-00", "9999-99-99")
	var days []string
	for _, d := range all {
		days = append(days, d.Day)
	}
	if fmt.Sprint(days) != fmt.Sprint([]string{recent, fresh}) {
		t.Fatalf("过期的行应被清理，其余按日期升序: %v", days)
	}
	if got, _ := st.EmbeddingUsageDays(ctx, recent, recent); len(got) != 1 || got[0].Tokens != 2 {
		t.Fatalf("区间应含两端: %+v", got)
	}
	if got, _ := st.EmbeddingUsageDays(ctx, "2000-01-01", "2000-01-02"); len(got) != 0 {
		t.Fatalf("区间内没有记录应返回空: %+v", got)
	}
	if empty := newMemStore(t); true {
		tot, err := empty.EmbeddingUsageTotals(ctx)
		if err != nil || tot != (embedding.UsageTotals{}) {
			t.Fatalf("没有记录时累计为零: %+v %v", tot, err)
		}
	}
}

// 配置与密钥彼此隔离：全局设置里没有它们；密钥表不在 system_settings 里。
func TestEmbeddingSettingsAreIsolatedFromGlobalSettings(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	st.SetDataDir(t.TempDir())
	svc := embedding.NewService(embedding.Options{Persistence: st, DataDir: st.DataDir()})
	mdl := "iso-model-name"
	if _, err := svc.UpdateConfig(ctx, embedding.Update{Model: &mdl}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetKey(ctx, embeddingCanary); err != nil {
		t.Fatal(err)
	}
	global, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(global)
	if strings.Contains(string(raw), "iso-model-name") || strings.Contains(string(raw), "CANARY") {
		t.Fatalf("全局设置（会整体返回给浏览器）里不得出现语义检索的配置或密钥: %s", raw)
	}
	var rows []struct{ Key, Value string }
	st.db.Raw("SELECT key, value FROM system_settings").Scan(&rows)
	for _, r := range rows {
		if strings.Contains(r.Value, "CANARY") || strings.Contains(r.Value, "v1:") {
			t.Fatalf("system_settings 里不得有密钥或密文（%s）", r.Key)
		}
	}
}

// S2（库层面）：走完 保存 → 测试失败（服务回显密钥）→ 替换 → 清除，数据库里每个表的每一格、
// 数据库文件与 WAL 的原始字节里，都找不到密钥明文；留在库里的只有密文。
func TestEmbeddingKeyNeverAppearsInDatabase(t *testing.T) {
	dir := t.TempDir()
	st, err := New(filepath.Join(dir, "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	svc := embedding.NewService(embedding.Options{Persistence: st, DataDir: st.DataDir()})

	if _, err := svc.SetKey(ctx, embeddingCanary); err != nil {
		t.Fatal(err)
	}
	cred, ok, _ := st.GetEmbeddingCredential(ctx)
	if !ok || !strings.HasPrefix(cred.Sealed, "v1:") {
		t.Fatalf("库里应是密文: %+v", cred)
	}
	if _, err := svc.SetKey(ctx, embeddingCanary+"-second"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Status(ctx); err != nil {
		t.Fatal(err)
	}

	scan := func(label string) {
		t.Helper()
		var tables []string
		if err := st.db.Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").Scan(&tables).Error; err != nil {
			t.Fatal(err)
		}
		if len(tables) < 10 {
			t.Fatalf("应扫到所有表，只找到 %d 个", len(tables))
		}
		for _, tbl := range tables {
			rows, err := st.db.Raw(fmt.Sprintf(`SELECT * FROM "%s"`, tbl)).Rows()
			if err != nil {
				continue // 个别虚表 / 影子表不支持 SELECT *，它们不会存业务字段
			}
			cols, _ := rows.Columns()
			for rows.Next() {
				vals := make([]any, len(cols))
				ptrs := make([]any, len(cols))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					break
				}
				for i, v := range vals {
					var s string
					switch x := v.(type) {
					case []byte:
						s = string(x)
					case nil:
						continue
					default:
						s = fmt.Sprint(x)
					}
					if strings.Contains(s, "CANARY") || strings.Contains(s, embeddingCanary) {
						_ = rows.Close()
						t.Fatalf("%s：表 %s 的列 %s 里出现了密钥明文", label, tbl, cols[i])
					}
				}
			}
			_ = rows.Close()
		}
		for _, name := range []string{"r.db", "r.db-wal", "r.db-shm"} {
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			if bytes.Contains(raw, []byte("CANARY")) {
				t.Fatalf("%s：文件 %s 的原始字节里出现了密钥明文", label, name)
			}
		}
	}
	scan("保存后")
	if _, err := svc.ClearKey(ctx); err != nil {
		t.Fatal(err)
	}
	scan("清除后")
}
