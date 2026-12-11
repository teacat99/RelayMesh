//go:build linux

package supervise

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// 看护在本进程里跑，继承的就是测试进程的环境：先把数据目录变量定到已知状态，免得被开发机上的环境带偏。
// 子进程把它看到的变量值写进文件，测试读文件核对。
func echoDataDirScript(out string) string {
	return fmt.Sprintf("echo \"[$%s]\" >> '%s'; exec sleep 300", DataDirEnv, out)
}

func TestRunPassesManifestDataDirToChild(t *testing.T) {
	t.Setenv(DataDirEnv, "")
	out := scratchFile(t)
	i := newInstance(t, echoDataDirScript(out))
	i.m.DataDir = i.path("data")
	i.write(t)
	startRun(t, i, fastOpts)

	want := "[" + i.m.DataDir + "]"
	waitFor(t, 5*time.Second, "子进程看到清单里的数据目录", func() bool { return countLines(out, want) == 1 })
	if log := i.logText(t); !strings.Contains(log, "数据目录按清单设为 "+i.m.DataDir) {
		t.Errorf("日志里应写明数据目录来自清单：\n%s", log)
	}
}

// 身份由清单决定，不由「谁启动的看护」决定：看护的环境里没有变量，也要给子进程补上。
func TestRunPassesManifestDataDirWhenVariableIsUnset(t *testing.T) {
	t.Setenv(DataDirEnv, "x") // 先用 t.Setenv 登记「测试结束时还原」，再真正删掉
	if err := os.Unsetenv(DataDirEnv); err != nil {
		t.Fatal(err)
	}
	out := scratchFile(t)
	i := newInstance(t, echoDataDirScript(out))
	i.m.DataDir = i.path("data")
	i.write(t)
	startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "子进程看到清单里的数据目录", func() bool { return countLines(out, "["+i.m.DataDir+"]") == 1 })
}

func TestRunKeepsExplicitDataDirVariable(t *testing.T) {
	t.Setenv(DataDirEnv, "/explicit")
	out := scratchFile(t)
	i := newInstance(t, echoDataDirScript(out))
	i.m.DataDir = i.path("data")
	i.write(t)
	startRun(t, i, fastOpts)

	waitFor(t, 5*time.Second, "子进程看到启动者给的目录", func() bool { return countLines(out, "[/explicit]") == 1 })
	log := i.logText(t)
	for _, want := range []string{"/explicit", i.m.DataDir, "按环境变量走"} {
		if !strings.Contains(log, want) {
			t.Errorf("环境变量与清单不一致时日志里应有 %q：\n%s", want, log)
		}
	}
}

func TestRunLeavesEnvironmentAloneWithoutManifestDataDir(t *testing.T) {
	t.Setenv(DataDirEnv, "/explicit")
	out := scratchFile(t)
	i := newInstance(t, echoDataDirScript(out)) // 清单没有 data_dir
	startRun(t, i, fastOpts)

	waitFor(t, 5*time.Second, "子进程照常继承环境", func() bool { return countLines(out, "[/explicit]") == 1 })
	if log := i.logText(t); strings.Contains(log, "数据目录") {
		t.Errorf("清单没有数据目录时日志里不该说数据目录：\n%s", log)
	}
}

// 重新安装之后清单里的数据目录变了：请求重启后，下一个子进程按新的目录拉起（看护每次拉起前都重新读清单）。
func TestRunRestartFollowsManifestDataDirChange(t *testing.T) {
	t.Setenv(DataDirEnv, "")
	out := scratchFile(t)
	i := newInstance(t, echoDataDirScript(out))
	i.m.DataDir = i.path("data-a")
	i.write(t)
	startRun(t, i, fastOpts)
	waitFor(t, 5*time.Second, "第一个子进程用 A", func() bool { return countLines(out, "["+i.m.DataDir+"]") == 1 && Check(i.ref).ChildAlive })
	old := Check(i.ref).ChildPID

	dirB := i.path("data-b")
	i.m.DataDir = dirB
	i.write(t)
	if err := Restart(i.ref); err != nil {
		t.Fatal(err)
	}
	if !WaitChildChange(i.ref, old, 5*time.Second) {
		t.Fatalf("请求重启后应换成新的子进程：%s", Check(i.ref).Describe(time.Now()))
	}
	waitFor(t, 5*time.Second, "第二个子进程用 B", func() bool { return countLines(out, "["+dirB+"]") == 1 })
}
