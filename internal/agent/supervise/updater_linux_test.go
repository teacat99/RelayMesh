//go:build linux

package supervise

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// updaterOpts 返回启用升级器通道的 Options：升级器就是 /bin/sh -c script。只有名为 agent 的清单才支持（与真实钩子一致：会话守护不接受请求）。
func updaterOpts(script string, pending func() bool) Options {
	o := fastOpts
	o.Updater = &UpdaterHooks{
		Argv: func(m Manifest) ([]string, bool) {
			if m.Name != NameAgent {
				return nil, false
			}
			return []string{"/bin/sh", "-c", script}, true
		},
		Grace:      300 * time.Millisecond,
		MaxRuntime: time.Minute,
	}
	if pending != nil {
		o.Updater.Pending = func(string) bool { return pending() }
	}
	return o
}

// sendUSR2 给本进程发 SIGUSR2（测试里看护就在本进程里）。调用前必须已经有看护在运行：它装了信号处理，否则信号会直接结束测试进程。
func sendUSR2(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR2); err != nil {
		t.Fatal(err)
	}
}

func countSub(s, sub string) int { return strings.Count(s, sub) }

func waitLog(t *testing.T, i *instance, want string, atLeast int) {
	t.Helper()
	waitFor(t, 5*time.Second, fmt.Sprintf("日志里出现 %d 次 %q", atLeast, want), func() bool {
		data, _ := os.ReadFile(i.ref.LogPath())
		return countSub(string(data), want) >= atLeast
	})
}

func waitAgent(t *testing.T, i *instance) int {
	t.Helper()
	waitFor(t, 5*time.Second, "Agent 子进程在运行", func() bool { return Check(i.ref).ChildAlive })
	return Check(i.ref).ChildPID
}

func TestRequestStartsUpdaterAsSideChild(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker, pidfile := i.path("upd.marker"), i.path("upd.pid")
	script := fmt.Sprintf("echo run >> '%s'; echo $$ > '%s'; sleep 1; echo done >> '%s'", marker, pidfile, marker)
	startRun(t, i, updaterOpts(script, nil))
	agent := waitAgent(t, i)

	if st := Check(i.ref); !st.HasCap(CapUpdater) {
		t.Fatalf("启用通道的看护应亮出 %s：%+v", CapUpdater, st.Caps)
	}
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器被拉起", func() bool { return countLines(marker, "run") == 1 })
	pid := readInt(pidfile)
	waitFor(t, 3*time.Second, "状态里记下升级器", func() bool { return Check(i.ref).UpdaterPID == pid })
	if _, err := os.Stat(i.ref.RequestPath()); !os.IsNotExist(err) {
		t.Errorf("请求文件应已被接走：%v", err)
	}
	if pgid, err := syscall.Getpgid(pid); err != nil || pgid != pid {
		t.Errorf("升级器应自成进程组（Agent 重启不能连累它）：pgid=%d err=%v", pgid, err)
	}
	if rec, ok := readUpdater(i.ref); !ok || rec.PID != pid {
		t.Errorf("应写下升级器记录：%+v %v", rec, ok)
	}
	if Check(i.ref).ChildPID != agent {
		t.Error("拉起升级器不该动 Agent")
	}

	waitFor(t, 5*time.Second, "升级器结束", func() bool { return countLines(marker, "done") == 1 })
	waitFor(t, 3*time.Second, "状态里清掉升级器", func() bool { return Check(i.ref).UpdaterPID == 0 })
	st := Check(i.ref)
	if !strings.Contains(st.UpdaterLastExit, "exit status 0") || st.UpdaterLastExitAt.IsZero() {
		t.Errorf("应记下升级器的结局：%q %v", st.UpdaterLastExit, st.UpdaterLastExitAt)
	}
	if _, ok := readUpdater(i.ref); ok {
		t.Error("升级器结束后记录文件应删掉")
	}
	if st.ChildPID != agent {
		t.Error("升级器结束不该牵动 Agent")
	}
	if log := i.logText(t); !strings.Contains(log, "已拉起升级器") || !strings.Contains(log, "已退出") {
		t.Errorf("日志里应有拉起与退出的记录：\n%s", log)
	}
}

