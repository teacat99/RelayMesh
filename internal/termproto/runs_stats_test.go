package termproto

import (
	"encoding/json"
	"strings"
	"testing"
)

// Run.StatsSec（#407）：Hub 让守护进程在 CLI 运行里采样资源占用（system/rm_stats 行）。
// 它必须向后兼容：没有它的帧（模型发起的运行、旧 Hub、没开开关的预设）一个字节都不变，旧的守护进程读到它也只是忽略。

func TestRunStatsSecIsOmittedWhenZero(t *testing.T) {
	b, err := json.Marshal(Run{T: TRun, ID: strings.Repeat("a", 32), Cmd: "echo hi", TimeoutSec: 30, KillGraceMS: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "stats_sec") {
		t.Errorf("没开采样的 run 帧不该带这个字段（旧帧要保持原样）：%s", b)
	}
}

func TestRunStatsSecRoundTrips(t *testing.T) {
	in := Run{T: TRun, ID: strings.Repeat("b", 32), Cmd: "x", TimeoutSec: 30, StatsSec: 5}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"stats_sec":5`) {
		t.Errorf("线上的字段名应是 stats_sec：%s", b)
	}
	var out Run
	if err := json.Unmarshal(b, &out); err != nil || out != in {
		t.Errorf("往返不一致：%+v / %v", out, err)
	}
}

// 旧版守护进程的 Run 里没有这个字段：新 Hub 的帧照样能解（encoding/json 忽略未知字段，线路上没有任何一处用 DisallowUnknownFields）。
func TestOldRunReaderIgnoresStatsSec(t *testing.T) {
	type legacyRun struct {
		T          string `json:"t"`
		ID         string `json:"id"`
		Cmd        string `json:"cmd"`
		Shell      string `json:"shell,omitempty"`
		Cwd        string `json:"cwd,omitempty"`
		TimeoutSec int    `json:"timeout_sec,omitempty"`
		KillGraceM int    `json:"kill_grace_ms,omitempty"`
	}
	b, err := json.Marshal(Run{T: TRun, ID: strings.Repeat("c", 32), Cmd: "echo", TimeoutSec: 5, KillGraceMS: 1000, StatsSec: 5})
	if err != nil {
		t.Fatal(err)
	}
	var old legacyRun
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatalf("旧读取方应当忽略未知字段：%v", err)
	}
	if old.Cmd != "echo" || old.TimeoutSec != 5 || old.KillGraceM != 1000 {
		t.Errorf("其余字段应原样读到：%+v", old)
	}
}

func TestMaxRunStatsSecIsSane(t *testing.T) {
	if MaxRunStatsSec < 5 || MaxRunStatsSec > 10*60 {
		t.Errorf("MaxRunStatsSec = %d：采样间隔上限应当是几秒到几分钟的量级", MaxRunStatsSec)
	}
}
