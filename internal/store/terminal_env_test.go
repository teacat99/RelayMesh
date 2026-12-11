package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 主机的运行环境 env 与权限提供者 prov（#355 Android 原生 Agent）：
// 随握手刷新、随主机记录保存；换了环境（例如同一个身份先在 App 里、后来以普通进程上线）要能清掉。

func TestTerminalHostEnvAndProvAreSavedAndRefreshed(t *testing.T) {
	ctx := context.Background()
	st := newTerminalTestStore(t)

	h := sampleHost("RM-ANDR-OID0-0000-0001")
	h.Env, h.Prov = "android", "native"
	if err := st.SaveTerminalHost(ctx, h); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetTerminalHost(ctx, h.MachineCode)
	if got.Env != "android" || got.Prov != "native" {
		t.Fatalf("创建时应保存 env / prov: %+v", got)
	}

	// 握手刷新：换成 su 提供者。
	at := time.Now().Truncate(time.Second)
	if err := st.TouchTerminalHost(ctx, h.MachineCode, TerminalHostSeen{Hostname: "pixel", OS: "Android 14", Arch: "arm64", Env: "android", Prov: "su", IP: "10.0.0.7", At: at}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalHost(ctx, h.MachineCode)
	if got.Env != "android" || got.Prov != "su" || got.Hostname != "pixel" {
		t.Fatalf("握手应刷新 env / prov: %+v", got)
	}

	// 同一个身份以普通进程上线：握手里没有 env，库里的也要清掉（不能留着陈旧的 Android 标记）。
	if err := st.TouchTerminalHost(ctx, h.MachineCode, TerminalHostSeen{Hostname: "pixel", OS: "linux", Arch: "arm64", IP: "10.0.0.7", At: at.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalHost(ctx, h.MachineCode)
	if got.Env != "" || got.Prov != "" {
		t.Fatalf("握手里没有 env 时应清掉: %+v", got)
	}

	// 已存在的记录再次保存（例如启用 / 忽略时带着最新的自报信息）：env / prov 同样跟着更新。
	up := sampleHost(h.MachineCode)
	up.Env, up.Prov = "android", "shizuku"
	if err := st.SaveTerminalHost(ctx, up); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetTerminalHost(ctx, h.MachineCode)
	if got.Env != "android" || got.Prov != "shizuku" {
		t.Fatalf("更新已存在的记录应带上 env / prov: %+v", got)
	}
}

// 旧库升级：没有 env / prov 两列的 terminal_hosts 重新打开后自动补列，旧行取空串（= 普通进程），之后握手能照常写入。
func TestTerminalHostEnvMigrationFromOldSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"ALTER TABLE terminal_hosts DROP COLUMN env",
		"ALTER TABLE terminal_hosts DROP COLUMN prov",
		"INSERT INTO terminal_hosts (machine_code, public_key, status, hostname, created_at, updated_at) VALUES ('RM-LEGA-CYYY-ZZZZ-0001', 'pk', 'enabled', '老主机', datetime('now'), datetime('now'))",
	} {
		if err := st.db.Exec(q).Error; err != nil {
			t.Fatalf("还原旧表结构失败（%s）: %v", q, err)
		}
	}
	sqlDB, _ := st.db.DB()
	_ = sqlDB.Close()

	st2, err := New(path) // 重新打开 = 升级
	if err != nil {
		t.Fatalf("升级失败: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	for _, col := range []string{"env", "prov"} {
		if !st2.db.Migrator().HasColumn(&model.TerminalHost{}, col) {
			t.Fatalf("升级后应补上列 %s", col)
		}
	}
	ctx := context.Background()
	got, err := st2.GetTerminalHost(ctx, "RM-LEGA-CYYY-ZZZZ-0001")
	if err != nil || got == nil || got.Hostname != "老主机" || got.Env != "" || got.Prov != "" {
		t.Fatalf("旧行应取空串: %+v err=%v", got, err)
	}
	if err := st2.TouchTerminalHost(ctx, got.MachineCode, TerminalHostSeen{Hostname: "老主机", Env: "android", Prov: "native", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got, _ = st2.GetTerminalHost(ctx, got.MachineCode)
	if got.Env != "android" || got.Prov != "native" {
		t.Fatalf("升级后握手应能写入 env / prov: %+v", got)
	}
}
