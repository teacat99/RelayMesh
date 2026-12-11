package terminal

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 每天一次的后台清理按「当前生效的」运行记录保留天数跑；记录加密开关在运行期切换（#363 第一步）。

func TestDailyMaintenancePrunesByTheConfiguredRunRetention(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	if res := e.call("PUT", retentionDaysPath, map[string]any{"run_days": 5}, e.admin()...); res.Status != http.StatusOK {
		t.Fatalf("设置 5 天: %d %s", res.Status, res.Raw)
	}
	// 让「每天一次」的清理这次一定会跑（假时钟往后拨过一天）。
	e.clock.Advance(25 * time.Hour)
	seedRuns(t, e,
		runSeed{"gone", model.RunSucceeded, 10 * oneDay, true},
		runSeed{"kept", model.RunSucceeded, 2 * oneDay, true},
		runSeed{"live", model.RunRunning, 10 * oneDay, false},
	)
	e.hub.exec.maintain(e.clock.Now())
	if ids := storedRunIDs(t, e); !sameIDs(ids, "kept", "live") {
		t.Fatalf("应按偏好里的 5 天清理已结束的老记录，进行中的不动: %v", ids)
	}
}

func TestDailyMaintenanceKeepsFinishedRunsForThirtyDaysByDefault(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	e.clock.Advance(25 * time.Hour)
	seedRuns(t, e,
		runSeed{"d20", model.RunSucceeded, 20 * oneDay, true},
		runSeed{"d29h", model.RunSucceeded, 29*oneDay + 12*time.Hour, true},
		runSeed{"d30h", model.RunSucceeded, 30*oneDay + 12*time.Hour, true},
		runSeed{"d31", model.RunSucceeded, 31 * oneDay, true},
	)
	e.hub.exec.maintain(e.clock.Now())
	if ids := storedRunIDs(t, e); !sameIDs(ids, "d20", "d29h") {
		t.Fatalf("没设置过时应保留 30 天（29.5 天前的留着，30.5 天前的清掉）: %v", ids)
	}
}

func TestRetentionPrefsSurviveAHubRestart(t *testing.T) {
	e := newTestEnv(t, withFakeClock())
	res := e.call("PUT", retentionDaysPath, map[string]any{"record_days": 30, "run_days": 12}, e.admin()...)
	if res.Status != http.StatusOK {
		t.Fatalf("设置: %d %s", res.Status, res.Raw)
	}
	// 模拟 Hub 重启：丢掉内存副本，必须从库里读回。
	e.hub.prefs.mu.Lock()
	e.hub.prefs.loaded, e.hub.prefs.v = false, store.TerminalPrefs{}
	e.hub.prefs.mu.Unlock()
	st := e.call("GET", "/api/v1/terminal/status", nil, "Authorization", humanAuth(testUser))
	ret := bodyMap(t, st, "retention")
	if ret["record_days"] != float64(30) || ret["run_days"] != float64(12) || ret["record_days_source"] != "ui" || ret["run_days_source"] != "ui" {
		t.Fatalf("重启后应从库里读回: %v", ret)
	}
}

func TestStatusExposesRetentionLimitsAndSources(t *testing.T) {
	e := newTestEnv(t, func(o *Options, _ *testEnv) { o.RecordRetentionDays = 45 })
	p := prefsOf(t, e)
	lim, _ := p["limits"].(map[string]any)
	if lim["record_days_min"] != float64(store.MinRecordDays) || lim["record_days_max"] != float64(store.MaxRecordDays) ||
		lim["run_days_min"] != float64(store.MinRunDays) || lim["run_days_max"] != float64(store.MaxRunDays) ||
		lim["prune_days_max"] != float64(maxPruneDays) {
		t.Fatalf("应带保留天数与清理天数的取值范围: %v", lim)
	}
	if p["record_days"] != nil || p["run_days"] != nil || p["record_encrypt"] != nil {
		t.Fatalf("没设置过时三项都应是未设置: %v", p)
	}
	st := e.call("GET", "/api/v1/terminal/status", nil, "Authorization", humanAuth(testUser))
	ret := bodyMap(t, st, "retention")
	if ret["record_days"] != float64(45) || ret["record_days_source"] != "env" || ret["record_days_default"] != float64(45) ||
		ret["run_days"] != float64(store.DefaultRunDays) || ret["run_days_source"] != "env" || ret["run_days_default"] != float64(store.DefaultRunDays) {
		t.Fatalf("没设置过时应沿用环境变量与内置默认，并说明来源: %v", ret)
	}
}

// ---------- 记录加密开关 ----------

