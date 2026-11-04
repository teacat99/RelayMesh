package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

const guiHost2 = "RM-Z21W-P71C-T4WR-8HN8"

func guiTarget(id, wf string) GuiWakeTarget {
	return GuiWakeTarget{ID: id, WorkflowID: wf, Host: launcherHost, Repo: "repo:github.com/teacat99/relaymesh-private", TextMode: GuiTextTemplate}
}

func TestGuiWakeConfig_RoundTripAndNormalize(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	got, err := st.GetGuiWakeConfig(ctx)
	if err != nil || got.Targets == nil || len(got.Targets) != 0 || got.Default != nil {
		t.Fatalf("从未保存过应返回空配置（Targets 不是 nil）: %+v err=%v", got, err)
	}

	in := GuiWakeConfig{
		Targets: []GuiWakeTarget{
			{ID: "  t1 ", WorkflowID: " relaymesh-continuation ", Host: " " + launcherHost + " ", Repo: " repo:github.com/a/b ", TextMode: ""},
			{ID: "t2", WorkflowID: "other", Host: guiHost2, TextMode: " PLAIN "},
		},
		Default: &GuiWakeDefault{Host: guiHost2},
	}
	saved, err := st.PutGuiWakeConfig(ctx, in)
	if err != nil {
		t.Fatalf("保存: %v", err)
	}
	if in.Targets[0].ID != "  t1 " || in.Default.TextMode != "" {
		t.Fatalf("保存不应改动调用方的数据: %+v", in)
	}
	want0 := GuiWakeTarget{ID: "t1", WorkflowID: "relaymesh-continuation", Host: launcherHost, Repo: "repo:github.com/a/b", TextMode: GuiTextTemplate}
	if saved.Targets[0] != want0 || saved.Targets[1].TextMode != GuiTextPlain || saved.Targets[1].Repo != "" {
		t.Fatalf("规整结果不对: %+v", saved.Targets)
	}
	if saved.Default == nil || saved.Default.Host != guiHost2 || saved.Default.TextMode != GuiTextTemplate {
		t.Fatalf("默认目标规整结果不对: %+v", saved.Default)
	}

	again, err := st.GetGuiWakeConfig(ctx)
	if err != nil || len(again.Targets) != 2 || again.Targets[0] != want0 || again.Default == nil || *again.Default != *saved.Default {
		t.Fatalf("读回应与保存结果一致: %+v err=%v", again, err)
	}

	// 整份覆盖：去掉默认目标、只留一条。
	if _, err = st.PutGuiWakeConfig(ctx, GuiWakeConfig{Targets: []GuiWakeTarget{guiTarget("only", "wf")}}); err != nil {
		t.Fatalf("覆盖: %v", err)
	}
	again, _ = st.GetGuiWakeConfig(ctx)
	if len(again.Targets) != 1 || again.Targets[0].ID != "only" || again.Default != nil {
		t.Fatalf("覆盖应整份替换: %+v", again)
	}
}

