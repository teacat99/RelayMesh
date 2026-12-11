package api

import (
	"context"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/front"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 升级前置门的设置同步（#341）：设置页里的「升级期间请求最多等待」秒数 → 前置门读取的小文件。

func frontTestServer(t *testing.T, mutate func(*config.Config)) (*Server, *store.Store) {
	t.Helper()
	return newNtfyTestServer(t, mutate)
}

func frontFilePath(dir string) string { return filepath.Join(dir, "config.json") }

func readFrontHold(t *testing.T, dir string) int {
	t.Helper()
	c, err := front.ReadConfig(frontFilePath(dir))
	if err != nil {
		t.Fatalf("前置门配置文件应可读：%v", err)
	}
	return c.HoldSeconds
}

func getUpgradeFront(t *testing.T, srv *Server) map[string]any {
	t.Helper()
	code, out, raw := ntfyCall(t, srv, http.MethodGet, "/api/v1/upgrade-front", nil)
	if code != http.StatusOK {
		t.Fatalf("GET upgrade-front 应返回 200：%d %s", code, raw)
	}
	return out
}

func putSettings(t *testing.T, srv *Server, body map[string]any) (int, string) {
	t.Helper()
	code, _, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/settings", body)
	return code, raw
}

func TestResolveFrontDir(t *testing.T) {
	tmp := t.TempDir()
	withFront := filepath.Join(tmp, "with")
	if err := os.MkdirAll(filepath.Join(withFront, "front"), 0o755); err != nil {
		t.Fatal(err)
	}
	without := filepath.Join(tmp, "without")
	if err := os.MkdirAll(without, 0o755); err != nil {
		t.Fatal(err)
	}
	// front 是个普通文件而不是目录：不算启用。
	fileNotDir := filepath.Join(tmp, "filenotdir")
	if err := os.MkdirAll(fileNotDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fileNotDir, "front"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{"nil 配置", nil, ""},
		{"空配置", &config.Config{}, ""},
		{"显式指定即使目录还不存在", &config.Config{FrontDir: "/nonexistent/front-dir"}, "/nonexistent/front-dir"},
		{"显式指定优先于数据库目录", &config.Config{FrontDir: "/x/y", DBPath: filepath.Join(withFront, "relaymesh.db")}, "/x/y"},
		{"数据库目录下有 front 子目录", &config.Config{DBPath: filepath.Join(withFront, "relaymesh.db")}, filepath.Join(withFront, "front")},
		{"数据库目录下没有 front 子目录", &config.Config{DBPath: filepath.Join(without, "relaymesh.db")}, ""},
		{"front 是文件不是目录", &config.Config{DBPath: filepath.Join(fileNotDir, "relaymesh.db")}, ""},
		{"内存库没有数据库目录", &config.Config{DBPath: ":memory:"}, ""},
		{"SQLite URI 没有数据库目录", &config.Config{DBPath: "file:relay.db?mode=memory"}, ""},
		{"只有空白的显式值视为没指定", &config.Config{FrontDir: "   "}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveFrontDir(tc.cfg); got != tc.want {
				t.Fatalf("ResolveFrontDir = %q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestParseUpgradeHold(t *testing.T) {
	ok := []struct {
		name string
		raw  any
		want int
	}{
		{"null 表示恢复默认", nil, -1},
		{"-1 表示恢复默认", float64(-1), -1},
		{"0 立即回执", float64(0), 0},
		{"1", float64(1), 1},
		{"默认值 30", float64(30), 30},
		{"上限 120", float64(120), 120},
	}
	for _, tc := range ok {
		t.Run("接受/"+tc.name, func(t *testing.T) {
			got, err := parseUpgradeHold(tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("parseUpgradeHold(%v) = %d, %v；期望 %d", tc.raw, got, err, tc.want)
			}
		})
	}
	bad := []struct {
		name string
		raw  any
	}{
		{"121 超上限", float64(121)},
		{"-2", float64(-2)},
		{"-0.5", float64(-0.5)},
		{"小数 30.5", 30.5},
		{"NaN", math.NaN()},
		{"+Inf", math.Inf(1)},
		{"-Inf", math.Inf(-1)},
		{"超大数 1e30", 1e30},
		{"字符串", "30"},
		{"布尔", true},
		{"数组", []any{float64(30)}},
		{"对象", map[string]any{"v": float64(30)}},
	}
	for _, tc := range bad {
		t.Run("拒绝/"+tc.name, func(t *testing.T) {
			if got, err := parseUpgradeHold(tc.raw); err == nil {
				t.Fatalf("parseUpgradeHold(%v) 应报错，却得到 %d", tc.raw, got)
			}
		})
	}
}

func TestUpgradeFrontStatusAndSettingSync(t *testing.T) {
	dir := t.TempDir()
	srv, _ := frontTestServer(t, func(c *config.Config) { c.FrontDir = dir })

	// 刚部署、还没同步过：启用、默认 30 秒、没设过、文件还不存在（synced=false）。
	out := getUpgradeFront(t, srv)
	if out["enabled"] != true || out["hold_seconds"] != float64(30) || out["configured_hold_seconds"] != float64(-1) ||
		out["default_hold_seconds"] != float64(30) || out["max_hold_seconds"] != float64(120) || out["synced"] != false {
		t.Fatalf("初始状态不对：%v", out)
	}

	// 改成 45 秒：保存 → 写进文件 → 状态回读一致。
	if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": 45}); code != http.StatusOK {
		t.Fatalf("PUT 45 应成功：%d %s", code, raw)
	}
	if got := readFrontHold(t, dir); got != 45 {
		t.Fatalf("配置文件应写入 45，got %d", got)
	}
	out = getUpgradeFront(t, srv)
	if out["hold_seconds"] != float64(45) || out["configured_hold_seconds"] != float64(45) || out["synced"] != true {
		t.Fatalf("保存 45 后状态不对：%v", out)
	}
	// 设置本身也能原样读回（网页靠它渲染）。
	_, sOut, raw := ntfyCall(t, srv, http.MethodGet, "/api/v1/settings", nil)
	if s, _ := sOut["settings"].(map[string]any); s["upgradeHoldSeconds"] != float64(45) {
		t.Fatalf("GET /settings 应带回 upgradeHoldSeconds=45：%s", raw)
	}

	// 0 = 不等待、立即回执：必须写成 0，而不是被当成「没设过」写成默认值。
	if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": 0}); code != http.StatusOK {
		t.Fatalf("PUT 0 应成功：%d %s", code, raw)
	}
	if got := readFrontHold(t, dir); got != 0 {
		t.Fatalf("配置文件应写入 0（立即回执），got %d", got)
	}
	out = getUpgradeFront(t, srv)
	if out["hold_seconds"] != float64(0) || out["configured_hold_seconds"] != float64(0) {
		t.Fatalf("保存 0 后状态不对：%v", out)
	}

	// 保存无关设置不改动等待时长，也不重写文件。
	if code, raw := putSettings(t, srv, map[string]any{"hostName": "lab"}); code != http.StatusOK {
		t.Fatalf("PUT 无关设置应成功：%d %s", code, raw)
	}
	if got := readFrontHold(t, dir); got != 0 {
		t.Fatalf("无关设置不应改动等待时长，got %d", got)
	}

	// -1 / null：恢复默认 → 文件写默认值 30，状态里 configured 回到 -1。
	for _, v := range []any{float64(-1), nil} {
		if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": 90}); code != http.StatusOK {
			t.Fatalf("PUT 90 应成功：%d %s", code, raw)
		}
		if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": v}); code != http.StatusOK {
			t.Fatalf("PUT %v 应成功：%d %s", v, code, raw)
		}
		if got := readFrontHold(t, dir); got != front.DefaultHoldSeconds {
			t.Fatalf("恢复默认（%v）后文件应是 %d，got %d", v, front.DefaultHoldSeconds, got)
		}
		if out := getUpgradeFront(t, srv); out["configured_hold_seconds"] != float64(-1) || out["hold_seconds"] != float64(30) {
			t.Fatalf("恢复默认（%v）后状态不对：%v", v, out)
		}
	}
}

// 设置是整份覆盖保存的：没带 upgradeHoldSeconds 的客户端（旧版网页缓存、第三方脚本）保存别的设置时，
// 不能把用户设过的等待时长悄悄丢回默认；显式的 -1 / null 才是恢复默认。
func TestSaveWithoutUpgradeHoldKeyKeepsStoredValue(t *testing.T) {
	dir := t.TempDir()
	srv, st := frontTestServer(t, func(c *config.Config) { c.FrontDir = dir })
	ctx := context.Background()

	// 从没设过：没带键的保存不会凭空造出这个键。
	if code, raw := putSettings(t, srv, map[string]any{"hostName": "a"}); code != http.StatusOK {
		t.Fatalf("PUT 应成功：%d %s", code, raw)
	}
	if cur, _ := st.GetSettings(ctx); cur["upgradeHoldSeconds"] != nil {
		t.Fatalf("从没设过时不应出现这个键：%v", cur["upgradeHoldSeconds"])
	}
	if out := getUpgradeFront(t, srv); out["configured_hold_seconds"] != float64(-1) || out["hold_seconds"] != float64(30) {
		t.Fatalf("从没设过应是默认：%v", out)
	}

	// 设成 45 之后，没带键的保存沿用 45（含 0 这种「假值」），响应里也能看到真实的值。
	for _, want := range []float64{45, 0} {
		if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": want}); code != http.StatusOK {
			t.Fatalf("PUT %v 应成功：%d %s", want, code, raw)
		}
		code, out, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/settings", map[string]any{"hostName": "b"})
		if code != http.StatusOK {
			t.Fatalf("PUT 无键应成功：%d %s", code, raw)
		}
		if s, _ := out["settings"].(map[string]any); s["upgradeHoldSeconds"] != want {
			t.Fatalf("响应里应带回沿用的值 %v：%s", want, raw)
		}
		gs, _ := st.GetGlobalAppSettings(ctx)
		if gs.UpgradeHoldSeconds != int(want) || gs.HostName != "b" {
			t.Fatalf("没带键的保存应沿用 %v：hold=%d host=%q", want, gs.UpgradeHoldSeconds, gs.HostName)
		}
		if got := readFrontHold(t, dir); got != int(want) {
			t.Fatalf("配置文件应保持 %v，got %d", want, got)
		}
	}

	// 显式 -1 才是恢复默认。
	if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": -1, "hostName": "c"}); code != http.StatusOK {
		t.Fatalf("PUT -1 应成功：%d %s", code, raw)
	}
	if gs, _ := st.GetGlobalAppSettings(ctx); gs.UpgradeHoldSeconds != -1 {
		t.Fatalf("显式 -1 应恢复默认，got %d", gs.UpgradeHoldSeconds)
	}
	if got := readFrontHold(t, dir); got != front.DefaultHoldSeconds {
		t.Fatalf("恢复默认后文件应是 %d，got %d", front.DefaultHoldSeconds, got)
	}
}