func TestRecordEncryptNeedsUnlockAndValidatesTheBody(t *testing.T) {
	e := newTestEnv(t)
	login := []string{"Authorization", humanAuth(testUser)}
	if res := e.call("PUT", recordEncryptPath, map[string]any{"enabled": true}, login...); res.Status != http.StatusForbidden || res.str("code") != "unlock_required" {
		t.Fatalf("没有解锁不应能修改: %d %s", res.Status, res.Raw)
	}
	for _, body := range []map[string]any{{}, {"enabled": "yes"}, {"enabled": 1}} {
		res := e.call("PUT", recordEncryptPath, body, e.admin()...)
		if res.Status != http.StatusBadRequest || res.str("code") != "bad_prefs" {
			t.Fatalf("%v 应 400 bad_prefs（空请求体不能悄悄改开关）: %d %s", body, res.Status, res.Raw)
		}
	}
	if p := prefsOf(t, e); p["record_encrypt"] != nil {
		t.Fatalf("被拒绝的修改不应生效: %v", p)
	}
}

func encryptionOf(t *testing.T, res apiResult) map[string]any {
	t.Helper()
	enc, _ := bodyMap(t, res, "run_storage")["encryption"].(map[string]any)
	if enc == nil {
		t.Fatalf("run_storage 应带 encryption: %s", res.Raw)
	}
	return enc
}

