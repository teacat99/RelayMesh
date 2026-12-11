package termproto

import (
	"encoding/json"
	"strings"
	"testing"
)

// Run.KillGraceMS（#408）：Hub 给「收尾要几秒」的运行（Cursor SDK 垫片）更长的取消宽限。
// 它必须向后兼容：没有它的帧（CLI 运行、旧 Hub）一个字节都不变，旧的 Agent / 守护进程读到它也只是忽略。

func TestRunKillGraceIsOmittedWhenZero(t *testing.T) {
	b, err := json.Marshal(Run{T: TRun, ID: strings.Repeat("a", 32), Cmd: "echo hi"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "kill_grace_ms") {
		t.Errorf("没设宽限的 run 帧不该带这个字段（旧帧要保持原样）：%s", b)
	}
}

func TestRunKillGraceRoundTrips(t *testing.T) {
	in := Run{T: TRun, ID: strings.Repeat("b", 32), Cmd: "x", TimeoutSec: 30, KillGraceMS: 20000}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"kill_grace_ms":20000`) {
		t.Errorf("线上的字段名应是 kill_grace_ms：%s", b)
	}
	var out Run
	if err := json.Unmarshal(b, &out); err != nil || out != in {
		t.Errorf("往返不一致：%+v / %v", out, err)
	}
}

// 旧版 Agent / 守护进程的 Run 里没有这个字段：新 Hub 的帧照样能解（encoding/json 忽略未知字段，线路上没有任何一处用 DisallowUnknownFields）。
func TestOldRunReaderIgnoresKillGrace(t *testing.T) {
	type legacyRun struct {
		T          string `json:"t"`
		ID         string `json:"id"`
		Cmd        string `json:"cmd"`
		Shell      string `json:"shell,omitempty"`
		Cwd        string `json:"cwd,omitempty"`
		TimeoutSec int    `json:"timeout_sec,omitempty"`
	}
	b, err := json.Marshal(Run{T: TRun, ID: strings.Repeat("c", 32), Cmd: "echo", TimeoutSec: 5, KillGraceMS: 20000})
	if err != nil {
		t.Fatal(err)
	}
	var old legacyRun
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatalf("旧读取方应当忽略未知字段：%v", err)
	}
	if old.Cmd != "echo" || old.TimeoutSec != 5 {
		t.Errorf("其余字段应原样读到：%+v", old)
	}
}

func TestMaxRunKillGraceIsSane(t *testing.T) {
	if MaxRunKillGraceMS < 1000 || MaxRunKillGraceMS > 10*60*1000 {
		t.Errorf("MaxRunKillGraceMS = %d：宽限应当是几秒到几分钟的量级", MaxRunKillGraceMS)
	}
}