func TestUpgradeHoldInvalidValuesAreRejectedAndNothingChanges(t *testing.T) {
	dir := t.TempDir()
	srv, st := frontTestServer(t, func(c *config.Config) { c.FrontDir = dir })

	if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": 60}); code != http.StatusOK {
		t.Fatalf("PUT 60 应成功：%d %s", code, raw)
	}
	for _, bad := range []any{121, -2, 30.5, "abc", "30", true, []any{1}, map[string]any{"a": 1}, 1e30} {
		code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": bad, "hostName": "should-not-save"})
		if code != http.StatusBadRequest {
			t.Fatalf("非法值 %v 应返回 400，got %d %s", bad, code, raw)
		}
	}
	gs, _ := st.GetGlobalAppSettings(context.Background())
	if gs.UpgradeHoldSeconds != 60 {
		t.Fatalf("被拒绝的请求不应改动设置，got %d", gs.UpgradeHoldSeconds)
	}
	if gs.HostName == "should-not-save" {
		t.Fatalf("被拒绝的请求里的其它字段也不应保存")
	}
	if got := readFrontHold(t, dir); got != 60 {
		t.Fatalf("被拒绝的请求不应改动配置文件，got %d", got)
	}
}

func TestStartSyncsStoredSettingToFrontConfig(t *testing.T) {
	dir := t.TempDir()
	srv, st := frontTestServer(t, func(c *config.Config) { c.FrontDir = dir })

	// 模拟「设置早就保存过、Hub 重启」：库里是 75，文件还不存在。Start 之后文件必须是 75。
	if err := st.SaveSettings(context.Background(), map[string]any{"upgradeHoldSeconds": 75}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(frontFilePath(dir)); !os.IsNotExist(err) {
		t.Fatalf("Start 之前文件不应存在：%v", err)
	}
	srv.Start()
	if got := readFrontHold(t, dir); got != 75 {
		t.Fatalf("Start 应把库里的 75 同步进文件，got %d", got)
	}
}

func TestSyncFrontConfigRepairsDriftAndSkipsRedundantWrites(t *testing.T) {
	dir := t.TempDir()
	srv, _ := frontTestServer(t, func(c *config.Config) { c.FrontDir = dir })
	ctx := context.Background()
	path := frontFilePath(dir)

	// 已经是同一个值：不重写（updated_at 保持原样）。
	if err := front.WriteConfig(path, front.Config{HoldSeconds: 30, UpdatedAt: "2020-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	enabled, err := srv.handler.SyncFrontConfig(ctx)
	if err != nil || !enabled {
		t.Fatalf("Sync 应成功且报告已启用：%v %v", enabled, err)
	}
	if c, _ := front.ReadConfig(path); c.UpdatedAt != "2020-01-01T00:00:00Z" {
		t.Fatalf("值相同不应重写文件，updated_at=%q", c.UpdatedAt)
	}

	// 文件里的值与设置不一致（有人手改过 / 上次写失败）：纠正。
	if err := front.WriteConfig(path, front.Config{HoldSeconds: 77, UpdatedAt: "2020-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.handler.SyncFrontConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readFrontHold(t, dir); got != 30 {
		t.Fatalf("不一致应被纠正为默认 30，got %d", got)
	}

	// 文件损坏：重写成合法内容。
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.handler.SyncFrontConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readFrontHold(t, dir); got != 30 {
		t.Fatalf("损坏的文件应被重写，got %d", got)
	}
}

func TestUpgradeFrontDisabledWithoutFrontDir(t *testing.T) {
	tmp := t.TempDir()
	srv, _ := frontTestServer(t, func(c *config.Config) { c.DBPath = filepath.Join(tmp, "relaymesh.db") })

	out := getUpgradeFront(t, srv)
	if out["enabled"] != false || out["synced"] != false {
		t.Fatalf("没有前置门目录应报告未启用：%v", out)
	}
	// 设置仍然能保存并读回，只是不会凭空造出目录与文件。
	if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": 45}); code != http.StatusOK {
		t.Fatalf("PUT 应成功：%d %s", code, raw)
	}
	if out := getUpgradeFront(t, srv); out["hold_seconds"] != float64(45) || out["enabled"] != false {
		t.Fatalf("未启用时设置仍应可读写：%v", out)
	}
	srv.Start()
	if _, err := os.Stat(filepath.Join(tmp, "front")); !os.IsNotExist(err) {
		t.Fatalf("没部署前置门时不应创建目录：%v", err)
	}
}

func TestUpgradeFrontAutoDetectsDirNextToDatabase(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "front"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv, _ := frontTestServer(t, func(c *config.Config) { c.DBPath = filepath.Join(tmp, "relaymesh.db") })

	if out := getUpgradeFront(t, srv); out["enabled"] != true {
		t.Fatalf("数据库旁有 front 目录应自动启用：%v", out)
	}
	if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": 20}); code != http.StatusOK {
		t.Fatalf("PUT 应成功：%d %s", code, raw)
	}
	if got := readFrontHold(t, filepath.Join(tmp, "front")); got != 20 {
		t.Fatalf("应写进数据库旁的 front/config.json，got %d", got)
	}
}

// 同步失败（目录建不出来）只能记日志：设置已经保存，不能让保存本身失败。
func TestSyncFailureDoesNotFailSettingsSave(t *testing.T) {
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "afile")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, st := frontTestServer(t, func(c *config.Config) { c.FrontDir = filepath.Join(blocker, "sub") })

	if code, raw := putSettings(t, srv, map[string]any{"upgradeHoldSeconds": 45}); code != http.StatusOK {
		t.Fatalf("同步失败时保存仍应成功：%d %s", code, raw)
	}
	gs, _ := st.GetGlobalAppSettings(context.Background())
	if gs.UpgradeHoldSeconds != 45 {
		t.Fatalf("设置应已保存，got %d", gs.UpgradeHoldSeconds)
	}
	if out := getUpgradeFront(t, srv); out["enabled"] != true || out["synced"] != false {
		t.Fatalf("同步失败应如实报告 synced=false：%v", out)
	}
	if _, err := srv.handler.SyncFrontConfig(context.Background()); err == nil {
		t.Fatalf("直接调用 SyncFrontConfig 应返回错误")
	}
}
