package guiwake

import (
	"fmt"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 就绪度评估（Hub 侧，termproto.EvaluateNewReadiness，只看 probe 摘要）必须与新建流程真正用的前置检查（newPrecheck，
// 看完整快照）给出同一个结论：就绪 ⇔ 前置检查全过；不就绪时第一个红灯的错误码 = newPrecheck 返回的错误码。
// 这里把相关维度的全部组合各跑一遍，并且让摘要走一遍真实的净化路径（Hub 收到的就是净化后的值）。
func TestReadinessMatchesNewPrecheck(t *testing.T) {
	const repo = "repo:github.com/owner/project"
	sel := DefaultSelectors()

	type groups struct {
		name   string
		repos  func(newAgents, newEnabled int) []snapRepo
		varies bool // 是否随按钮个数变化
	}
	other := snapRepo{Repo: "repo:github.com/owner/other", Rows: 2, NewAgents: 1, NewEnabled: 1}
	cases := []groups{
		{"没有分组", func(int, int) []snapRepo { return []snapRepo{other} }, false},
		{"一个分组", func(a, e int) []snapRepo {
			return []snapRepo{other, {Repo: repo, Rows: 3, NewAgents: a, NewEnabled: e}}
		}, true},
		{"大小写不同的一个分组", func(a, e int) []snapRepo {
			return []snapRepo{{Repo: "REPO:GITHUB.COM/OWNER/PROJECT", Rows: 3, NewAgents: a, NewEnabled: e}}
		}, true},
		{"分组出现两次", func(a, e int) []snapRepo {
			g := snapRepo{Repo: repo, Rows: 1, NewAgents: a, NewEnabled: e}
			return []snapRepo{g, g}
		}, false},
	}

	total := 0
	for _, sidebars := range []int{0, 1, 2} {
		for _, gc := range cases {
			for _, newAgents := range []int{0, 1, 2} {
				for _, newEnabled := range []int{0, 1} {
					if newEnabled > newAgents {
						continue
					}
					for _, blockers := range []int{0, 1} {
						for _, selected := range []int{0, 1, 2} {
							for _, draft := range []bool{false, true} {
								for _, orphans := range []int{0, 1, 2} {
									name := fmt.Sprintf("sidebars=%d/%s/按钮=%d可用=%d/对话框=%d/选中=%d/草稿=%v/残留=%d",
										sidebars, gc.name, newAgents, newEnabled, blockers, selected, draft, orphans)
									s := &snapshot{Sidebars: sidebars, Blockers: blockers, Repos: gc.repos(newAgents, newEnabled)}
									s.Rows = []snapRow{{ID: "r1", Repo: repo, State: "Completed"}, {ID: "r2", Repo: repo, State: "In progress"}}
									for i := 0; i < selected; i++ {
										s.Rows[i].Selected = true
									}
									// 草稿只放在第一个选中行的输入框里；没有选中行时它是后台会话的草稿，不算前台
									s.Editors = []snapEditor{{ID: "r1", Shell: "r1", Visible: true, Draft: draft}, {ID: "r2", Shell: "r2", Visible: true}}
									for i := 0; i < orphans; i++ {
										s.Editors = append(s.Editors, snapEditor{ID: "", Shell: fmt.Sprintf("n%d", i), Visible: true})
									}
									// 不可见的无编号输入框不算残留
									s.Editors = append(s.Editors, snapEditor{ID: "", Shell: "hidden", Visible: false})

									wantCode, _ := s.newPrecheck(repo)
									probe := termproto.GuiRes{Outcome: termproto.GuiOutcomeRead, Probe: probeOf(s, sel, 1, "Chrome/148", "")}.Sanitized().Probe
									if probe == nil {
										t.Fatalf("%s: 净化后快照丢了", name)
									}
									got := termproto.EvaluateNewReadiness(probe, "", repo)
									total++
									if wantCode == "" {
										if !got.Ready || got.FirstFail() != nil {
											t.Fatalf("%s: 前置检查全过，就绪度却是 %+v", name, got.Items)
										}
										continue
									}
									ff := got.FirstFail()
									if got.Ready || ff == nil {
										t.Fatalf("%s: 前置检查拒绝（%s），就绪度却是就绪/无红灯 %+v", name, wantCode, got.Items)
									}
									if ff.Code != wantCode {
										t.Fatalf("%s: 前置检查返回 %s，就绪度第一个红灯是 %s（%s）\n%+v", name, wantCode, ff.Code, ff.ID, got.Items)
									}
									// 未知项只允许出现在「前面一项没过」的后面：红灯之前不能有未知
									for _, it := range got.Items {
										if it.ID == ff.ID {
											break
										}
										if it.State != termproto.ReadyOK {
											t.Fatalf("%s: 第一个红灯 %s 之前有非通过项 %+v", name, ff.ID, it)
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if total < 500 {
		t.Fatalf("组合数异常：%d", total)
	}
}

// probe 摘要里与就绪度相关的字段：Level、ReposTotal、Running、NewEnabled 与两项新自检。
func TestProbeOfReadinessFacts(t *testing.T) {
	sel := DefaultSelectors()
	s := &snapshot{
		Sidebars: 1,
		Rows: []snapRow{
			{ID: "r1", Repo: "repo:a", State: sel.StateRunning, Selected: true},
			{ID: "r2", Repo: "repo:a", State: sel.StateDone},
			{ID: "r3", Repo: "repo:b", State: sel.StateRunning},
		},
		Repos:   []snapRepo{{Repo: "repo:a", Rows: 2, NewAgents: 1, NewEnabled: 1}, {Repo: "repo:b", Rows: 1, NewAgents: 1, NewEnabled: 0}},
		Editors: []snapEditor{{ID: "r1", Shell: "r1", Visible: true, Draft: true}, {ID: "", Shell: "n", Visible: true}},
	}
	p := probeOf(s, sel, 1, "Chrome/148", "r2") // 只看某一行时，Running 仍按全部行统计
	if p.Level != termproto.GuiProbeLevel || p.ReposTotal != 2 || p.Running != 2 {
		t.Errorf("level=%d repos_total=%d running=%d", p.Level, p.ReposTotal, p.Running)
	}
	if len(p.Repos) != 2 || p.Repos[0].NewEnabled != 1 || p.Repos[1].NewEnabled != 0 {
		t.Errorf("NewEnabled 没带上: %+v", p.Repos)
	}
	got := map[string]int{}
	for _, c := range p.Checks {
		got[c.Name] = c.Got
	}
	if got["orphan_editors"] != 1 || got["foreground_draft"] != 1 {
		t.Errorf("两项新自检不对: %+v", p.Checks)
	}
	for _, c := range p.Checks {
		if (c.Name == "orphan_editors" || c.Name == "foreground_draft") && (c.OK || c.Want != "=0") {
			t.Errorf("自检 %s 应期望 =0 且此刻不通过: %+v", c.Name, c)
		}
	}

	clean := probeOf(&snapshot{Sidebars: 1}, sel, 1, "Chrome/148", "")
	for _, c := range clean.Checks {
		if (c.Name == "orphan_editors" || c.Name == "foreground_draft") && (!c.OK || c.Got != 0) {
			t.Errorf("干净的页面上 %s 应通过: %+v", c.Name, c)
		}
	}
	if len(clean.Checks) > termproto.MaxGuiProbeChecks {
		t.Errorf("自检条数 %d 超过上限 %d：新增自检会被截断", len(clean.Checks), termproto.MaxGuiProbeChecks)
	}
}
