package oauth

import (
	"reflect"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #294：同一个应用再次授权时，新凭据沿用旧凭据「现在」的设置——哪些复制、哪些有意不复制，逐项钉住。

func richSourceCredential(now time.Time) *model.MCPCredential {
	exp := now.Add(48 * time.Hour)
	last := now.Add(-time.Hour)
	return &model.MCPCredential{
		ID: 9, Name: "OAuth: ChatGPT · 4", Token: "hidden-token", HostName: "wsl", IsActive: true,
		Permissions: model.Permissions{
			Terminal: true, TerminalFiles: true, TerminalCompat: true, Launcher: true, Archive: true,
		},
		Note:            "手工调过",
		TerminalHosts:   model.StringList{"RM-AAAA-BBBB-CCCC-DDDD"},
		TerminalModeCap: "readonly",
		TerminalLimits: model.TerminalLimits{
			MaxConcurrent: 2, MaxOutputBytes: 4096,
			AllowedDirs: []string{"/srv/a"}, AllowedPaths: []string{"/srv/files"}, AllowWholeFS: true,
		},
		ExpiresAt:       &exp,
		AllowedCIDRs:    model.StringList{"192.0.2.0/24"},
		LastUsedAt:      &last,
		LastUsedIP:      "192.0.2.7",
		ArchiveProjects: model.UintList{1, 2},
	}
}

func TestInheritCredentialSettings_CopiesWhatThePlanSaysAndTightensTheRest(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	src := richSourceCredential(now)
	dst := &model.MCPCredential{IsActive: false, Permissions: model.Permissions{Terminal: true}, TerminalHosts: model.StringList{"*"}, TerminalModeCap: "approve"}

	inheritCredentialSettings(dst, src, nil, "", now)

	// 复制：权限（除归档导出）、主机、模式上限、限额、有效期、来源限制、备注。
	if !dst.Permissions.Terminal || !dst.Permissions.TerminalFiles || !dst.Permissions.TerminalCompat || !dst.Permissions.Launcher {
		t.Fatalf("权限应沿用: %+v", dst.Permissions)
	}
	if !reflect.DeepEqual([]string(dst.TerminalHosts), []string{"RM-AAAA-BBBB-CCCC-DDDD"}) || dst.TerminalModeCap != "readonly" {
		t.Fatalf("主机 / 模式上限应沿用: %v %q", dst.TerminalHosts, dst.TerminalModeCap)
	}
	if dst.TerminalLimits.MaxConcurrent != 2 || dst.TerminalLimits.MaxOutputBytes != 4096 ||
		!reflect.DeepEqual(dst.TerminalLimits.AllowedDirs, []string{"/srv/a"}) ||
		!reflect.DeepEqual(dst.TerminalLimits.AllowedPaths, []string{"/srv/files"}) {
		t.Fatalf("限额与允许目录应沿用: %+v", dst.TerminalLimits)
	}
	if dst.ExpiresAt == nil || !dst.ExpiresAt.Equal(*src.ExpiresAt) {
		t.Fatalf("还没到期的有效期应沿用: %v", dst.ExpiresAt)
	}
	if !reflect.DeepEqual([]string(dst.AllowedCIDRs), []string{"192.0.2.0/24"}) || dst.Note != "手工调过" {
		t.Fatalf("来源限制与备注应沿用: %v %q", dst.AllowedCIDRs, dst.Note)
	}

	// 有意收紧：归档导出位、整个文件系统开关。后者随之带走「只靠它撑着」的文件权限位——这里允许目录名单还在，所以文件权限保留。
	if dst.Permissions.Archive {
		t.Fatal("「项目归档导出」不能沿用（OAuth 凭据不开放它）")
	}
	if dst.TerminalLimits.AllowWholeFS {
		t.Fatal("「允许整个文件系统」不能借批准页沿用（开启它要刚刚重新验证密码并写审计）")
	}

	// 不复制：令牌、名称、启停、使用统计、绑定主机名、归档项目名单。
	if dst.Token != "" || dst.Name != "" || dst.IsActive || dst.LastUsedAt != nil || dst.LastUsedIP != "" || dst.HostName != "" || len(dst.ArchiveProjects) != 0 {
		t.Fatalf("不该复制的字段被复制了: %+v", dst)
	}
}

// 旧凭据的文件范围只靠「整个文件系统」撑着：开关不沿用，文件权限位也一并不沿用，不留「有权限、没范围」的不自洽凭据。
func TestInheritCredentialSettings_WholeFSOnlyScopeDropsFilePermission(t *testing.T) {
	now := time.Now()
	src := &model.MCPCredential{
		Permissions:    model.Permissions{Terminal: true, TerminalFiles: true},
		TerminalHosts:  model.StringList{"*"},
		TerminalLimits: model.TerminalLimits{AllowWholeFS: true},
	}
	dst := &model.MCPCredential{}
	inheritCredentialSettings(dst, src, nil, "", now)
	if dst.Permissions.TerminalFiles || dst.TerminalLimits.AllowWholeFS {
		t.Fatalf("文件权限与整个文件系统开关都不该沿用: %+v %+v", dst.Permissions, dst.TerminalLimits)
	}
	if !dst.Permissions.Terminal {
		t.Fatal("终端执行权限照常沿用")
	}
	if dst.Permissions.TerminalFiles && !dst.TerminalLimits.HasFileScope() {
		t.Fatal("不能留下有文件权限、没有范围的凭据")
	}
}

func TestInheritCredentialSettings_ExplicitHostsAndModeCapWin(t *testing.T) {
	now := time.Now()
	src := richSourceCredential(now)

	// 批准页明确给了主机与模式上限：以它们为准，其余照常沿用。
	dst := &model.MCPCredential{}
	inheritCredentialSettings(dst, src, []string{"*"}, "approve", now)
	if !reflect.DeepEqual([]string(dst.TerminalHosts), []string{"*"}) || dst.TerminalModeCap != "approve" {
		t.Fatalf("批准页给的值应优先: %v %q", dst.TerminalHosts, dst.TerminalModeCap)
	}
	if dst.Note != "手工调过" {
		t.Fatal("其余设置仍沿用")
	}

	// 明确给了「空主机」（非 nil 的空切片）也算明确：就是不授权任何主机，不能被旧值覆盖回去。
	dst = &model.MCPCredential{}
	inheritCredentialSettings(dst, src, []string{}, "", now)
	if len(dst.TerminalHosts) != 0 {
		t.Fatalf("明确给的空主机名单应保留为空: %v", dst.TerminalHosts)
	}
	if dst.TerminalModeCap != "readonly" {
		t.Fatalf("没给模式上限就沿用旧的: %q", dst.TerminalModeCap)
	}
}

func TestInheritCredentialSettings_ExpiredExpiryIsNotCopied(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	src := &model.MCPCredential{ExpiresAt: &past, Permissions: model.Permissions{Terminal: true}}
	dst := &model.MCPCredential{}
	inheritCredentialSettings(dst, src, nil, "", now)
	if dst.ExpiresAt != nil {
		t.Fatalf("已过期的有效期不能复制（新授权一出生就失效）: %v", dst.ExpiresAt)
	}
}

// 新旧凭据之间不共享底层数组：改新凭据的名单不能改到旧凭据。
func TestInheritCredentialSettings_DoesNotAliasSlices(t *testing.T) {
	now := time.Now()
	src := richSourceCredential(now)
	dst := &model.MCPCredential{}
	inheritCredentialSettings(dst, src, nil, "", now)

	dst.TerminalHosts[0] = "CHANGED"
	dst.AllowedCIDRs[0] = "CHANGED"
	dst.TerminalLimits.AllowedDirs[0] = "CHANGED"
	dst.TerminalLimits.AllowedPaths[0] = "CHANGED"
	if src.TerminalHosts[0] == "CHANGED" || src.AllowedCIDRs[0] == "CHANGED" ||
		src.TerminalLimits.AllowedDirs[0] == "CHANGED" || src.TerminalLimits.AllowedPaths[0] == "CHANGED" {
		t.Fatal("新旧凭据共享了底层数组")
	}
}

func TestClientGroupKey(t *testing.T) {
	a, b := ClientGroupKey("https://chatgpt.example/client-a"), ClientGroupKey("https://chatgpt.example/client-b")
	if a == "" || len(a) != 16 || a == b {
		t.Fatalf("分组键应非空、16 位十六进制且不同应用不同: %q %q", a, b)
	}
	if a != ClientGroupKey("https://chatgpt.example/client-a") {
		t.Fatal("同一个 client_id 的分组键必须稳定")
	}
	if ClientGroupKey("") != "" {
		t.Fatal("空 client_id 没有分组键")
	}
}