func TestUpdaterSurvivesAgentRestart(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	pidfile := i.path("upd.pid")
	script := fmt.Sprintf("echo $$ > '%s'; exec sleep 300", pidfile)
	stop := startRun(t, i, updaterOpts(script, nil))
	agent := waitAgent(t, i)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器起来", func() bool { return readInt(pidfile) > 0 })
	upd := readInt(pidfile)

	// 升级器自己最后会请求看护重启 Agent（supervise up）：Agent 换了，升级器不能被带走。
	if err := Restart(i.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "Agent 换成新进程", func() bool {
		st := Check(i.ref)
		return st.ChildAlive && st.ChildPID != agent
	})
	if !pidAlive(upd) {
		t.Fatal("Agent 被重启时升级器不该被结束")
	}
	if Check(i.ref).UpdaterPID != upd {
		t.Error("Agent 重启之后状态里仍应记着升级器")
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if pidAlive(upd) {
		t.Error("看护退出时升级器应被收拾掉")
	}
}

func TestDuplicateRequestIgnoredWhileUpdaterRuns(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	script := fmt.Sprintf("echo run >> '%s'; sleep 1", marker)
	startRun(t, i, updaterOpts(script, nil))
	waitAgent(t, i)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器起来", func() bool { return countLines(marker, "run") == 1 })
	if err := RequestUpdater(i.ref, "job-2", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitLog(t, i, "还在运行，已忽略", 1)
	if _, err := os.Stat(i.ref.RequestPath()); !os.IsNotExist(err) {
		t.Errorf("被拒绝的请求文件也要删掉，免得它被之后的信号误用：%v", err)
	}
	waitFor(t, 5*time.Second, "第一个升级器结束", func() bool { return Check(i.ref).UpdaterPID == 0 })
	time.Sleep(200 * time.Millisecond)
	if n := countLines(marker, "run"); n != 1 {
		t.Errorf("升级器运行期间的第二个请求不该再拉起一个：%d", n)
	}
}

func TestInvalidRequestsAreIgnored(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	startRun(t, i, updaterOpts(fmt.Sprintf("echo run >> '%s'", marker), nil))
	agent := waitAgent(t, i)
	if err := os.MkdirAll(i.ref.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	req := i.ref.RequestPath()
	now := time.Now()
	good := func(at time.Time) string {
		return fmt.Sprintf(`{"v":1,"job":"job-1","at":%d}`, at.Unix())
	}
	cases := []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"过期", func(t *testing.T) { writeReq(t, req, good(now.Add(-10*time.Minute)), 0o600) }},
		{"来自未来", func(t *testing.T) { writeReq(t, req, good(now.Add(10*time.Minute)), 0o600) }},
		{"不是 JSON", func(t *testing.T) { writeReq(t, req, "rm -rf /", 0o600) }},
		{"多余字段", func(t *testing.T) {
			writeReq(t, req, fmt.Sprintf(`{"v":1,"job":"j","at":%d,"argv":["x"]}`, now.Unix()), 0o600)
		}},
		{"别的用户可写", func(t *testing.T) { writeReq(t, req, good(now), 0o666) }},
		{"同组可写", func(t *testing.T) { writeReq(t, req, good(now), 0o620) }},
		{"符号链接", func(t *testing.T) {
			real := i.path("real-request")
			writeReq(t, real, good(now), 0o600)
			if err := os.Symlink(real, req); err != nil {
				t.Fatal(err)
			}
		}},
		{"是目录", func(t *testing.T) {
			if err := os.Mkdir(req, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"没有请求文件", func(t *testing.T) {}},
	}
	if os.Geteuid() == 0 {
		cases = append(cases, struct {
			name  string
			setup func(t *testing.T)
		}{"所有者不是运行看护的用户", func(t *testing.T) {
			writeReq(t, req, good(now), 0o600)
			if err := os.Chown(req, 65534, -1); err != nil {
				t.Skipf("无法改所有者：%v", err)
			}
		}})
	}
	for n, c := range cases {
		_ = os.RemoveAll(req)
		c.setup(t)
		sendUSR2(t)
		waitLog(t, i, "升级器请求无效，已忽略", n+1)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("无效的请求不该拉起升级器：%s", mustRead(marker))
	}
	if st := Check(i.ref); !st.Running || st.ChildPID != agent || st.UpdaterPID != 0 {
		t.Errorf("无效请求之后看护与 Agent 应照常运行：%+v", st)
	}
}

func writeReq(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil { // umask 会削掉权限位：显式设一遍
		t.Fatal(err)
	}
}

func TestSIGUSR2IgnoredWhenChannelDisabled(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	startRun(t, i, fastOpts) // 不带 Updater 钩子
	agent := waitAgent(t, i)
	if st := Check(i.ref); st.HasCap(CapUpdater) || len(st.Caps) != 0 {
		t.Fatalf("没启用通道不该亮能力：%+v", st.Caps)
	}
	if err := WriteUpdaterRequest(i.ref, "job-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	sendUSR2(t)
	waitLog(t, i, "没有启用升级器通道，已忽略", 1)
	if st := Check(i.ref); !st.Running || st.ChildPID != agent {
		t.Fatalf("SIGUSR2 不该影响看护与 Agent：%+v", st)
	}
	if err := UpdaterReady(i.ref, os.Getpid()); !errors.Is(err, ErrNoUpdaterCap) {
		t.Errorf("没亮能力应返回 ErrNoUpdaterCap：%v", err)
	}
	if err := RequestUpdater(i.ref, "job-2", os.Getpid(), time.Now()); !errors.Is(err, ErrNoUpdaterCap) {
		t.Errorf("没亮能力不能发信号：%v", err)
	}
}

func TestUpdaterReadyConditions(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	if err := UpdaterReady(i.ref, os.Getpid()); !errors.Is(err, ErrNotRunning) {
		t.Errorf("看护没在运行应返回 ErrNotRunning：%v", err)
	}
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); !errors.Is(err, ErrNotRunning) {
		t.Errorf("看护没在运行不能发请求：%v", err)
	}
	if _, err := os.Stat(i.ref.RequestPath()); err == nil {
		t.Error("没发出去的请求不该留下请求文件")
	}
	startRun(t, i, updaterOpts("true", nil))
	waitAgent(t, i)
	if err := UpdaterReady(i.ref, os.Getpid()); err != nil {
		t.Errorf("亮了能力、父进程号对得上应就绪：%v", err)
	}
	if err := UpdaterReady(i.ref, 0); err != nil {
		t.Errorf("不核对父进程（命令行自查）应就绪：%v", err)
	}
	if err := UpdaterReady(i.ref, os.Getpid()+1); !errors.Is(err, ErrNotSupervisorChild) {
		t.Errorf("不是看护直接拉起的子进程应返回 ErrNotSupervisorChild：%v", err)
	}
	if err := RequestUpdater(i.ref, "job-1", os.Getpid()+1, time.Now()); !errors.Is(err, ErrNotSupervisorChild) {
		t.Errorf("父进程号对不上不能发请求：%v", err)
	}
	if _, err := os.Stat(i.ref.RequestPath()); err == nil {
		t.Error("被拒绝的请求不该留下请求文件")
	}
	if err := RequestUpdater(i.ref, "job-1", 0, time.Now()); err == nil {
		t.Error("不给父进程号不能发请求")
	}
	if err := RequestUpdater(i.ref, "../bad", os.Getpid(), time.Now()); err == nil {
		t.Error("作业标识不合法不能发请求")
	}
}

func TestHolderManifestGetsNoCapsOrEnv(t *testing.T) {
	i := newInstance(t, "true")
	out := i.path("env.out")
	i.m.Name = NameHolder
	i.m.Argv = []string{"/bin/sh", "-c", fmt.Sprintf("echo \"${RELAYMESH_SUPERVISE_NAME}|${RELAYMESH_SUPERVISE_STATE_DIR}\" > '%s'; exec sleep 300", out)}
	i.ref = i.m.Ref()
	i.write(t)
	startRun(t, i, updaterOpts("true", nil))
	waitAgent(t, i)
	waitFor(t, 3*time.Second, "子进程写下环境", func() bool { _, err := os.Stat(out); return err == nil })
	if got := strings.TrimSpace(mustRead(out)); got != "|" {
		t.Errorf("会话守护的看护不该给子进程设环境变量：%q", got)
	}
	if st := Check(i.ref); len(st.Caps) != 0 {
		t.Errorf("会话守护的看护不该亮能力：%+v", st.Caps)
	}
	waitLog(t, i, "不支持由看护拉起升级器，不亮能力", 1)
	if err := WriteUpdaterRequest(i.ref, "job-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	sendUSR2(t)
	waitLog(t, i, "这份清单不支持由看护拉起升级器，已忽略", 1)
	if st := Check(i.ref); st.UpdaterPID != 0 {
		t.Errorf("不该拉起升级器：%+v", st)
	}
}

func TestChildEnvCarriesSupervisorIdentityOnlyWhenEnabled(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled=%v", enabled), func(t *testing.T) {
			i := newInstance(t, "true")
			out := i.path("env.out")
			i.setScript(t, fmt.Sprintf("echo \"${RELAYMESH_SUPERVISE_NAME}|${RELAYMESH_SUPERVISE_STATE_DIR}\" > '%s'; exec sleep 300", out))
			opt := fastOpts
			if enabled {
				opt = updaterOpts("true", nil)
			}
			startRun(t, i, opt)
			waitFor(t, 5*time.Second, "子进程写下环境", func() bool { _, err := os.Stat(out); return err == nil })
			got := strings.TrimSpace(mustRead(out))
			want := "|"
			if enabled {
				want = NameAgent + "|" + i.ref.StateDir
			}
			if got != want {
				t.Errorf("子进程环境不对：得到 %q，期望 %q", got, want)
			}
		})
	}
}

func TestCapsFollowManifestReload(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	o := fastOpts
	o.Updater = &UpdaterHooks{Argv: func(m Manifest) ([]string, bool) {
		// 清单参数里带 supported 才算支持：模拟「重新安装之后清单变得受支持」。
		for _, a := range m.Argv {
			if strings.Contains(a, "supported") {
				return []string{"/bin/true"}, true
			}
		}
		return nil, false
	}}
	startRun(t, i, o)
	agent := waitAgent(t, i)
	if st := Check(i.ref); len(st.Caps) != 0 {
		t.Fatalf("清单不支持时不该亮能力：%+v", st.Caps)
	}
	i.setScript(t, "exec sleep 300 # supported")
	if err := Restart(i.ref); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "重启后重读清单、亮出能力", func() bool {
		st := Check(i.ref)
		return st.ChildAlive && st.ChildPID != agent && st.HasCap(CapUpdater)
	})
}

