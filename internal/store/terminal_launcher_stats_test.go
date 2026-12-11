package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// CLI 预设的「记录资源占用」开关（#407）：默认关（存档形态一个字节不变）、只属于 CLI 引擎（SDK 规整时清掉）、存取一致、旧存档读成关。

func TestResourceStatsDefaultsOffAndKeepsTheLegacyShape(t *testing.T) {
	cli, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", Engine: "cli", Posture: "force"})
	if err != nil {
		t.Fatal(err)
	}
	if cli.ResourceStats || cli.WantsResourceStats() {
		t.Fatalf("没勾就是关：%+v", cli)
	}
	b, _ := json.Marshal(cli)
	if strings.Contains(string(b), "resource_stats") || string(b) != `{"posture":"force","workflow_id":"w"}` {
		t.Fatalf("没开开关的 CLI 预设，存档形态不该变（也不该带 resource_stats）：%s", b)
	}
	var old HeadlessRun
	if err := json.Unmarshal([]byte(`{"bin":"agent","workflow_id":"w","auto_resume":true}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.ResourceStats || old.WantsResourceStats() {
		t.Fatalf("旧存档（没有这个字段）应读成关：%+v", old)
	}
}

func TestResourceStatsIsKeptForCLIEnginesAndRoundTrips(t *testing.T) {
	for _, engine := range []string{"", "cli", " CLI "} {
		got, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", Engine: engine, ResourceStats: true})
		if err != nil {
			t.Fatalf("engine=%q：%v", engine, err)
		}
		if !got.ResourceStats || !got.WantsResourceStats() || got.Engine != "" || got.SDK != nil {
			t.Fatalf("engine=%q：CLI 预设应保留开关：%+v", engine, got)
		}
		b, _ := json.Marshal(got)
		if string(b) != `{"workflow_id":"w","resource_stats":true}` {
			t.Fatalf("engine=%q：存档形态不对：%s", engine, b)
		}
		var back HeadlessRun
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(back, got) {
			t.Fatalf("存取不一致：\n got %+v\nwant %+v", back, got)
		}
	}
}

// SDK 引擎的资源采样永远在垫片里做，预设里没有这个开关：规整时清掉，免得留着一个不起作用的值，
// 也免得「SDK 预设又勾了 CLI 的采样」让一次运行被量两遍。
func TestResourceStatsIsClearedForSDKEngine(t *testing.T) {
	got, err := NormalizeHeadlessRun(HeadlessRun{WorkflowID: "w", Engine: " SDK ", ResourceStats: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Engine != HeadlessEngineSDK || got.ResourceStats || got.WantsResourceStats() {
		t.Fatalf("SDK 预设不该有资源采样开关：%+v", got)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "resource_stats") {
		t.Fatalf("SDK 预设的存档里不该出现 resource_stats：%s", b)
	}
}

// WantsResourceStats 本身也只认 CLI 引擎：没经过规整的值（或不认识的引擎）不会误报。
func TestWantsResourceStatsIsKeyedOnTheEngine(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  HeadlessRun
		want bool
	}{
		{"CLI 勾了", HeadlessRun{ResourceStats: true}, true},
		{"cli 勾了", HeadlessRun{Engine: HeadlessEngineCLI, ResourceStats: true}, true},
		{"CLI 没勾", HeadlessRun{}, false},
		{"SDK 即使带着开关（没规整）也不算", HeadlessRun{Engine: HeadlessEngineSDK, ResourceStats: true}, false},
		{"不认识的引擎不算", HeadlessRun{Engine: "codex", ResourceStats: true}, false},
	} {
		if got := tc.run.WantsResourceStats(); got != tc.want {
			t.Errorf("%s：WantsResourceStats() = %v，想要 %v", tc.name, got, tc.want)
		}
	}
}
