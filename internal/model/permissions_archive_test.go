package model

import (
	"encoding/json"
	"testing"
)

// 「项目归档导出」位（#272）：默认关、不含在全部权限里、只有它自己能打开 project_archive 工具。
func TestArchivePermissionIsOptIn(t *testing.T) {
	if AllPermissions().Archive {
		t.Fatal("AllPermissions() 不能隐式带「项目归档导出」：开放访问 / 环境变量令牌 / 本地 stdio 都不该获得整项目打包的能力")
	}
	if (Permissions{}).AllowsTool("project_archive") {
		t.Fatal("没有这一位的凭据不能使用 project_archive")
	}
	if !(Permissions{Archive: true}).AllowsTool("project_archive") {
		t.Fatal("带这一位的凭据应该能使用 project_archive")
	}
	// 其他权限位（含终端、运行预设）都不能顺带打开它。
	others := []Permissions{
		AllPermissions(),
		{Terminal: true}, {TerminalFiles: true}, {Terminal: true, TerminalCompat: true}, {Launcher: true},
		{Feedback: true}, {Sessions: true}, {Configure: true}, {Execute: true}, {SystemInfo: true}, {Skills: true},
	}
	for i, p := range others {
		if p.AllowsTool("project_archive") {
			t.Errorf("第 %d 组权限不该允许 project_archive：%+v", i, p)
		}
	}
	// 反过来，这一位也不会带来别的工具。
	only := Permissions{Archive: true}
	for _, tool := range []string{
		"interactive_feedback", "task_board", "workflow_context", "project_docs", "usage_guide", "chat", "async_ask",
		"terminal_exec", "terminal_files", "preset_run", "get_system_info", "list_sessions", "get_session_history",
	} {
		if only.AllowsTool(tool) {
			t.Errorf("只带「项目归档导出」位不该允许 %s", tool)
		}
	}
}

// 带上这一位不改变「治理类 / 终端类」的分档：只带 Archive 的凭据既不是 ExecMesh 档也没有治理工具。
func TestArchivePermissionDoesNotChangeTierPredicates(t *testing.T) {
	p := Permissions{Archive: true}
	if p.HasTerminal() || p.HasGovernanceTools() || p.IsTerminalOnly() {
		t.Fatalf("Archive 位不该被算作终端或治理权限：%+v", p)
	}
	mixed := Permissions{Terminal: true, Archive: true}
	if !mixed.IsTerminalOnly() {
		t.Fatal("终端 + Archive 仍是只含终端类权限的 ExecMesh 档")
	}
}

// 旧凭据的 JSON 里没有 archive 字段：读出来必须是 false；写出去再读回来保持原值。
func TestArchivePermissionJSON(t *testing.T) {
	var old Permissions
	if err := json.Unmarshal([]byte(`{"feedback":true,"sessions":true,"launcher":true}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Archive {
		t.Fatal("缺省必须是 false")
	}
	raw, err := json.Marshal(Permissions{Feedback: true, Archive: true})
	if err != nil {
		t.Fatal(err)
	}
	var back Permissions
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Archive || !back.Feedback {
		t.Fatalf("往返之后丢了字段：%s -> %+v", raw, back)
	}
	v, err := Permissions{Archive: true}.Value()
	if err != nil {
		t.Fatal(err)
	}
	var scanned Permissions
	if err := scanned.Scan(v); err != nil {
		t.Fatal(err)
	}
	if !scanned.Archive {
		t.Fatalf("Value/Scan 往返丢了 archive：%+v", scanned)
	}
}

// 能力 URL 凭据（令牌写在网址里，泄露即口令泄露）不能带「项目归档导出」。
func TestCapabilityCredentialCannotCarryArchive(t *testing.T) {
	ok := MCPCredential{Capability: true, Permissions: Permissions{Terminal: true}, TerminalHosts: StringList{"RM-AAAA"}}
	if p := ok.CapabilityProblem(); p != "" {
		t.Fatalf("普通的能力 URL 凭据应合规: %s", p)
	}
	bad := ok
	bad.Permissions.Archive = true
	if p := bad.CapabilityProblem(); p == "" {
		t.Fatal("带「项目归档导出」的能力 URL 凭据必须被拒绝")
	}
	plain := MCPCredential{Permissions: Permissions{Feedback: true, Archive: true}}
	if p := plain.CapabilityProblem(); p != "" {
		t.Fatalf("普通凭据不受能力 URL 约束: %s", p)
	}
}

func TestUintListRoundTrip(t *testing.T) {
	var empty UintList
	v, err := empty.Value()
	if err != nil || v != "" {
		t.Fatalf("空列表应存空串：%v %v", v, err)
	}
	var back UintList
	if err := back.Scan(""); err != nil || back != nil {
		t.Fatalf("空串应读成 nil：%v %v", back, err)
	}
	if err := back.Scan(nil); err != nil || back != nil {
		t.Fatalf("NULL 应读成 nil：%v %v", back, err)
	}

	in := UintList{3, 1, 20}
	v, err = in.Value()
	if err != nil {
		t.Fatal(err)
	}
	if string(v.([]byte)) != "[3,1,20]" {
		t.Fatalf("存成 JSON 文本：%s", v)
	}
	var out UintList
	if err := out.Scan(v); err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[0] != 3 || out[1] != 1 || out[2] != 20 {
		t.Fatalf("往返不一致：%v", out)
	}
	if err := out.Scan([]byte("[1,")); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
	if err := out.Scan(42); err == nil {
		t.Fatal("不支持的类型应报错")
	}
	if err := out.Scan(`["a"]`); err == nil {
		t.Fatal("非整数应报错")
	}
	if err := out.Scan(`[-1]`); err == nil {
		t.Fatal("负数应报错（编号是正整数）")
	}
	if !in.Contains(20) || in.Contains(2) || (UintList)(nil).Contains(1) {
		t.Fatal("Contains 不对")
	}
}

func TestMCPCredentialJSONCarriesArchiveProjects(t *testing.T) {
	raw, err := json.Marshal(MCPCredential{Name: "backup", Permissions: Permissions{Archive: true}, ArchiveProjects: UintList{2, 5}})
	if err != nil {
		t.Fatal(err)
	}
	var back MCPCredential
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Permissions.Archive || len(back.ArchiveProjects) != 2 || back.ArchiveProjects[1] != 5 {
		t.Fatalf("往返丢了归档设置：%s -> %+v", raw, back)
	}
}