func TestStartupRecoveryRunsUpdaterAlongsideAgent(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	startRun(t, i, updaterOpts(fmt.Sprintf("echo run >> '%s'; sleep 1", marker), func() bool { return true }))
	waitFor(t, 5*time.Second, "启动补跑拉起升级器，Agent 同时在运行", func() bool {
		st := Check(i.ref)
		return countLines(marker, "run") == 1 && st.UpdaterPID > 0 && st.ChildAlive
	})
	if log := i.logText(t); !strings.Contains(log, "发现没有收尾的升级事务") || !strings.Contains(log, "启动补跑") {
		t.Errorf("日志里应记下启动补跑：\n%s", log)
	}
	waitFor(t, 5*time.Second, "升级器结束", func() bool { return Check(i.ref).UpdaterPID == 0 })
	time.Sleep(200 * time.Millisecond)
	if n := countLines(marker, "run"); n != 1 {
		t.Errorf("正常结束不该再补跑：%d", n)
	}
}

func TestStartupWithoutPendingTxnDoesNotRunUpdater(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	startRun(t, i, updaterOpts(fmt.Sprintf("echo run >> '%s'", marker), func() bool { return false }))
	waitAgent(t, i)
	time.Sleep(400 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("没有未收尾的事务时启动不该拉起升级器")
	}
	if st := Check(i.ref); st.UpdaterPID != 0 || st.UpdaterLastExit != "" {
		t.Errorf("状态里不该有升级器：%+v", st)
	}
}

