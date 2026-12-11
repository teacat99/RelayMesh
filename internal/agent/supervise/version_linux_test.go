package supervise

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// 看护把自己的程序版本写进状态文件（#359 第二期）：升级换了程序文件之后，正在运行的看护仍是启动时的那份程序，
// supervise status 要能把「看护的版本」与「当前程序的版本」比出来，告诉所有者这个看护旧了。

func TestSupervisorRecordsItsProgramVersion(t *testing.T) {
	const tag = "v9.9.9 (rev abc123)"
	i := newInstance(t, "exec sleep 300")
	o := fastOpts
	o.Version = tag
	startRun(t, i, o)

	waitFor(t, 5*time.Second, "看护记下自己的版本", func() bool { return Check(i.ref).Version == tag })
	waitFor(t, 5*time.Second, "日志里写明看护的版本", func() bool { return strings.Contains(i.logText(t), "看护程序版本："+tag) })
	data, err := os.ReadFile(i.ref.StatePath())
	var raw map[string]any
	if err != nil || json.Unmarshal(data, &raw) != nil || raw["version"] != tag {
		t.Fatalf("状态文件里应有 version 字段 %q: %s %v", tag, data, err)
	}
}

func TestSupervisorWithoutAVersionWritesNoneAndStaysQuiet(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	startRun(t, i, fastOpts)
	waitAgent(t, i)

	if st := Check(i.ref); st.Version != "" {
		t.Fatalf("没传版本时不该记录版本: %q", st.Version)
	}
	data, err := os.ReadFile(i.ref.StatePath())
	if err != nil || strings.Contains(string(data), `"version"`) {
		t.Fatalf("没传版本时状态文件里不该有 version 字段（旧程序读到的文件保持原样）: %s %v", data, err)
	}
	if log := i.logText(t); strings.Contains(log, "看护程序版本") {
		t.Fatalf("没传版本时日志里不该有版本行:\n%s", log)
	}
}

func TestStateVersionRoundTripsAndOlderStateFilesStillRead(t *testing.T) {
	ref := Ref{Name: "agent", StateDir: t.TempDir()}
	if err := writeState(ref, State{SupervisorPID: 10, SupervisorStart: 7, Version: "v2.2.0 (rev d1f2c1357e84)"}); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadState(ref)
	if !ok || got.Version != "v2.2.0 (rev d1f2c1357e84)" {
		t.Fatalf("版本应能读回: %+v ok=%v", got, ok)
	}
	// 比这个功能还早的看护写的状态文件没有 version 字段：照常读出来，版本为空（status 据此说「没有记录版本」）。
	old := fmt.Sprintf(`{"proto":%d,"name":"agent","supervisor_pid":10,"supervisor_start":7}`, stateProto)
	if err := os.WriteFile(ref.StatePath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok = ReadState(ref)
	if !ok || got.Version != "" || got.SupervisorPID != 10 {
		t.Fatalf("旧状态文件应照常读出且版本为空: %+v ok=%v", got, ok)
	}
}