func TestRecordEncryptSwitchesAtRuntimeKeepsOldCiphertextReadableAndRestoresDefault(t *testing.T) {
	dir := t.TempDir()
	keeper := recordkey.New(recordkey.Options{Enabled: false, DataDir: dir})
	e := newTestEnv(t, withRunStorage(0, keeper))
	e.store.SetRunTextCrypto(keeper) // 生产里由 api.newTerminalHub 装；测试环境手动装
	a := e.enrollAgent(testMeta("enc-host"), "")
	ctx := context.Background()
	hdr := e.admin()
	put := func(v any) apiResult {
		t.Helper()
		res := e.call("PUT", recordEncryptPath, map[string]any{"enabled": v}, hdr...)
		if res.Status != http.StatusOK {
			t.Fatalf("PUT enabled=%v: %d %s", v, res.Status, res.Raw)
		}
		return res
	}
	create := func(id string) {
		t.Helper()
		if err := e.store.CreateTerminalRun(ctx, runRow(id, model.RunSucceeded, true, time.Now().Add(-time.Hour).Truncate(time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	sealed := func() int64 {
		t.Helper()
		u, err := e.store.TerminalRunUsage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return u.Sealed
	}

	// 关着：写的是明文。
	create("plain-1")
	if n := sealed(); n != 0 {
		t.Fatalf("关着时不应加密: %d", n)
	}

	// 在设置页开启：密钥在数据目录里创建、状态变成已加密可用、在线主机拿到 Hub 的公钥、写一条审计。
	res := put(true)
	enc := encryptionOf(t, res)
	if enc["switch"] != true || enc["overridden"] != true || enc["env_default"] != false || enc["state"] != recordkey.StateActive || enc["source"] != recordkey.SourceFile {
		t.Fatalf("开启后: %v", enc)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(recordkey.FileRel))); err != nil {
		t.Fatalf("开启时应在数据目录里创建密钥文件: %v", err)
	}
	if bodyMap(t, res, "prefs")["record_encrypt"] != true {
		t.Fatalf("偏好应记下开启: %s", res.Raw)
	}
	eventually(t, 2*time.Second, "在线主机收到 Hub 的加密公钥", func() bool {
		p, ok := lastPolicy(a)
		return ok && p.RecEnc != nil
	})
	if d := auditDetails(e, EvRecordEncrypt); len(d) != 1 || d[0] != "enabled=true state=active" {
		t.Fatalf("应有 1 条审计 enabled=true state=active: %v", d)
	}

	// 存储层每次写入都动态问开关：开启之后新写入的行加密，已有的明文行不动。
	create("sealed-1")
	if n := sealed(); n != 1 {
		t.Fatalf("开启后新写入的行应加密、旧明文行不动: %d", n)
	}

	// 重复提交同一个值：不再审计、不再下发；但返回的占用统计是新的（含刚写入的那条已加密行）。
	pushed := policyPushes(a)
	res = put(true)
	if usage, _ := bodyMap(t, res, "run_storage")["usage"].(map[string]any); usage["sealed"] != float64(1) {
		t.Fatalf("返回的占用应已刷新（已加密 1 条）: %v", usage)
	}
	if n := len(e.auditEvents(EvRecordEncrypt)); n != 1 {
		t.Fatalf("重复设置不应再审计: %d", n)
	}
	if got := policyPushes(a); got != pushed {
		t.Fatalf("重复设置不应再下发策略: %d → %d", pushed, got)
	}

	// 关闭：不再要求新行加密、撤掉主机上的公钥；密钥还在，已加密的旧行照样读得出来。
	res = put(false)
	enc = encryptionOf(t, res)
	if enc["switch"] != false || enc["overridden"] != true || enc["state"] != recordkey.StateOff {
		t.Fatalf("关闭后: %v", enc)
	}
	eventually(t, 2*time.Second, "在线主机撤掉加密公钥", func() bool {
		p, ok := lastPolicy(a)
		return ok && p.RecEnc == nil
	})
	create("plain-2")
	if n := sealed(); n != 1 {
		t.Fatalf("关闭后新写入的行不应再加密: %d", n)
	}
	rec, err := e.store.GetTerminalRun(ctx, "sealed-1")
	if err != nil || rec == nil || rec.Command != "echo sealed-1" {
		t.Fatalf("关闭开关后，已加密的旧行仍应能解开: %+v %v", rec, err)
	}

	// 恢复默认：回到环境变量（这里是关）。
	res = put(nil)
	enc = encryptionOf(t, res)
	if enc["switch"] != false || enc["overridden"] != false {
		t.Fatalf("恢复默认后不应再显示为被覆盖: %v", enc)
	}
	if bodyMap(t, res, "prefs")["record_encrypt"] != nil {
		t.Fatalf("恢复默认后偏好应是未设置: %s", res.Raw)
	}
	d := auditDetails(e, EvRecordEncrypt)
	if len(d) != 3 || !hasDetailContaining(d, "enabled=true") || !hasDetailContaining(d, "enabled=false") || !hasDetailContaining(d, "enabled=default") {
		t.Fatalf("三次真实变化应各有 1 条审计: %v", d)
	}
	for _, line := range d {
		if hasDetailContaining([]string{line}, "key=") || hasDetailContaining([]string{line}, "seed") {
			t.Fatalf("审计里不能带密钥内容: %q", line)
		}
	}
}

func TestRecordEncryptEnableIsRefusedWithoutAnyKeySource(t *testing.T) {
	cases := []struct {
		name   string
		keeper *recordkey.Keeper
	}{
		{"没有数据目录也没有环境变量密钥", recordkey.New(recordkey.Options{})},
		{"根本没有密钥保管器", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t, withRunStorage(0, tc.keeper))
			a := e.enrollAgent(testMeta("nokey-host"), "")
			pushed := policyPushes(a)
			res := e.call("PUT", recordEncryptPath, map[string]any{"enabled": true}, e.admin()...)
			if res.Status != http.StatusConflict || res.str("code") != "key_unavailable" {
				t.Fatalf("没有可用密钥时开启应 409 key_unavailable: %d %s", res.Status, res.Raw)
			}
			// 不保存一个根本不会生效的开关：偏好没动、开关没开、没审计、没下发。
			if p := prefsOf(t, e); p["record_encrypt"] != nil {
				t.Fatalf("不应保存: %v", p)
			}
			if tc.keeper.Switch() || tc.keeper.Active() {
				t.Fatalf("开关应已还原: %+v", tc.keeper.Status())
			}
			if n := len(e.auditEvents(EvRecordEncrypt)); n != 0 {
				t.Fatalf("失败的开启不应写审计: %d", n)
			}
			if got := policyPushes(a); got != pushed {
				t.Fatalf("失败的开启不应下发策略: %d → %d", pushed, got)
			}
		})
	}
}

// 环境变量是开的、但启动时没准备好密钥（比如数据目录当时不可写）：设置页里关掉再「恢复默认」，应把密钥准备好。
func TestRecordEncryptRestoreDefaultWithEnvironmentOnPreparesTheKey(t *testing.T) {
	dir := t.TempDir()
	keeper := recordkey.New(recordkey.Options{Enabled: true, DataDir: dir})
	e := newTestEnv(t, withRunStorage(0, keeper))
	e.store.SetRunTextCrypto(keeper)
	if st := keeper.Status(); st.State != recordkey.StateNoKey {
		t.Fatalf("起点：开关开着、密钥还没准备: %+v", st)
	}
	keyPath := filepath.Join(dir, filepath.FromSlash(recordkey.FileRel))
	hdr := e.admin()

	res := e.call("PUT", recordEncryptPath, map[string]any{"enabled": false}, hdr...)
	if res.Status != http.StatusOK || encryptionOf(t, res)["state"] != recordkey.StateOff {
		t.Fatalf("关闭: %d %s", res.Status, res.Raw)
	}
	if _, err := os.Stat(keyPath); err == nil {
		t.Fatal("关闭时不应创建密钥文件")
	}

	res = e.call("PUT", recordEncryptPath, map[string]any{"enabled": nil}, hdr...)
	enc := encryptionOf(t, res)
	if res.Status != http.StatusOK || enc["switch"] != true || enc["overridden"] != false || enc["state"] != recordkey.StateActive {
		t.Fatalf("恢复默认（环境变量开）应把密钥准备好: %d %s", res.Status, res.Raw)
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("恢复默认时应创建密钥文件: %v", err)
	}
}