func TestAbnormalUpdaterExitReruns(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	var pending atomic.Bool // 启动时没有未收尾的事务；之后「升级途中」才有
	startRun(t, i, updaterOpts(fmt.Sprintf("echo run >> '%s'; exit 1", marker), pending.Load))
	waitAgent(t, i)
	pending.Store(true)

	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "原次 + 一次补跑", func() bool { return countLines(marker, "run") == 2 })
	waitFor(t, 5*time.Second, "两次都结束", func() bool { return Check(i.ref).UpdaterPID == 0 })
	time.Sleep(400 * time.Millisecond)
	if n := countLines(marker, "run"); n != 2 {
		t.Fatalf("每一轮请求最多补跑一次，不能无休止地重拉：%d", n)
	}
	if log := i.logText(t); countSub(log, "再拉起一次升级器接手") != 1 {
		t.Errorf("日志里应记一次补跑：\n%s", log)
	}

	// 新的一轮请求重新有一次补跑的机会。
	if err := RequestUpdater(i.ref, "job-2", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "第二轮：原次 + 一次补跑", func() bool { return countLines(marker, "run") == 4 })
	waitFor(t, 5*time.Second, "都结束", func() bool { return Check(i.ref).UpdaterPID == 0 })
	time.Sleep(300 * time.Millisecond)
	if n := countLines(marker, "run"); n != 4 {
		t.Fatalf("第二轮也只补跑一次：%d", n)
	}
}

