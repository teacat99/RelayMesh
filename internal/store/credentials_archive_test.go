package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 「项目归档导出」位（#272）没有「默认全部项目」的含义：打开权限位就必须同时给出允许导出的项目。

func TestNormalizeArchiveProjects(t *testing.T) {
	got, err := NormalizeArchiveProjects([]uint{7, 3, 7, 12, 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != 3 || got[1] != 7 || got[2] != 12 {
		t.Fatalf("应去重并升序：%v", got)
	}
	if got, err := NormalizeArchiveProjects(nil); err != nil || got != nil {
		t.Fatalf("空列表应归一化为 nil：%#v %v", got, err)
	}
	if _, err := NormalizeArchiveProjects([]uint{3, 0}); err == nil {
		t.Fatal("0 不是合法的项目编号")
	}
	many := make([]uint, 0, CredentialMaxArchiveProjects+1)
	for i := 1; i <= CredentialMaxArchiveProjects+1; i++ {
		many = append(many, uint(i))
	}
	if _, err := NormalizeArchiveProjects(many); err == nil {
		t.Fatalf("超过 %d 个必须被拒绝", CredentialMaxArchiveProjects)
	}
	if _, err := NormalizeArchiveProjects(many[:CredentialMaxArchiveProjects]); err != nil {
		t.Fatalf("恰好 %d 个应通过：%v", CredentialMaxArchiveProjects, err)
	}
}

func TestSanitizeCredentialUpdatesArchiveProjects(t *testing.T) {
	// 与 JSON 解码得到的形状一致：[]any 里是 float64。
	var body map[string]any
	if err := json.Unmarshal([]byte(`{"archive_projects":[5,2,5]}`), &body); err != nil {
		t.Fatal(err)
	}
	out, err := SanitizeCredentialUpdates(body)
	if err != nil {
		t.Fatal(err)
	}
	list, ok := out["archive_projects"].(model.UintList)
	if !ok || len(list) != 2 || list[0] != 2 || list[1] != 5 {
		t.Fatalf("应归一化为 UintList{2,5}：%#v", out["archive_projects"])
	}
	// null 与空数组都表示清空。
	for _, raw := range []string{`{"archive_projects":null}`, `{"archive_projects":[]}`} {
		var b map[string]any
		_ = json.Unmarshal([]byte(raw), &b)
		out, err := SanitizeCredentialUpdates(b)
		if err != nil {
			t.Fatalf("%s：%v", raw, err)
		}
		if l, ok := out["archive_projects"].(model.UintList); !ok || len(l) != 0 {
			t.Fatalf("%s 应得到空的 UintList：%#v", raw, out["archive_projects"])
		}
	}
	for _, raw := range []string{
		`{"archive_projects":["3"]}`, `{"archive_projects":[1.5]}`, `{"archive_projects":[-2]}`, `{"archive_projects":[0]}`,
		`{"archive_projects":"3"}`, `{"archive_projects":{"a":1}}`, `{"archive_projects":[true]}`, `{"archive_projects":[1e12]}`, `{"archive_projects":[[1]]}`,
	} {
		var b map[string]any
		_ = json.Unmarshal([]byte(raw), &b)
		if _, err := SanitizeCredentialUpdates(b); err == nil {
			t.Errorf("%s 必须被拒绝", raw)
		}
	}
}

func TestArchiveBitRequiresProjectsOnCreateAndUpdate(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	// 创建：打开权限位却没有项目 -> 拒绝（不论是否带了别的权限）。
	if err := st.CreateCredential(ctx, &model.MCPCredential{Name: "arc-noproj", Permissions: model.Permissions{Archive: true}}); err == nil {
		t.Fatal("没有项目的归档权限不得创建")
	}
	if err := st.CreateCredential(ctx, &model.MCPCredential{Name: "arc-noproj2", Permissions: model.Permissions{Archive: true, Feedback: true}, ArchiveProjects: model.UintList{}}); err == nil {
		t.Fatal("空名单同样不得创建")
	}
	// 创建：给了项目 -> 通过，归一化后往返。
	ok := &model.MCPCredential{Name: "arc-ok", Permissions: model.Permissions{Archive: true}, ArchiveProjects: model.UintList{9, 4, 9}}
	if err := st.CreateCredential(ctx, ok); err != nil {
		t.Fatalf("带项目的归档权限应通过：%v", err)
	}
	got, err := st.GetCredential(ctx, ok.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Permissions.Archive || len(got.ArchiveProjects) != 2 || got.ArchiveProjects[0] != 4 || got.ArchiveProjects[1] != 9 {
		t.Fatalf("名单未按归一化后的值往返：%+v", got)
	}
	viaToken, err := st.FindCredentialByToken(ctx, got.Token)
	if err != nil || viaToken == nil || !viaToken.ArchiveProjects.Contains(9) {
		t.Fatalf("按令牌取出的凭据也应带名单：%+v %v", viaToken, err)
	}
	// 没有这一位时名单只是被保留的设置。
	kept := &model.MCPCredential{Name: "arc-kept", Permissions: model.Permissions{Feedback: true}, ArchiveProjects: model.UintList{1}}
	if err := st.CreateCredential(ctx, kept); err != nil {
		t.Fatalf("没有权限位时名单不受限制：%v", err)
	}

	// 更新：清空名单但权限位仍开着 -> 拒绝。
	if _, err := st.UpdateCredential(ctx, ok.ID, map[string]any{"archive_projects": []any{}}); err == nil {
		t.Fatal("权限位仍开着时不得清空项目名单")
	}
	if _, err := st.UpdateCredential(ctx, ok.ID, map[string]any{"archive_projects": nil}); err == nil {
		t.Fatal("null 同样表示清空，应被拒绝")
	}
	if still, _ := st.GetCredential(ctx, ok.ID); len(still.ArchiveProjects) != 2 {
		t.Fatalf("被拒绝的更新不得改动已有数据：%+v", still.ArchiveProjects)
	}
	// 更新：同一次请求里关闭权限位并清空名单 -> 允许。
	off, err := st.UpdateCredential(ctx, ok.ID, map[string]any{"permissions": model.Permissions{}, "archive_projects": []any{}})
	if err != nil {
		t.Fatalf("关闭权限位后可以清空名单：%v", err)
	}
	if off.Permissions.Archive || len(off.ArchiveProjects) != 0 {
		t.Fatalf("更新结果不符：%+v", off)
	}
	// 更新：没有名单时打开权限位 -> 拒绝；同时给出名单 -> 允许。
	if _, err := st.UpdateCredential(ctx, ok.ID, map[string]any{"permissions": model.Permissions{Archive: true}}); err == nil {
		t.Fatal("没有项目名单时不得打开归档权限")
	}
	on, err := st.UpdateCredential(ctx, ok.ID, map[string]any{"permissions": model.Permissions{Archive: true}, "archive_projects": []any{float64(2)}})
	if err != nil {
		t.Fatalf("同时给出名单应通过：%v", err)
	}
	if !on.Permissions.Archive || len(on.ArchiveProjects) != 1 || on.ArchiveProjects[0] != 2 {
		t.Fatalf("更新结果不符：%+v", on)
	}
	// 收窄（换成更少的项目）与无关更新都不受影响。
	if _, err := st.UpdateCredential(ctx, on.ID, map[string]any{"archive_projects": []any{float64(2), float64(3)}}); err != nil {
		t.Fatalf("改名单应通过：%v", err)
	}
	if _, err := st.UpdateCredential(ctx, on.ID, map[string]any{"note": "unrelated"}); err != nil {
		t.Fatalf("无关更新不应被拦截：%v", err)
	}
	// 已经开着权限位的凭据，改别的权限位也不会因为名单被误拦。
	if _, err := st.UpdateCredential(ctx, on.ID, map[string]any{"permissions": model.Permissions{Archive: true, Feedback: true}}); err != nil {
		t.Fatalf("名单仍在时改其他权限位应通过：%v", err)
	}
}

func TestArchiveBitRequiresStrongToken(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	// 弱令牌（自己指定的短口令）不能带归档权限；终端 / 运行预设一样。
	weak := &model.MCPCredential{Name: "arc-weak", Token: "weak", Permissions: model.Permissions{Archive: true}, ArchiveProjects: model.UintList{1}}
	err := st.CreateCredential(ctx, weak)
	if err == nil || !strings.Contains(err.Error(), "项目归档导出") {
		t.Fatalf("弱令牌带归档权限应被拒绝并指明权限名：%v", err)
	}
	// 没有归档权限的弱令牌不受这条约束。
	plain := &model.MCPCredential{Name: "arc-plain-weak", Token: "weak-but-plain", Permissions: model.Permissions{Feedback: true}}
	if err := st.CreateCredential(ctx, plain); err != nil {
		t.Fatalf("没有敏感权限的弱令牌应可创建：%v", err)
	}
	// 已有弱令牌的凭据后来想打开归档权限 -> 拒绝。
	if _, err := st.UpdateCredential(ctx, plain.ID, map[string]any{"permissions": model.Permissions{Archive: true}, "archive_projects": []any{float64(1)}}); err == nil {
		t.Fatal("弱令牌不得升级出归档权限")
	}
}

func TestCapabilityCredentialRejectsArchive(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	c := &model.MCPCredential{
		Name: "cap-arc", Capability: true,
		Permissions:     model.Permissions{Terminal: true, Archive: true},
		TerminalHosts:   model.StringList{"RM-AAAA"},
		ArchiveProjects: model.UintList{1},
	}
	if err := st.CreateCredential(ctx, c); err == nil {
		t.Fatal("能力 URL 凭据不得带归档权限")
	}
}