func TestGuiWakeConfig_ValidationRejectsAndDoesNotWrite(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	keep := GuiWakeConfig{Targets: []GuiWakeTarget{guiTarget("keep", "keep-wf")}}
	if _, err := st.PutGuiWakeConfig(ctx, keep); err != nil {
		t.Fatalf("准备: %v", err)
	}

	many := make([]GuiWakeTarget, MaxGuiWakeTargets+1)
	for i := range many {
		many[i] = guiTarget(fmt.Sprintf("t%d", i), fmt.Sprintf("wf-%d", i))
	}
	mut := func(f func(*GuiWakeTarget)) GuiWakeConfig {
		t := guiTarget("t1", "wf1")
		f(&t)
		return GuiWakeConfig{Targets: []GuiWakeTarget{t}}
	}
	cases := []struct {
		name string
		cfg  GuiWakeConfig
	}{
		{"编号为空", mut(func(t *GuiWakeTarget) { t.ID = "" })},
		{"编号含空格", mut(func(t *GuiWakeTarget) { t.ID = "a b" })},
		{"编号太长", mut(func(t *GuiWakeTarget) { t.ID = strings.Repeat("a", 41) })},
		{"工作流为空", mut(func(t *GuiWakeTarget) { t.WorkflowID = "  " })},
		{"工作流太长", mut(func(t *GuiWakeTarget) { t.WorkflowID = strings.Repeat("流", MaxGuiWakeWorkflowRunes+1) })},
		{"工作流含换行", mut(func(t *GuiWakeTarget) { t.WorkflowID = "a\nb" })},
		{"主机不是机器码", mut(func(t *GuiWakeTarget) { t.Host = "my-windows-box" })},
		{"主机为空", mut(func(t *GuiWakeTarget) { t.Host = "" })},
		{"仓库没有前缀", mut(func(t *GuiWakeTarget) { t.Repo = "github.com/a/b" })},
		{"仓库只有前缀", mut(func(t *GuiWakeTarget) { t.Repo = "repo:" })},
		{"仓库含空白", mut(func(t *GuiWakeTarget) { t.Repo = "repo:github.com/a /b" })},
		{"仓库太长", mut(func(t *GuiWakeTarget) { t.Repo = "repo:" + strings.Repeat("a", 200) })},
		{"文字来源不认识", mut(func(t *GuiWakeTarget) { t.TextMode = "script" })},
		{"编号重复", GuiWakeConfig{Targets: []GuiWakeTarget{guiTarget("dup", "a"), guiTarget("dup", "b")}}},
		{"一个工作流两个目标", GuiWakeConfig{Targets: []GuiWakeTarget{guiTarget("a", "same"), guiTarget("b", "same")}}},
		{"条目太多", GuiWakeConfig{Targets: many}},
		{"默认目标主机不对", GuiWakeConfig{Default: &GuiWakeDefault{Host: "nope"}}},
		{"默认目标仓库不对", GuiWakeConfig{Default: &GuiWakeDefault{Host: launcherHost, Repo: "x"}}},
		{"默认目标文字来源不对", GuiWakeConfig{Default: &GuiWakeDefault{Host: launcherHost, TextMode: "x"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := st.PutGuiWakeConfig(ctx, c.cfg)
			if !errors.Is(err, ErrInvalidGuiWake) {
				t.Fatalf("应拒绝并返回 ErrInvalidGuiWake: %v", err)
			}
			got, gerr := st.GetGuiWakeConfig(ctx)
			if gerr != nil || len(got.Targets) != 1 || got.Targets[0].ID != "keep" {
				t.Fatalf("校验失败不应改动已有配置: %+v err=%v", got, gerr)
			}
		})
	}

	// 上限刚好 50 条是合法的。
	if _, err := st.PutGuiWakeConfig(ctx, GuiWakeConfig{Targets: many[:MaxGuiWakeTargets]}); err != nil {
		t.Fatalf("恰好 %d 条应合法: %v", MaxGuiWakeTargets, err)
	}
	// 续聊用的目标可以不填仓库；默认目标也可以没有仓库。
	if _, err := st.PutGuiWakeConfig(ctx, GuiWakeConfig{
		Targets: []GuiWakeTarget{{ID: "r", WorkflowID: "wf", Host: launcherHost}},
		Default: &GuiWakeDefault{Host: guiHost2},
	}); err != nil {
		t.Fatalf("不填仓库应合法: %v", err)
	}
}

func TestGuiWakeConfig_ResolvePrefersTheDedicatedTarget(t *testing.T) {
	cfg := GuiWakeConfig{
		Targets: []GuiWakeTarget{
			{ID: "t1", WorkflowID: "wf-a", Host: launcherHost, Repo: "repo:x/y", TextMode: GuiTextPlain},
			{ID: "t2", WorkflowID: "wf-b", Host: guiHost2},
		},
		Default: &GuiWakeDefault{Host: guiHost2, Repo: "repo:d/d"},
	}
	cases := []struct {
		wf   string
		want ResolvedGuiTarget
		ok   bool
	}{
		{"wf-a", ResolvedGuiTarget{Host: launcherHost, Repo: "repo:x/y", TextMode: GuiTextPlain, Source: "t1"}, true},
		{" wf-a ", ResolvedGuiTarget{Host: launcherHost, Repo: "repo:x/y", TextMode: GuiTextPlain, Source: "t1"}, true},
		{"wf-b", ResolvedGuiTarget{Host: guiHost2, TextMode: GuiTextTemplate, Source: "t2"}, true}, // 专属目标没填仓库：不借用默认目标的仓库
		{"unknown", ResolvedGuiTarget{Host: guiHost2, Repo: "repo:d/d", TextMode: GuiTextTemplate, Source: "default"}, true},
		{"", ResolvedGuiTarget{Host: guiHost2, Repo: "repo:d/d", TextMode: GuiTextTemplate, Source: "default"}, true},
		{"WF-A", ResolvedGuiTarget{Host: guiHost2, Repo: "repo:d/d", TextMode: GuiTextTemplate, Source: "default"}, true}, // 工作流编号区分大小写
	}
	for _, c := range cases {
		got, ok := cfg.Resolve(c.wf)
		if ok != c.ok || got != c.want {
			t.Errorf("Resolve(%q) = %+v,%v 期望 %+v,%v", c.wf, got, ok, c.want, c.ok)
		}
	}
	noDefault := GuiWakeConfig{Targets: cfg.Targets}
	if got, ok := noDefault.Resolve("unknown"); ok {
		t.Errorf("没有默认目标时，没有专属目标的工作流应解析不到: %+v", got)
	}
	if got, ok := (GuiWakeConfig{Default: &GuiWakeDefault{}}).Resolve("x"); ok {
		t.Errorf("默认目标没有主机等于没有: %+v", got)
	}
}

func TestGuiWakeConfig_DecodeToleratesBrokenArchives(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	put := func(raw string) {
		t.Helper()
		if err := st.db.Save(&model.SystemSetting{Key: GuiWakeTargetsKey, Value: raw, UpdatedAt: time.Now()}).Error; err != nil {
			t.Fatalf("写入存档: %v", err)
		}
	}

	put("not json")
	if got, err := st.GetGuiWakeConfig(ctx); err != nil || got.Targets == nil || len(got.Targets) != 0 || got.Default != nil {
		t.Fatalf("损坏的存档应按空配置处理: %+v err=%v", got, err)
	}

	good := guiTarget("ok", "wf-ok")
	bad := []GuiWakeTarget{
		{ID: "bad host", WorkflowID: "x", Host: launcherHost},
		{ID: "b2", WorkflowID: "x", Host: "nope"},
		{ID: "b3", WorkflowID: "wf-ok", Host: launcherHost}, // 与 ok 争同一个工作流：后来者丢掉
		{ID: "ok", WorkflowID: "y", Host: launcherHost},     // 编号重复
		{ID: "b5", WorkflowID: "y", Host: launcherHost, Repo: "oops"},
	}
	raw, _ := json.Marshal(GuiWakeConfig{
		Targets: append(append([]GuiWakeTarget{good}, bad...), guiTarget("ok2", "wf-ok2")),
		Default: &GuiWakeDefault{Host: "bad"},
	})
	put(string(raw))
	got, err := st.GetGuiWakeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(got.Targets))
	for _, tg := range got.Targets {
		ids = append(ids, tg.ID)
	}
	if strings.Join(ids, ",") != "ok,ok2" || got.Default != nil {
		t.Fatalf("不合法 / 重复的条目应逐条丢掉，合法的保留: %v default=%+v", ids, got.Default)
	}

	// 超出上限的截断：只保留前 MaxGuiWakeTargets 条。
	over := make([]GuiWakeTarget, MaxGuiWakeTargets+5)
	for i := range over {
		over[i] = guiTarget(fmt.Sprintf("t%d", i), fmt.Sprintf("wf-%d", i))
	}
	raw, _ = json.Marshal(GuiWakeConfig{Targets: over})
	put(string(raw))
	if got, _ = st.GetGuiWakeConfig(ctx); len(got.Targets) != MaxGuiWakeTargets || got.Targets[MaxGuiWakeTargets-1].ID != fmt.Sprintf("t%d", MaxGuiWakeTargets-1) {
		t.Fatalf("超出上限应截断到 %d 条: %d", MaxGuiWakeTargets, len(got.Targets))
	}
}