func TestNormalAndNoPendingExitsDoNotRerun(t *testing.T) {
	cases := []struct {
		name    string
		script  string
		pending bool
	}{
		{"正常结束且事务已收尾", "echo run >> '%s'; exit 0", false},
		{"正常结束即使事务还挂着", "echo run >> '%s'; exit 0", true},
		{"异常结束但事务已经收尾", "echo run >> '%s'; exit 1", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i := newInstance(t, "exec sleep 300")
			marker := i.path("upd.marker")
			var pending atomic.Bool
			startRun(t, i, updaterOpts(fmt.Sprintf(c.script, marker), pending.Load))
			waitAgent(t, i)
			pending.Store(c.pending)
			if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 5*time.Second, "升级器运行并结束", func() bool {
				return countLines(marker, "run") == 1 && Check(i.ref).UpdaterPID == 0 && Check(i.ref).UpdaterLastExit != ""
			})
			time.Sleep(400 * time.Millisecond)
			if n := countLines(marker, "run"); n != 1 {
				t.Errorf("不该补跑：%d", n)
			}
		})
	}
}

func TestUpdaterMaxRuntimeKillsHungUpdater(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	pidfile := i.path("upd.pid")
	o := updaterOpts(fmt.Sprintf("trap '' TERM; echo run >> '%s'; echo $$ > '%s'; sleep 60", marker, pidfile), nil)
	o.Updater.MaxRuntime = 300 * time.Millisecond
	o.StopTimeout = 300 * time.Millisecond
	startRun(t, i, o)
	waitAgent(t, i)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器起来", func() bool { return readInt(pidfile) > 0 })
	upd := readInt(pidfile)
	waitFor(t, 8*time.Second, "超时的升级器被结束", func() bool { return Check(i.ref).UpdaterPID == 0 && !pidAlive(upd) })
	st := Check(i.ref)
	if !strings.Contains(st.UpdaterLastExit, "killed") && !strings.Contains(st.UpdaterLastExit, "signal") {
		t.Errorf("结局应说明是被信号结束的：%q", st.UpdaterLastExit)
	}
	log := i.logText(t)
	for _, want := range []string{"已运行超过", "强制结束"} {
		if !strings.Contains(log, want) {
			t.Errorf("日志里应有 %q：\n%s", want, log)
		}
	}
	// 之后的新请求照常受理。
	if err := RequestUpdater(i.ref, "job-2", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "新请求再次拉起升级器", func() bool { return countLines(marker, "run") == 2 })
}

