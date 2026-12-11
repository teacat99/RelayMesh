//go:build unix

package sdkbridge

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 私有临时目录的接线（方案 §15）：每个运行给桥一个状态目录下的私有 TMPDIR；被杀的运行留下的东西由下一个抢到名额的运行清掉；
// 运行结束（含桥崩溃）再清一次。这里全部用假桥验证，假桥的 start 记录里有 tmpdir 与它启动时 TMPDIR 里已有的条目。

func tokenDirsIn(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "cursor-sdk-bridge-") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestRunGivesTheBridgeAPrivateTmpdirAndLeavesNothingBehind(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	start := lab.first("start")
	want := filepath.Join(lab.shimState, "tmp", "scratch-0")
	if got, _ := start["tmpdir"].(string); got != want {
		t.Errorf("桥的 TMPDIR 应是状态目录下的私有目录：%q，想要 %q", got, want)
	}
	if es, _ := start["tmpEntries"].([]any); len(es) != 0 {
		t.Errorf("桥启动时私有目录应是空的：%v", es)
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Errorf("运行结束后私有目录应被清掉：%v", err)
	}
	if _, err := os.Stat(want + ".lock"); err != nil {
		t.Errorf("锁文件应保留（删掉会让两个运行各锁各的 inode）：%v", err)
	}
	// 假桥把令牌目录建在它的 TMPDIR 里：它不该跑到共用的临时目录（这里是实验室的 TMPDIR）去。
	if left := tokenDirsIn(t, lab.tmp); len(left) != 0 {
		t.Errorf("令牌目录不该出现在共用临时目录里：%v", left)
	}
	lab.assertBridgesGone()
}

func TestRunWipesLeftoversOfAKilledRunBeforeStartingTheBridge(t *testing.T) {
	// 上一个运行被 kill -9：它的桥来不及删令牌目录，留在 scratch-0 里。新运行抢到 scratch-0 时第一件事是清空它。
	lab := newRunLab(t, fakebridge.Scenario{})
	left := filepath.Join(lab.shimState, "tmp", "scratch-0", "cursor-sdk-bridge-dead")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(left, "auth-token"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lab.shimState, "tmp", "scratch-0", "model-temp.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	start := lab.first("start")
	if got, _ := start["tmpdir"].(string); got != filepath.Join(lab.shimState, "tmp", "scratch-0") {
		t.Fatalf("应拿到 scratch-0：%q", got)
	}
	if es, _ := start["tmpEntries"].([]any); len(es) != 0 {
		t.Errorf("遗留应在桥启动之前就被扫掉，桥看到的却是：%v", es)
	}
}

func TestRunCleansUpAfterABridgeThatCrashed(t *testing.T) {
	// 假桥 os.Exit 崩溃时来不及删令牌目录（和被 SIGKILL 一样）：它留在私有目录里，Run 返回时被清掉。
	lab := newRunLab(t, scripted(initStep(), assistantStep("崩溃之前"), fakebridge.Step{Crash: 3}))
	if code := lab.run("hi"); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	if lab.first("crash") == nil {
		t.Fatal("假桥应当记下崩溃（否则这个测试没有测到「崩溃留下的东西」）")
	}
	if _, err := os.Stat(filepath.Join(lab.shimState, "tmp", "scratch-0")); !os.IsNotExist(err) {
		t.Errorf("崩溃之后私有目录（连同桥没删的令牌目录）应被清掉：%v", err)
	}
	if left := tokenDirsIn(t, lab.tmp); len(left) != 0 {
		t.Errorf("共用临时目录里不该有令牌目录：%v", left)
	}
	lab.assertBridgesGone()
}

func TestRunFallsBackToTheSystemTmpdirWhenScratchIsUnavailable(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	// 状态目录下的 tmp 是个普通文件：建不出私有目录。运行不能因此失败。
	if err := os.WriteFile(filepath.Join(lab.shimState, "tmp"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if !strings.Contains(lab.errb.String(), "私有临时目录不可用") {
		t.Errorf("应有一行诊断说明退回了系统的临时目录：\n%s", lab.errb.String())
	}
	start := lab.first("start")
	if got, _ := start["tmpdir"].(string); got != lab.tmp {
		t.Errorf("退回后桥的 TMPDIR 应是原来的（实验室的）临时目录：%q，想要 %q", got, lab.tmp)
	}
}

func TestModelsCommandAlsoUsesAPrivateTmpdir(t *testing.T) {
	lab := newRunLab(t, fakebridge.Scenario{})
	var buf bytes.Buffer
	if code := ListModelsText(context.Background(), lab.cfg(""), &buf); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	want := filepath.Join(lab.shimState, "tmp", "scratch-0")
	if got, _ := lab.first("start")["tmpdir"].(string); got != want {
		t.Errorf("models 子命令的桥也该用私有 TMPDIR：%q，想要 %q", got, want)
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Errorf("models 结束后私有目录应被清掉：%v", err)
	}
}

func TestRunSerialRunsReuseTheSameScratchName(t *testing.T) {
	// 名额编号只和「同时在跑的数量」有关：连着跑两次都应拿 scratch-0（目录不会越攒越多）。
	lab := newRunLab(t, fakebridge.Scenario{})
	for i := 0; i < 2; i++ {
		if code := lab.run("hi"); code != ExitOK {
			t.Fatalf("第 %d 次退出码 = %d\n%s", i+1, code, lab.errb.String())
		}
	}
	want := filepath.Join(lab.shimState, "tmp", "scratch-0")
	n := 0
	for _, r := range lab.records() {
		if r["kind"] == "start" {
			n++
			if got, _ := r["tmpdir"].(string); got != want {
				t.Errorf("第 %d 次的 TMPDIR = %q，想要 %q", n, got, want)
			}
		}
	}
	if n != 2 {
		t.Fatalf("应有两次启动：%d", n)
	}
	ents, _ := os.ReadDir(filepath.Join(lab.shimState, "tmp"))
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "scratch-0.lock" {
		t.Errorf("两次运行之后 tmp 下只该剩一个锁文件：%v", names)
	}
}

func TestRunFailedLaunchReleasesTheScratch(t *testing.T) {
	// 桥起不来（可执行文件不存在）：已经抢到的私有目录名额要放回去，下一次运行仍拿 scratch-0，而且没有遗留目录。
	lab := newRunLab(t, fakebridge.Scenario{})
	cfg := lab.cfg("hi")
	cfg.BridgeBin = filepath.Join(lab.dir, "no-such-bridge")
	if code := lab.runCfg(cfg); code != ExitFailure {
		t.Fatalf("退出码 = %d，想要 %d\n%s", code, ExitFailure, lab.errb.String())
	}
	if _, err := os.Stat(filepath.Join(lab.shimState, "tmp", "scratch-0")); !os.IsNotExist(err) {
		t.Errorf("启动失败之后私有目录应被清掉：%v", err)
	}
	lab.out, lab.errb = &syncBuf{}, &syncBuf{}
	if code := lab.run("hi"); code != ExitOK {
		t.Fatalf("第二次退出码 = %d\n%s", code, lab.errb.String())
	}
	if got, _ := lab.first("start")["tmpdir"].(string); got != filepath.Join(lab.shimState, "tmp", "scratch-0") {
		t.Errorf("失败的那次不该一直占着 scratch-0：第二次拿到了 %q", got)
	}
}
