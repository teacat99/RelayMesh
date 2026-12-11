package cli

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
)

func TestDenyModelExecFlagEnvAndServiceArgs(t *testing.T) {
	env := testEnv(t)

	// 默认：不否决，服务单元里不写任何多余参数。
	var c common
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	c.bind(fs, env)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if c.denyModelExec || len(c.execFlags.args()) != 0 {
		t.Fatalf("默认不应否决: %+v", c.execFlags)
	}

	// 命令行显式给出：会还原进 Agent 与守护进程两个服务单元（否决必须在两处都生效）。
	c = common{server: "https://relay.example.com"}
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	c.bind(fs, env)
	if err := fs.Parse([]string{"--deny-model-exec"}); err != nil {
		t.Fatal(err)
	}
	if !c.denyModelExec {
		t.Fatal("命令行标志未生效")
	}
	if got := strings.Join(c.agentServiceArgs(true), " "); !strings.Contains(got, "--deny-model-exec") {
		t.Errorf("Agent 服务单元应带上否决: %s", got)
	}
	if got := strings.Join(c.holderServiceArgs(), " "); !strings.Contains(got, "--deny-model-exec") {
		t.Errorf("守护进程服务单元应带上否决: %s", got)
	}

	// 环境变量。
	env.Getenv = func(k string) string {
		if k == envDenyModelExec {
			return "true"
		}
		return ""
	}
	c = common{}
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	c.bind(fs, env)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if !c.denyModelExec {
		t.Fatal("环境变量未生效")
	}
}

func TestExecOptionsFollowIdentityKind(t *testing.T) {
	dir := t.TempDir()
	ef := execFlags{denyModelExec: true}

	persistent := ef.options(dir, true)
	if persistent.Dir != filepath.Join(dir, "runs") || !persistent.DenyExec {
		t.Fatalf("持久身份应有输出目录并带上否决: %+v", persistent)
	}
	if holder.RunsDir(dir) != persistent.Dir {
		t.Fatal("输出目录应与 holder.RunsDir 一致")
	}

	// 临时身份：resolve 阶段先不给目录（纯函数，不碰磁盘），由 applyTempRunsDir 在运行时补上；否决仍要保留。
	temp := ef.options(dir, false)
	if temp.Dir != "" || !temp.DenyExec {
		t.Fatalf("临时身份在配置解析阶段不应有目录，但否决仍要保留: %+v", temp)
	}
	if got := (&execFlags{}).options(dir, true); got.DenyExec {
		t.Fatalf("没有设置就不应否决: %+v", got)
	}
}

// 临时身份的模型执行目录（#352，Q281 选 a）：建在系统临时目录下、带较小的上限，返回的函数把它整个删掉。
func TestApplyTempRunsDirCreatesPrivateDirAndRemovesIt(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Setenv("TMP", base)
	t.Setenv("TEMP", base)
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	ef := execFlags{}
	o := ef.options(t.TempDir(), false)
	remove := applyTempRunsDir(&o, logf)
	if o.Dir == "" {
		t.Fatalf("应当给出输出目录: %+v; 日志: %q", o, logs)
	}
	if got := filepath.Dir(filepath.Dir(o.Dir)); got != filepath.Clean(base) {
		t.Fatalf("输出目录应建在系统临时目录 %s 下，实际 %s", base, o.Dir)
	}
	if st, err := os.Stat(o.Dir); err != nil || !st.IsDir() {
		t.Fatalf("输出目录应已存在: %v", err)
	}
	if o.Quota != tempRunsQuota || o.Retention != tempRunsRetention || o.Quota >= 256<<20 || o.Retention >= 7*24*time.Hour {
		t.Errorf("临时目录的上限与保留时间应比持久身份的默认值小: quota=%d retention=%v", o.Quota, o.Retention)
	}
	if o.DenyExec || o.Harden == nil {
		t.Errorf("没有否决时不应带否决，权限收紧函数应保留: %+v", o)
	}
	remove()
	if left, _ := os.ReadDir(base); len(left) != 0 {
		t.Fatalf("返回的函数应把目录整个删掉: %v", left)
	}
	remove() // 可重复调用
}

func TestApplyTempRunsDirSkipsWhenVetoed(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Setenv("TMP", base)
	t.Setenv("TEMP", base)

	ef := execFlags{denyModelExec: true}
	o := ef.options(t.TempDir(), false)
	remove := applyTempRunsDir(&o, func(string, ...any) {})
	if o.Dir != "" || !o.DenyExec {
		t.Fatalf("本机否决时不建目录、否决照旧: %+v", o)
	}
	if left, _ := os.ReadDir(base); len(left) != 0 {
		t.Fatalf("本机否决时不应在磁盘上留下任何东西: %v", left)
	}
	remove()
}

func TestApplyTempRunsDirDegradesWhenTempDirUnusable(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", missing)
	t.Setenv("TMP", missing)
	t.Setenv("TEMP", missing)
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	ef := execFlags{}
	o := ef.options(t.TempDir(), false)
	remove := applyTempRunsDir(&o, logf)
	if o.Dir != "" {
		t.Fatalf("系统临时目录不可用时应保持不支持模型执行: %+v", o)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "暂时不支持模型执行") {
		t.Fatalf("应记一行说明: %q", logs)
	}
	remove() // 不能出错
}