func TestStopLetsUpdaterFinishWithinGrace(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	marker := i.path("upd.marker")
	o := updaterOpts(fmt.Sprintf("echo run >> '%s'; sleep 0.6; echo done >> '%s'", marker, marker), nil)
	o.Updater.Grace = 5 * time.Second
	stop := startRun(t, i, o)
	waitAgent(t, i)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器起来", func() bool { return countLines(marker, "run") == 1 })
	began := time.Now()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if countLines(marker, "done") != 1 {
		t.Errorf("停止看护时应等升级器在宽限期内自己结束，而不是打断它：%q", mustRead(marker))
	}
	if took := time.Since(began); took > 4*time.Second {
		t.Errorf("升级器 0.6 秒就结束，不该等满宽限期：%v", took)
	}
}

func TestStopKillsUpdaterThatIgnoresTerm(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	pidfile := i.path("upd.pid")
	o := updaterOpts(fmt.Sprintf("trap '' TERM; echo $$ > '%s'; sleep 60", pidfile), nil)
	o.Updater.Grace = 200 * time.Millisecond
	o.StopTimeout = 300 * time.Millisecond
	stop := startRun(t, i, o)
	waitAgent(t, i)
	if err := RequestUpdater(i.ref, "job-1", os.Getpid(), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "升级器起来", func() bool { return readInt(pidfile) > 0 })
	upd := readInt(pidfile) // 脚本里先设了 trap 再写进程号：看到进程号时 TERM 已经被忽略
	began := time.Now()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if pidAlive(upd) {
		t.Error("忽略 TERM 的升级器应被强杀")
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("强杀太慢：%v", took)
	}
	if log := i.logText(t); !strings.Contains(log, "强制结束") {
		t.Errorf("日志里应记下强制结束：\n%s", log)
	}
	if _, err := os.Stat(i.ref.StatePath()); err == nil {
		t.Error("看护退出后状态文件应已删除")
	}
	if _, ok := readUpdater(i.ref); ok {
		t.Error("升级器被收拾掉之后记录应删除")
	}
}

func TestReapsOrphanUpdaterFromPreviousSupervisor(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	if err := os.MkdirAll(i.ref.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	orphan := exec.Command("sleep", "300")
	orphan.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := orphan.Start(); err != nil {
		t.Skipf("无法启动 sleep：%v", err)
	}
	go func() { _ = orphan.Wait() }()
	t.Cleanup(func() { _ = orphan.Process.Kill() })
	ticks, ok := procStart(orphan.Process.Pid)
	if !ok {
		t.Skip("读不到启动时刻")
	}
	if err := writeUpdater(i.ref, childRecord{PID: orphan.Process.Pid, Start: ticks, Argv0: "sleep"}); err != nil {
		t.Fatal(err)
	}
	startRun(t, i, updaterOpts("true", nil))
	waitFor(t, 5*time.Second, "孤儿升级器被结束", func() bool { return !pidAlive(orphan.Process.Pid) })
	if log := i.logText(t); !strings.Contains(log, "孤儿升级器") {
		t.Errorf("日志里应记下清掉了孤儿升级器：\n%s", log)
	}
	if _, ok := readUpdater(i.ref); ok {
		t.Error("清掉之后记录应删除")
	}
}

func TestDoesNotKillUnrelatedProcessThatReusedUpdaterPid(t *testing.T) {
	i := newInstance(t, "exec sleep 300")
	if err := os.MkdirAll(i.ref.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bystander := exec.Command("sleep", "300")
	bystander.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := bystander.Start(); err != nil {
		t.Skipf("无法启动 sleep：%v", err)
	}
	go func() { _ = bystander.Wait() }()
	t.Cleanup(func() { _ = bystander.Process.Kill() })
	ticks, ok := procStart(bystander.Process.Pid)
	if !ok {
		t.Skip("读不到启动时刻")
	}
	if err := writeUpdater(i.ref, childRecord{PID: bystander.Process.Pid, Start: ticks + 1, Argv0: "sleep"}); err != nil {
		t.Fatal(err)
	}
	startRun(t, i, updaterOpts("true", nil))
	waitAgent(t, i)
	if !pidAlive(bystander.Process.Pid) {
		t.Fatal("启动时刻对不上的进程不该被当成孤儿升级器杀掉")
	}
	if log := i.logText(t); strings.Contains(log, "孤儿升级器") {
		t.Errorf("不该记成清掉了孤儿升级器：\n%s", log)
	}
	if _, ok := readUpdater(i.ref); ok {
		t.Error("过期的记录也要删掉")
	}
}

func TestStopForceKillsUpdaterToo(t *testing.T) {
	// 同 TestStopEscalatesWhenSupervisorIgnoresTerm：假看护忽略 TERM，Stop 超时后强杀；这次状态目录里还有一个升级器，它自成进程组，必须一并强杀。
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	fake := exec.Command("/bin/sh", "-c", "trap '' TERM; exec sleep 300")
	fake.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := fake.Start(); err != nil {
		t.Skipf("无法启动假看护：%v", err)
	}
	go func() { _ = fake.Wait() }()
	t.Cleanup(func() { _ = fake.Process.Kill() })
	upd := exec.Command("sleep", "300")
	upd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := upd.Start(); err != nil {
		t.Skipf("无法启动假升级器：%v", err)
	}
	go func() { _ = upd.Wait() }()
	t.Cleanup(func() { _ = upd.Process.Kill() })
	waitFor(t, 3*time.Second, "假看护进入 sleep", func() bool {
		data, _ := os.ReadFile("/proc/" + strconv.Itoa(fake.Process.Pid) + "/comm")
		return strings.TrimSpace(string(data)) == "sleep"
	})
	ticks, ok := procStart(fake.Process.Pid)
	updTicks, ok2 := procStart(upd.Process.Pid)
	if !ok || !ok2 {
		t.Skip("读不到启动时刻")
	}
	lock, err := acquireLock(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeState(ref, State{SupervisorPID: fake.Process.Pid, SupervisorStart: ticks, UpdaterPID: upd.Process.Pid, UpdaterStart: updTicks}); err != nil {
		t.Fatal(err)
	}
	if err := writeUpdater(ref, childRecord{PID: upd.Process.Pid, Start: updTicks, Argv0: "sleep"}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for pidAlive(fake.Process.Pid) {
			time.Sleep(20 * time.Millisecond)
		}
		lock.release()
	}()
	if err := Stop(ref, 400*time.Millisecond); err != nil {
		t.Fatalf("超时后强杀应成功：%v", err)
	}
	if pidAlive(fake.Process.Pid) {
		t.Fatal("假看护应已被强杀")
	}
	waitFor(t, 3*time.Second, "升级器也被强杀", func() bool { return !pidAlive(upd.Process.Pid) })
}

func TestReadUpdaterRequestAcceptsFreshOwnFile(t *testing.T) {
	ref := Ref{Name: NameAgent, StateDir: filepath.Join(t.TempDir(), "state")}
	now := time.Now()
	if err := WriteUpdaterRequest(ref, "job-7", now); err != nil {
		t.Fatal(err)
	}
	r, err := readUpdaterRequest(ref, now)
	if err != nil || r.Job != "job-7" {
		t.Fatalf("本用户刚写的 0600 文件应被接受：%+v %v", r, err)
	}
}
