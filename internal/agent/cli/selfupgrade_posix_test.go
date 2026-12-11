//go:build !windows

package cli

// macOS（launchd）与 OpenWrt（procd）Web 一键升级的交接与升级器（#338 / M5 切片 C）。要钉住的几件事：
//   - 交接 = 把执行参数补写进作业单 → 现建一次性单元并启动 → 等升级器认领作业；单元不 enable，也与 Agent 自己的服务无关；
//   - 触发成功不等于升级器真的起来了：等不到认领就撤销（停掉、删单元文件），已安装的程序一个字节没动；
//   - 交接前的拒绝：没有作业单、版本不符、已有升级器在干活——什么命令都不执行、什么文件都不写；
//   - 能力闸门默认关；只有已安装的、由服务管理器拉起的 Agent 才有能力；
//   - 升级器一侧：只认约定的单元名与这台主机的服务管理器；升级成功或回滚之后都收掉自己的单元文件，也收掉认领；
//   - 卸载时清掉升级器遗留的单元文件，数据目录没确定时绝不拼相对路径去删。

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

const procdUpdaterScript = "/etc/init.d/relaymesh-agent-updater"

// procdUpdaterDropLine 是把一次性升级器从 procd 注销的那条命令（#343 F7）：单元文件删掉之后条目还在，只有它清得掉。
const procdUpdaterDropLine = `ubus call service delete {"name":"relaymesh-agent-updater"}`

// handoffRig 在 posixRig（已装好服务的假 launchd / procd 主机 + 暂存好的新程序）之上再加：一份指向假 Hub 的作业单、
// 假时钟（升级器等待认领时 sleep 推进它，等 30 秒不会真的等），以及「升级器被服务管理器启动后认领作业」的模拟。
type handoffRig struct {
	*posixRig
	t     *testing.T
	hub   *reportHub
	now   time.Time
	stage string
	jobID string
	facts posixFacts
	user  bool
	// claimOnStart 为真时，启动升级器单元的那条命令成功之后，模拟升级器认领作业。
	claimOnStart bool
	// onLine 在每条成功的命令之后调用（模拟升级重启之后新版本是否连上了服务端等）。
	onLine func(line string)
	su     *agent.SelfUpgrade
}

func newHandoffRig(t *testing.T, kind string) *handoffRig {
	t.Helper()
	return wrapHandoffRig(t, newPosixRig(t, kind), false)
}

// newUserLaunchdHandoffRig 是 macOS 上用户级安装（gui/<uid> 域）的 Agent。
func newUserLaunchdHandoffRig(t *testing.T) *handoffRig {
	t.Helper()
	openPosixGate(t)
	h, env := installedHost(t, "darwin", 501, common{user: true})
	scope, err := h.sys.scopeFor(true)
	if err != nil {
		t.Fatal(err)
	}
	p := &posixRig{name: svcLaunchd, h: h, env: env, bin: filepath.Join(scope.binDir, installedName(env))}
	p.stageNewBinary(t)
	return wrapHandoffRig(t, p, true)
}

func wrapHandoffRig(t *testing.T, p *posixRig, user bool) *handoffRig {
	t.Helper()
	r := &handoffRig{posixRig: p, t: t, hub: newReportHub(t), now: time.Now(), jobID: reportTestID, user: user, claimOnStart: true}
	r.stage = agent.UpgradeDir(p.dataDir)
	r.h.sys.exe = r.h.sys.p(p.bin) // 当前运行的就是已安装的那份程序
	r.h.sys.txnEnv = agent.TxnEnv{BootID: func() string { return "b" }}
	r.h.sys.sleep = func(d time.Duration) { r.now = r.now.Add(d) }
	r.facts = posixFacts{
		getenv: func(k string) string {
			if k == "XPC_SERVICE_NAME" {
				return launchdLabel
			}
			return ""
		},
		ppid: func() int { return 1 },
		now:  func() time.Time { return r.now },
	}
	r.writeJob()
	r.h.hook = func(line string) {
		if r.claimOnStart && line == r.triggerCmd() {
			r.claim()
		}
		if r.onLine != nil {
			r.onLine(line)
		}
	}
	r.build()
	return r
}

func (r *handoffRig) writeJob() {
	r.t.Helper()
	j := agent.NewUpgradeJob(r.jobID, reportTestTicket, r.hub.srv.URL, agent.TrustOptions{Insecure: true}, "1.7.0-test", "1.8.0", r.now)
	if err := agent.WriteUpgradeJob(r.stage, j); err != nil {
		r.t.Fatal(err)
	}
}

// claim 模拟升级器启动后认领作业（认领者是本测试进程）。
func (r *handoffRig) claim() {
	r.t.Helper()
	if _, err := agent.ClaimUpgradeJob(r.stage, r.jobID, r.h.sys.txnEnv); err != nil {
		r.t.Fatal(err)
	}
}

func (r *handoffRig) build() {
	r.t.Helper()
	r.su = posixSelfUpgrader(r.h.sys, r.facts, r.env, resolved{dataDir: r.dataDir}, posixSelfUpgradeStageOn)
	if r.su == nil {
		r.t.Fatal("前提：已安装的、由服务管理器拉起的 Agent 在闸门打开时应声明升级能力")
	}
}

func (r *handoffRig) handoff() error {
	return r.su.Handoff(context.Background(), r.staged, "1.8.0")
}

func (r *handoffRig) domain() string {
	if r.user {
		return "gui/501"
	}
	return "system"
}

// unitPath 是一次性单元的文件在假主机上的实际位置。
func (r *handoffRig) unitPath() string {
	if r.name == svcLaunchd {
		return filepath.Join(r.stage, launchdUpdaterLabel+".plist")
	}
	return r.h.sys.p(procdUpdaterScript)
}

func (r *handoffRig) wantStartCmds() []string {
	if r.name == svcLaunchd {
		return []string{
			"launchctl bootout " + r.domain() + "/" + launchdUpdaterLabel,
			"launchctl bootstrap " + r.domain() + " " + r.unitPath(),
		}
	}
	return []string{procdUpdaterScript + " start"}
}

func (r *handoffRig) wantUndoCmds() []string {
	if r.name == svcLaunchd {
		return []string{"launchctl bootout " + r.domain() + "/" + launchdUpdaterLabel}
	}
	// 脚本一删就再没法 stop，所以撤销时连 procd 里的服务条目一起注销（交接方不在那个单元里，注销不会误伤自己）。
	return []string{procdUpdaterScript + " stop", procdUpdaterDropLine}
}

// wantNoProcdEntry 断言 procd 里没有留下一次性升级器的服务条目（launchd 的主机没有这个概念）。
func (r *handoffRig) wantNoProcdEntry() {
	r.t.Helper()
	if r.sim != nil && r.sim.registered[procdUpdaterName] {
		r.t.Fatalf("procd 里不该留着一次性升级器的服务条目 %s", procdUpdaterName)
	}
}

// triggerCmd 是真正把升级器跑起来的那条命令（启动序列的最后一条）。
func (r *handoffRig) triggerCmd() string {
	c := r.wantStartCmds()
	return c[len(c)-1]
}

// wantSpec 是应写进作业单 posix 小节的内容（procd 的单元文件路径是主机上的逻辑路径，不带测试根前缀）。
func (r *handoffRig) wantSpec() agent.PosixUpdaterSpec {
	if r.name == svcLaunchd {
		return agent.PosixUpdaterSpec{Manager: agent.PosixManagerLaunchd, Job: launchdUpdaterLabel, JobFile: r.unitPath()}
	}
	return agent.PosixUpdaterSpec{Manager: agent.PosixManagerProcd, Job: procdUpdaterName, JobFile: procdUpdaterScript}
}

// wantNothingChanged 断言交接没有留下任何东西：已安装的程序与暂存的新程序都原样，单元文件不在。
func (r *handoffRig) wantNothingChanged() {
	r.t.Helper()
	if got := r.h.read(r.t, r.bin); got != oldAgentBody {
		r.t.Fatalf("已安装的程序应原封不动，实际 %q", got)
	}
	if !fileExists(r.staged) {
		r.t.Fatal("交接失败时暂存的新程序要留着（Agent 会按自己的流程清理）")
	}
	if fileExists(r.unitPath()) {
		r.t.Fatalf("交接失败时一次性单元文件应已撤掉: %s", r.unitPath())
	}
	r.wantNoProcdEntry()
}

func (r *handoffRig) wantCmds(want []string) {
	r.t.Helper()
	if got := strings.Join(r.h.cmds, "\n"); got != strings.Join(want, "\n") {
		r.t.Fatalf("执行的命令不对:\n got:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

func forEachHandoff(t *testing.T, f func(t *testing.T, r *handoffRig)) {
	t.Helper()
	for _, kind := range []string{svcLaunchd, svcProcd} {
		t.Run(kind, func(t *testing.T) { f(t, newHandoffRig(t, kind)) })
	}
}

// ---------- 交接 ----------

func TestPosixHandoffStartsAOneShotUpdaterUnitAndWaitsForTheClaim(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		start := r.now
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		r.wantCmds(r.wantStartCmds())
		if waited := r.now.Sub(start); waited > time.Second {
			t.Fatalf("升级器一启动就认领了，不该多等: %v", waited)
		}

		data, err := os.ReadFile(r.unitPath())
		if err != nil {
			t.Fatalf("应写下一次性单元文件: %v", err)
		}
		content := string(data)
		argv := []string{r.bin, "updater", "run", "--data-dir", r.dataDir, "--log-file", filepath.Join(r.dataDir, "updater.log")}
		st, err := os.Stat(r.unitPath())
		if err != nil {
			t.Fatal(err)
		}
		if r.name == svcLaunchd {
			strs := plistStrings(t, content)
			if len(strs) != len(argv)+1 || strs[0] != launchdUpdaterLabel || strings.Join(strs[1:], "|") != strings.Join(argv, "|") {
				t.Fatalf("plist 里应是升级器的标签与命令行（已安装的程序 + updater run + 数据目录 + 日志文件）: %q", strs)
			}
			if !strings.Contains(content, "<key>KeepAlive</key>\n\t<false/>") {
				t.Fatalf("一次性任务不能被 launchd 反复拉起:\n%s", content)
			}
			if st.Mode().Perm() != 0o644 {
				t.Fatalf("plist 的权限应是 0644，实际 %v", st.Mode().Perm())
			}
		} else {
			quoted := make([]string, len(argv))
			for i, a := range argv {
				quoted[i] = shellQuote(a)
			}
			if !strings.Contains(content, "procd_set_param command "+strings.Join(quoted, " ")+"\n") {
				t.Fatalf("init 脚本里应是升级器的命令行:\n%s", content)
			}
			if strings.Contains(content, "respawn") {
				t.Fatalf("一次性服务不能带 respawn（升级器退出后 procd 不该再拉起它）:\n%s", content)
			}
			if st.Mode().Perm() != 0o755 {
				t.Fatalf("init 脚本必须可执行，实际权限 %v", st.Mode().Perm())
			}
		}
	})
}

func TestPosixHandoffWritesTheExecutionParametersIntoTheJob(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		before, ok := agent.ReadUpgradeJob(r.stage, r.now)
		if !ok || before.Updater != nil {
			t.Fatalf("前提：交接前的作业单没有升级器参数: %v %+v", ok, before.Updater)
		}
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		got, ok := agent.ReadUpgradeJob(r.stage, r.now)
		if !ok || got.Updater == nil {
			t.Fatalf("交接后作业单应带升级器参数: %v", ok)
		}
		u := got.Updater
		if u.Staged != r.staged || !u.RemoveSource || u.DataDir != r.dataDir || u.User != r.user || u.Win != nil {
			t.Fatalf("公共参数不对: %+v", u)
		}
		if u.Posix == nil || *u.Posix != r.wantSpec() {
			t.Fatalf("posix 小节不对:\n got: %+v\nwant: %+v", u.Posix, r.wantSpec())
		}
		if got.ID != before.ID || got.Ticket != before.Ticket || got.Server != before.Server || got.Deadline != before.Deadline {
			t.Fatalf("补写不该改动票据、标识与截止时间: %+v vs %+v", got, before)
		}
	})
}

func TestPosixHandoffNeverTouchesTheAgentServiceOrEnablesTheUpdaterAtBoot(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		agentUnit := r.h.read(t, mustScope(t, r).unitPath)
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		for _, c := range r.h.cmds {
			for _, bad := range []string{"enable", "kickstart", "restart"} {
				if strings.Contains(c, bad) {
					t.Errorf("交接不能 %s 任何东西（升级器单元只运行一次，开机不会运行；Agent 的服务由升级器去重启）: %s", bad, c)
				}
			}
			if r.name == svcLaunchd && !strings.Contains(c, launchdUpdaterLabel) {
				t.Errorf("交接只能动升级器自己的任务，不能碰 Agent 的任务: %s", c)
			}
			if r.name == svcProcd && !strings.HasPrefix(c, procdUpdaterScript+" ") {
				t.Errorf("交接只能动升级器自己的服务脚本，不能碰 Agent 的服务: %s", c)
			}
		}
		if got := r.h.read(t, mustScope(t, r).unitPath); got != agentUnit {
			t.Fatalf("Agent 自己的服务配置不该被改动:\n%s", got)
		}
		if got := r.h.read(t, r.bin); got != oldAgentBody {
			t.Fatalf("交接不替换已安装的程序（那是升级器的事）: %q", got)
		}
		if links, _ := filepath.Glob(r.h.sys.p("/etc/rc.d/*updater*")); len(links) != 0 {
			t.Fatalf("升级器的服务不能有开机自启链接: %v", links)
		}
	})
}

func mustScope(t *testing.T, r *handoffRig) serviceScope {
	t.Helper()
	scope, err := r.h.sys.scopeFor(r.user)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func TestPosixHandoffOnALaunchdUserAgentUsesTheGUIDomain(t *testing.T) {
	r := newUserLaunchdHandoffRig(t)
	if err := r.handoff(); err != nil {
		t.Fatal(err)
	}
	r.wantCmds([]string{
		"launchctl bootout gui/501/" + launchdUpdaterLabel,
		"launchctl bootstrap gui/501 " + r.unitPath(),
	})
	job, _ := agent.ReadUpgradeJob(r.stage, r.now)
	if job.Updater == nil || !job.Updater.User {
		t.Fatalf("用户级安装的作业单应标明 user: %+v", job.Updater)
	}
}

func TestPosixHandoffUndoesEverythingWhenTheUpdaterNeverClaims(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		r.claimOnStart = false
		start := r.now
		err := r.handoff()
		if err == nil || !strings.Contains(err.Error(), "升级器没有在 30 秒内接手作业") || !strings.Contains(err.Error(), "没有被改动") ||
			!strings.Contains(err.Error(), "updater.log") {
			t.Fatalf("应报告升级器没起来并指到日志: %v", err)
		}
		if waited := r.now.Sub(start); waited < 30*time.Second || waited > 31*time.Second {
			t.Fatalf("应等满 30 秒（假时钟）再放弃: %v", waited)
		}
		r.wantCmds(append(r.wantStartCmds(), r.wantUndoCmds()...))
		r.wantNothingChanged()
	})
}

func TestPosixHandoffDoesNotKillAnUpdaterThatClaimedAtTheLastMoment(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		r.claimOnStart = false
		// 等待循环最后一次读认领之后、放弃之前，升级器认领了：不能把一个已经在干活的升级器掐掉。
		deadline := r.now.Add(posixUpdaterClaimWait)
		claimed := false
		r.facts.now = func() time.Time {
			if !claimed && !r.now.Before(deadline) {
				claimed = true
				r.claim()
			}
			return r.now
		}
		r.build()
		if err := r.handoff(); err != nil {
			t.Fatalf("临近超时才认领也应算成功: %v", err)
		}
		if !claimed {
			t.Fatal("测试前提：认领应发生在最后一次读取之后")
		}
		r.wantCmds(r.wantStartCmds())
		if !fileExists(r.unitPath()) {
			t.Fatal("不能撤销一个已经认领的升级器的单元")
		}
	})
}

func TestPosixHandoffCleansUpWhenTheUnitCannotBeStarted(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		trigger := r.triggerCmd()
		r.h.runErr[trigger] = errors.New("exit status 1")
		r.h.runOut[trigger] = "Bootstrap failed: 5: Input/output error"
		start := r.now
		err := r.handoff()
		if err == nil || !strings.Contains(err.Error(), "启动升级器失败") || !strings.Contains(err.Error(), trigger) ||
			!strings.Contains(err.Error(), "Input/output error") {
			t.Fatalf("应报出失败的命令与它的输出: %v", err)
		}
		r.wantCmds(append(r.wantStartCmds(), r.wantUndoCmds()...))
		r.wantNothingChanged()
		if r.now != start {
			t.Fatalf("启动命令都失败了，不该再等认领: 等了 %v", r.now.Sub(start))
		}
	})
}

func TestPosixHandoffOnLaunchdIgnoresAFailingBootoutOfAnUnloadedUpdater(t *testing.T) {
	r := newHandoffRig(t, svcLaunchd)
	// 上一次交接留下的任务不在 launchd 里（重启过、或从没交接过）时，bootout 会报错，属正常。
	r.h.runErr["launchctl bootout"] = errors.New("exit status 3")
	if err := r.handoff(); err != nil {
		t.Fatalf("bootout 失败不该拦住交接: %v", err)
	}
	if got := r.h.cmds; len(got) != 2 || got[1] != r.triggerCmd() {
		t.Fatalf("bootout 失败之后仍应执行 bootstrap: %v", got)
	}
}

func TestPosixHandoffRefusesBeforeDoingAnything(t *testing.T) {
	for name, c := range map[string]struct {
		setup   func(r *handoffRig)
		version string
		want    string
	}{
		"没有作业单": {func(r *handoffRig) { agent.RemoveUpgradeJob(r.stage) }, "1.8.0", "没有有效的升级作业单"},
		"作业单已过期": {func(r *handoffRig) {
			r.now = r.now.Add(agent.UpgradeJobTTL + time.Minute)
		}, "1.8.0", "没有有效的升级作业单"},
		"作业单是另一个版本的": {func(*handoffRig) {}, "1.9.9", "与要升级的版本"},
		"已经有升级器在干活": {func(r *handoffRig) {
			data, _ := json.Marshal(agent.UpgradeClaim{ID: "another-job", PID: os.Getpid(), BootID: "b", At: 1})
			if err := os.WriteFile(agent.UpgradeClaimPath(r.stage), data, 0o600); err != nil {
				r.t.Fatal(err)
			}
		}, "1.8.0", "已经有一个升级器"},
	} {
		t.Run(name, func(t *testing.T) {
			forEachHandoff(t, func(t *testing.T, r *handoffRig) {
				c.setup(r)
				err := r.su.Handoff(context.Background(), r.staged, c.version)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("应拒绝并说明原因（%q）: %v", c.want, err)
				}
				if len(r.h.cmds) != 0 {
					t.Fatalf("拒绝时不能执行任何命令: %v", r.h.cmds)
				}
				r.wantNothingChanged()
				if job, ok := agent.ReadUpgradeJob(r.stage, r.now); ok && job.Updater != nil {
					t.Fatalf("拒绝时不该往作业单里补写升级器参数: %+v", job.Updater)
				}
			})
		})
	}
}

func TestPosixHandoffGoesAheadWhenTheRecordedUpdaterIsGone(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		// 认领文件还在，但认领者（上一次的升级器）早已不在了：它不该拦住新的交接。
		data, _ := json.Marshal(agent.UpgradeClaim{ID: "older-job", PID: 999999, BootID: "b", At: 1})
		if err := os.WriteFile(agent.UpgradeClaimPath(r.stage), data, 0o600); err != nil {
			t.Fatal(err)
		}
		r.h.sys.txnEnv.PidAlive = func(pid int) bool { return pid == os.Getpid() }
		r.build()
		if err := r.handoff(); err != nil {
			t.Fatalf("认领者已经不在，应允许交接: %v", err)
		}
		r.wantCmds(r.wantStartCmds())
	})
}

func TestPosixHandoffIgnoresAStaleClaimFromAnEarlierJob(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		// 认领文件是交接前就存在的陈旧文件时，不能当成这次交接成功（写新作业单时会清掉旧认领）。
		stale, _ := json.Marshal(agent.UpgradeClaim{ID: r.jobID, PID: 7, BootID: "b", At: 1})
		if err := os.WriteFile(agent.UpgradeClaimPath(r.stage), stale, 0o600); err != nil {
			t.Fatal(err)
		}
		r.writeJob()
		r.claimOnStart = false
		if err := r.handoff(); err == nil {
			t.Fatal("陈旧的认领不能让交接成功")
		}
		r.wantNothingChanged()
	})
}

func TestPosixHandoffReplacesALeftoverUnitFile(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		if err := os.WriteFile(r.unitPath(), []byte("上一次留下的旧内容"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(r.unitPath())
		if err != nil || strings.Contains(string(data), "旧内容") || !strings.Contains(string(data), "updater") {
			t.Fatalf("应换成本次的单元: %v\n%s", err, data)
		}
		if st, _ := os.Stat(r.unitPath()); r.name == svcProcd && st.Mode().Perm() != 0o755 {
			t.Fatalf("换成本次单元之后 init 脚本仍必须可执行: %v", st.Mode().Perm())
		}
	})
}

func TestPosixHandoffDoesNotFollowALeftoverSymlink(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		// 单元文件的位置上留着一个符号链接（上一次的残留或别有用心）：写本次单元时不能顺着它写到别处。
		victim := filepath.Join(t.TempDir(), "victim")
		if err := os.WriteFile(victim, []byte("不能被改写"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, r.unitPath()); err != nil {
			t.Fatal(err)
		}
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(victim); string(got) != "不能被改写" {
			t.Fatalf("符号链接指向的文件被改写了: %q", got)
		}
		if st, err := os.Lstat(r.unitPath()); err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			t.Fatalf("单元文件应是新写的普通文件: %v %v", st, err)
		}
	})
}

func TestPosixHandoffUnitFilePermissionsDoNotDependOnTheUmask(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		old := syscall.Umask(0o077) // 收得很紧的 umask：创建出来的文件会比要求的权限少
		err := r.handoff()
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o644)
		if r.name == svcProcd {
			want = 0o755 // init 脚本必须可执行，否则 procd 起不来
		}
		if st, err := os.Stat(r.unitPath()); err != nil || st.Mode().Perm() != want {
			t.Fatalf("单元文件的权限应是 %v，实际 %v %v", want, st, err)
		}
	})
}

func TestPosixHandoffDoesNotTakeAnotherJobsClaimForItsOwn(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		// 认领文件属于更早的作业（认领者已经不在）：升级器没起来时，等待结束后复核也不能把它当成这次的认领。
		data, _ := json.Marshal(agent.UpgradeClaim{ID: "older-job", PID: 999999, BootID: "b", At: 1})
		if err := os.WriteFile(agent.UpgradeClaimPath(r.stage), data, 0o600); err != nil {
			t.Fatal(err)
		}
		r.h.sys.txnEnv.PidAlive = func(pid int) bool { return pid == os.Getpid() }
		r.build()
		r.claimOnStart = false
		err := r.handoff()
		if err == nil || !strings.Contains(err.Error(), "升级器没有在 30 秒内接手作业") {
			t.Fatalf("别的作业的认领不能让这次交接成功: %v", err)
		}
		r.wantNothingChanged()
	})
}

// 内嵌在别的程序里的 Agent（已安装的程序叫 relaymesh，要带 agent 子命令）：升级器的命令行也要带上同样的前缀。
func TestPosixHandoffKeepsTheServiceArgsPrefixOfAnEmbeddedAgent(t *testing.T) {
	h := newFakeHost(t, "darwin", 0)
	h.sys.sleep = func(time.Duration) {}
	cc, cfg := autoConfig(t, common{})
	env := testEnv(t)
	env.ServiceArgs = []string{"agent"}
	if _, err := doInstall(env, cc, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	h.cmds = nil
	scope, err := h.sys.scopeFor(false)
	if err != nil {
		t.Fatal(err)
	}
	p := &posixRig{name: svcLaunchd, h: h, env: env, bin: filepath.Join(scope.binDir, installedName(env))}
	p.stageNewBinary(t)
	r := wrapHandoffRig(t, p, false)
	if filepath.Base(r.bin) != "relaymesh" {
		t.Fatalf("前提：内嵌的 Agent 装成 relaymesh: %s", r.bin)
	}
	if err := r.handoff(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(r.unitPath())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{launchdUpdaterLabel, r.bin, "agent", "updater", "run", "--data-dir", r.dataDir, "--log-file", filepath.Join(r.dataDir, "updater.log")}
	if got := plistStrings(t, string(data)); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("升级器的命令行应带 agent 前缀:\n got: %q\nwant: %q", got, want)
	}
}

func TestPosixHandoffRefusesAStagedBinaryOutsideTheUpgradeDirectory(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		// 升级器收尾时会删除暂存文件：暂存文件只能是升级目录里的，否则作业单本身就不合规，交接要在动手之前拒绝。
		other := filepath.Join(t.TempDir(), "relaymesh-agent.new")
		if err := os.WriteFile(other, []byte(newAgentBody), 0o700); err != nil {
			t.Fatal(err)
		}
		err := r.su.Handoff(context.Background(), other, "1.8.0")
		if err == nil || !strings.Contains(err.Error(), "无法把升级器的执行参数写进作业单") {
			t.Fatalf("应拒绝并说明原因: %v", err)
		}
		if len(r.h.cmds) != 0 {
			t.Fatalf("拒绝时不能执行任何命令: %v", r.h.cmds)
		}
		r.wantNothingChanged()
		if !fileExists(other) {
			t.Fatal("拒绝时不能动那个文件")
		}
	})
}

func TestPosixSelfUpgraderFallsBackToTheRealClock(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		r.facts.now = nil // 真实构造（realPosixSelfUpgrader）不给时钟
		r.build()
		if err := r.handoff(); err != nil {
			t.Fatalf("没有注入时钟时应使用真实时钟: %v", err)
		}
	})
}

func TestPosixUnitRefusesWhatItCannotWriteSafely(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		scope := mustScope(t, r)
		mgr := r.h.sys.manager()
		mk := func(mutate func(*posixLauncher)) error {
			l := posixLauncher{s: r.h.sys, mgr: mgr, env: r.env, scope: scope, dataDir: r.dataDir, bin: r.bin, clock: time.Now}
			mutate(&l)
			_, err := l.unit()
			return err
		}
		if err := mk(func(*posixLauncher) {}); err != nil {
			t.Fatalf("前提：正常参数应能生成单元: %v", err)
		}
		if err := mk(func(l *posixLauncher) { l.dataDir = "/data/with\nnewline" }); err == nil {
			t.Error("数据目录含控制字符，无法安全写进单元，应拒绝")
		}
		if err := mk(func(l *posixLauncher) { l.bin = "relaymesh-agent" }); err == nil {
			t.Error("已安装程序的路径不是绝对路径，应拒绝")
		}
	})
	t.Run("不认识的服务管理器", func(t *testing.T) {
		l := posixLauncher{mgr: systemdMgr{}, dataDir: t.TempDir(), bin: "/usr/bin/x", clock: time.Now}
		if _, err := l.unit(); err == nil {
			t.Fatal("systemd 没有一次性升级器单元，应拒绝")
		}
	})
}

// ---------- 能力闸门 ----------

func TestPosixSelfUpgraderOpensOnlyOpenWrtByDefaultAndOnlyForTheInstalledServiceAgent(t *testing.T) {
	if launchdSelfUpgradeStage != "off" {
		t.Fatalf("默认构建不声明 macOS 的一键升级能力（没有真机验证），闸门应是 off，实际 %q", launchdSelfUpgradeStage)
	}
	if procdSelfUpgradeStage != posixSelfUpgradeStageOn {
		t.Fatalf("OpenWrt 的闸门经所有者批准默认打开（#343 / Q277 b），应是 on，实际 %q", procdSelfUpgradeStage)
	}
	for _, kind := range []string{svcLaunchd, svcProcd} {
		t.Run(kind, func(t *testing.T) {
			r := newHandoffRig(t, kind) // 其余条件都满足：能不能声明能力只取决于闸门
			gate := func(stage string) *agent.SelfUpgrade {
				return posixSelfUpgrader(r.h.sys, r.facts, r.env, resolved{dataDir: r.dataDir}, stage)
			}
			for _, off := range []string{"off", "", "ON", "yes", "true"} {
				if gate(off) != nil {
					t.Errorf("闸门是 %q 时不能声明能力（只有恰好是 on 才算打开）", off)
				}
			}
			su := gate("on")
			if su == nil {
				t.Fatal("闸门打开且是已安装的、由服务管理器拉起的 Agent 时应声明能力")
			}
			if su.Handoff == nil || su.Rehearse == nil || su.Recover == nil || su.Allowed == nil || su.HostBusy == nil || su.HostImminent == nil || su.Connected == nil {
				t.Fatalf("能力的各个部件应齐全: %+v", su)
			}
			if su.StageDir != agent.UpgradeDir(r.dataDir) {
				t.Fatalf("下载目录应是数据目录的升级目录: %q", su.StageDir)
			}
			if su.Recover.DataDir != r.dataDir || su.Recover.Restore != nil {
				t.Fatalf("Unix 上运行中的程序可以被直接替换：恢复用默认的还原，数据目录要对: %+v", su.Recover)
			}
			if su.Allowed() {
				t.Fatal("所有者没同意前，Web 升级应是关闭的（默认关闭）")
			}

			// 升级前预演：对暂存的新程序运行 selfcheck（用 Agent 自己的系统调用，不是别的）。
			r.h.runOut[r.staged] = selfcheckLine(t, selfcheckReport{Version: "1.8.0", Probe: selfcheckProbeOK, Status: "enabled"})
			if err := su.Rehearse(context.Background(), r.staged, "1.8.0", nil); err != nil {
				t.Fatalf("预演应通过: %v", err)
			}
			if got := r.h.cmds; len(got) != 1 || !strings.HasPrefix(got[0], r.staged+" selfcheck") {
				t.Fatalf("预演应对新程序运行 selfcheck: %v", got)
			}
		})
	}
}

func TestPosixSelfUpgraderRefusesWhenNotRunningAsTheInstalledServiceAgent(t *testing.T) {
	type tc struct {
		kind   string
		mutate func(r *handoffRig)
	}
	for name, c := range map[string]tc{
		"launchd：没有 XPC_SERVICE_NAME（从终端前台运行）": {svcLaunchd, func(r *handoffRig) { r.facts.getenv = func(string) string { return "" } }},
		"launchd：XPC_SERVICE_NAME 是别的任务":       {svcLaunchd, func(r *handoffRig) { r.facts.getenv = func(string) string { return launchdHolderLabel } }},
		"launchd：取不到环境":                        {svcLaunchd, func(r *handoffRig) { r.facts.getenv = nil }},
		"launchd：Agent 的 plist 不在（没有装成服务）":     {svcLaunchd, func(r *handoffRig) { removeFile(r, mustScope(r.t, r).unitPath) }},
		"launchd：普通用户运行而服务是系统级安装的":             {svcLaunchd, func(r *handoffRig) { r.h.sys.euid = 501 }},
		"launchd：运行的不是已安装的那份程序":                {svcLaunchd, func(r *handoffRig) { r.h.sys.exe = otherBinary(r.t) }},
		"launchd：取不到当前程序的路径":                   {svcLaunchd, func(r *handoffRig) { r.h.sys.exe = "" }},
		"launchd：当前程序的路径不存在":                   {svcLaunchd, func(r *handoffRig) { r.h.sys.exe = filepath.Join(r.t.TempDir(), "gone") }},
		"procd：父进程不是 init（前台运行）":               {svcProcd, func(r *handoffRig) { r.facts.ppid = func() int { return 4321 } }},
		"procd：取不到父进程":                         {svcProcd, func(r *handoffRig) { r.facts.ppid = nil }},
		"procd：不是 root":                        {svcProcd, func(r *handoffRig) { r.h.sys.euid = 1000 }},
		"procd：Agent 的 init 脚本不在":              {svcProcd, func(r *handoffRig) { removeFile(r, mustScope(r.t, r).unitPath) }},
		"procd：运行的不是已安装的那份程序":                  {svcProcd, func(r *handoffRig) { r.h.sys.exe = otherBinary(r.t) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newHandoffRig(t, c.kind)
			c.mutate(r)
			if su := posixSelfUpgrader(r.h.sys, r.facts, r.env, resolved{dataDir: r.dataDir}, posixSelfUpgradeStageOn); su != nil {
				t.Fatal("这种情况下不该声明升级能力")
			}
		})
	}

	t.Run("Linux 的 systemd 走自己的交接路径", func(t *testing.T) {
		h, env := installedHost(t, "linux", 0, common{})
		h.sys.exe = h.sys.p(sysAgentBin)
		facts := posixFacts{getenv: func(string) string { return launchdLabel }, ppid: func() int { return 1 }}
		if su := posixSelfUpgrader(h.sys, facts, env, resolved{dataDir: t.TempDir()}, posixSelfUpgradeStageOn); su != nil {
			t.Fatal("systemd 主机由 linuxSelfUpgrader（systemd-run）负责，不该走一次性单元")
		}
	})
	t.Run("不认识的系统", func(t *testing.T) {
		h := newFakeHost(t, "freebsd", 0)
		facts := posixFacts{getenv: func(string) string { return launchdLabel }, ppid: func() int { return 1 }}
		if su := posixSelfUpgrader(h.sys, facts, testEnv(t), resolved{dataDir: t.TempDir()}, posixSelfUpgradeStageOn); su != nil {
			t.Fatal("没有服务管理器的系统不能声明能力")
		}
	})
}

func removeFile(r *handoffRig, logicalPath string) {
	r.t.Helper()
	if err := os.Remove(r.h.sys.p(logicalPath)); err != nil {
		r.t.Fatal(err)
	}
}

func otherBinary(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "relaymesh-agent")
	if err := os.WriteFile(p, []byte("另一份程序"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// setPosixGates 分别设置 macOS 与 OpenWrt 的闸门，用例结束时恢复（两个平台的闸门互相独立，#343 / Q277 b）。
func setPosixGates(t *testing.T, launchd, procd string) {
	t.Helper()
	restoreL, restoreP := launchdSelfUpgradeStage, procdSelfUpgradeStage
	t.Cleanup(func() { launchdSelfUpgradeStage, procdSelfUpgradeStage = restoreL, restoreP })
	launchdSelfUpgradeStage, procdSelfUpgradeStage = launchd, procd
}

func TestPosixStageOfIsPerManager(t *testing.T) {
	setPosixGates(t, "L", "P")
	setUserlandGate(t, "U") // 用户态看护（#359）也有自己独立的闸门
	for kind, want := range map[string]string{svcLaunchd: "L", svcProcd: "P", svcUserland: "U", svcSystemd: "", "": "", "other": ""} {
		if got := posixStageOf(kind); got != want {
			t.Errorf("posixStageOf(%q) = %q，应是 %q", kind, got, want)
		}
	}
}

func TestSelfUpgradeBlockersFollowTheirOwnGate(t *testing.T) {
	res := installResult{BinPath: "/usr/bin/relaymesh-agent"}
	footer := func(shown bool) string {
		env := testEnv(t)
		r := res
		r.UpgradeUnsupportedShown = shown
		(procdMgr{}).installFooter(env, r, serviceScope{})
		return out(env)
	}

	t.Run("都关着", func(t *testing.T) {
		setPosixGates(t, "off", "off")
		if err := (launchdMgr{}).selfUpgradeBlocker(); err == nil || !strings.Contains(err.Error(), "macOS") {
			t.Errorf("闸门关着时 macOS 不能自动升级 / 一键升级，说明里要点名 macOS: %v", err)
		}
		if err := (procdMgr{}).selfUpgradeBlocker(); !errors.Is(err, errProcdNoSelf) {
			t.Errorf("闸门关着时 OpenWrt 应沿用原来的说明: %v", err)
		}
		if got := footer(false); !strings.Contains(got, "暂不支持自动升级和 Web 一键升级") {
			t.Errorf("闸门关着时 install 的提示应说暂不支持:\n%s", got)
		}
		// ⚠ 已经说过一遍「暂不支持」时，页脚不再重复（#358 对看护后端做过，OpenWrt 在 #343 里补上）。
		if got := footer(true); strings.Contains(got, "暂不支持") || !strings.Contains(got, "relaymesh-agent upgrade") {
			t.Errorf("已提示过时页脚不能重复同一句，只讲怎么手动升级:\n%s", got)
		}
	})

	t.Run("只开 OpenWrt：macOS 必须仍然关着", func(t *testing.T) {
		setPosixGates(t, "off", posixSelfUpgradeStageOn)
		if err := (launchdMgr{}).selfUpgradeBlocker(); err == nil {
			t.Error("只开 OpenWrt 的闸门时 macOS 不该被连带放开（它没有真机验证）")
		}
		if err := (procdMgr{}).selfUpgradeBlocker(); err != nil {
			t.Errorf("OpenWrt 闸门打开后不该再有拦阻（Web 一键升级可用）: %v", err)
		}
		got := footer(false)
		if !strings.Contains(got, "支持 Web 一键升级") || !strings.Contains(got, "web-upgrade on") || !strings.Contains(got, "暂不支持自动升级") ||
			strings.Contains(got, "暂不支持自动升级和 Web 一键升级") {
			t.Errorf("OpenWrt 闸门打开后页脚应说支持 Web 一键升级、不支持自动升级（Q277 b 只批准 Web 一键升级）:\n%s", got)
		}
		if got := footer(true); strings.Contains(got, "暂不支持") || !strings.Contains(got, "支持 Web 一键升级") {
			t.Errorf("⚠ 已经说过不支持自动升级时，页脚只讲 Web 一键升级:\n%s", got)
		}
	})

	t.Run("只开 macOS：OpenWrt 必须仍然关着", func(t *testing.T) {
		setPosixGates(t, posixSelfUpgradeStageOn, "off")
		if err := (launchdMgr{}).selfUpgradeBlocker(); err != nil {
			t.Errorf("macOS 闸门打开后不该再有拦阻: %v", err)
		}
		if err := (procdMgr{}).selfUpgradeBlocker(); !errors.Is(err, errProcdNoSelf) {
			t.Errorf("OpenWrt 不该被连带放开: %v", err)
		}
	})

	if err := (systemdMgr{}).selfUpgradeBlocker(); err != nil {
		t.Errorf("systemd 从来没有拦阻: %v", err)
	}
}

// OpenWrt 的 Web 一键升级闸门打开之后，自动升级仍然不支持：Q277 b 批准的只是 Web 一键升级，
// 打开 procd 闸门不能顺带让 OpenWrt 主机能「静默自己升级」（#343）。
func TestProcdGateOpensWebUpgradeButNotAutoUpgrade(t *testing.T) {
	setPosixGates(t, "off", posixSelfUpgradeStageOn)
	h, _ := newProcdHost(t, 0)
	c, cfg := procdConfig(t, common{})
	if _, err := doInstall(testEnv(t), c, cfg, h.sys); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()

	// 自动升级：平台检查拒绝，说明只否定自动升级，并指向 Web 一键升级；不写同意文件。
	_, err := doAutoUpgrade(h.sys, "enable", termproto.AutoUpgradeNotify, dataDir, false)
	if !errors.Is(err, errProcdNoAuto) || !isPlatformNoSelf(err) {
		t.Fatalf("OpenWrt 上自动升级应被拒绝（且属于平台限制，不给重试命令）: %v", err)
	}
	if !strings.Contains(err.Error(), "web-upgrade on") || strings.Contains(err.Error(), "暂不支持自动升级和 Web 一键升级") {
		t.Errorf("说明应只否定自动升级，并指向 Web 一键升级: %v", err)
	}
	if _, statErr := os.Stat(agent.AutoUpgradePath(dataDir)); statErr == nil {
		t.Fatal("拒绝时不应写同意文件")
	}
	st, err := doAutoUpgrade(h.sys, "status", "", dataDir, false)
	if err != nil || st.Capable || !strings.Contains(st.Unsupported, "OpenWrt") {
		t.Fatalf("status 应如实说明这台主机用不了自动升级: %+v %v", st, err)
	}

	// 安装时带 --auto-upgrade：服务照装，只提示没开成，不算失败，也不给重试命令。
	env := testEnv(t)
	if !enableAutoUpgradeAfterInstall(env, h.sys, autoUpgradeOpts{Mode: "silent", Window: "03:00-05:00"}, dataDir, false) {
		t.Fatal("平台限制不该让安装以非零退出码收场")
	}
	if got := env.Stdout.(*syncBuffer).String(); strings.Contains(got, "auto-upgrade enable") {
		t.Errorf("不能给出一条注定失败的重试命令:\n%s", got)
	}

	// Web 一键升级：闸门打开、服务已装好 → 可以允许，开关文件写在数据目录里。
	if res, err := doWebUpgrade(h.sys, "on", dataDir, false); err != nil || !res.Allowed || !agent.WebUpgradeAllowed(dataDir) {
		t.Fatalf("闸门打开后 OpenWrt 上应能允许 Web 一键升级: %+v %v", res, err)
	}
	if _, err := doWebUpgrade(h.sys, "off", dataDir, false); err != nil {
		t.Fatal(err)
	}

	// 没装服务的 OpenWrt：即使闸门打开，也不能打开开关（会造成「以为开了」的错觉）。
	h2, _ := newProcdHost(t, 0)
	dir2 := t.TempDir()
	if _, err := doWebUpgrade(h2.sys, "on", dir2, false); err == nil || !strings.Contains(err.Error(), "没有检测到已安装的 RelayMesh Agent 常驻服务") {
		t.Fatalf("没装服务应拒绝并说明: %v", err)
	}
	if agent.WebUpgradeAllowed(dir2) {
		t.Fatal("拒绝时不应写开关")
	}
}

// ---------- 升级器一侧 ----------

func TestPosixUpdaterCompletesTheUpgradeAfterAHandoff(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		r.h.cmds = nil
		var atDrop struct {
			seen                       bool
			unit, claim, job, resultOK bool
		}
		r.onLine = func(line string) {
			if r.isRestart(line) {
				r.markOnline(t, "1.8.0")
			}
			if line == procdUpdaterDropLine { // 最后一步发生的那一刻：之前的一切都应已收拾完
				atDrop.seen = true
				atDrop.unit = fileExists(r.unitPath())
				_, held := agent.ReadUpgradeClaim(r.stage)
				atDrop.claim = held
				atDrop.job = fileExists(agent.UpgradeJobPath(r.stage))
				atDrop.resultOK = r.note(t).Outcome == termproto.UpgradeOutcomeOK
			}
		}
		drv := posixUpdaterDriver{env: r.env, s: r.h.sys}
		if code := runUpdater(context.Background(), r.env, r.dataDir, drv); code != 0 {
			t.Fatalf("升级应成功，退出码 %d：%s", code, errOut(r.env))
		}
		if got := r.h.read(t, r.bin); got != newAgentBody {
			t.Fatalf("已安装的程序应换成新版本: %q", got)
		}
		wantSubsequence(t, r.h.cmds, r.restartCmds)
		// 升级的整个过程中不能对自己的单元发命令（它就运行在里面，注销会结束自己）；
		// 唯一的例外是 procd 上最后一步的注销：脚本删了而条目还在，只有它清得掉（#343 F7）。
		cmds := r.h.cmds
		if r.name == svcProcd {
			if n := len(cmds); n == 0 || cmds[n-1] != procdUpdaterDropLine {
				t.Fatalf("procd 上的最后一条命令应是注销一次性服务，实际 %v", cmds)
			}
			cmds = cmds[:len(cmds)-1]
			if !atDrop.seen || atDrop.unit || atDrop.claim || atDrop.job || !atDrop.resultOK {
				t.Fatalf("注销发生时认领、作业单、单元文件都应已收拾完且结果已写好: %+v", atDrop)
			}
		}
		for _, c := range cmds {
			if strings.Contains(c, launchdUpdaterLabel) || strings.Contains(c, "updater") {
				t.Errorf("升级器收尾不能再对自己的单元发命令（它就运行在里面）: %s", c)
			}
		}
		r.wantNoProcdEntry()
		r.hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4")
		if fileExists(r.unitPath()) {
			t.Fatal("升级结束后应删掉自己的单元文件")
		}
		if _, ok := agent.ReadUpgradeClaim(r.stage); ok {
			t.Fatal("升级结束后应撤掉认领")
		}
		if fileExists(agent.UpgradeJobPath(r.stage)) {
			t.Fatal("成功收尾后作业单（含票据）应清掉")
		}
		if n := r.note(t); n.Outcome != termproto.UpgradeOutcomeOK || n.To != "1.8.0" {
			t.Fatalf("结果文件不对: %+v", n)
		}
		if fileExists(r.staged) {
			t.Fatal("暂存的新程序用完应删除（remove-source）")
		}
	})
}

func TestPosixUpdaterRollsBackAndStillTidiesUpWhenTheNewVersionNeverConnects(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		r.h.cmds = nil
		restarts := 0
		r.onLine = func(line string) {
			if r.isRestart(line) {
				restarts++
				if restarts == 2 { // 第二次重启发生在还原之后：起来的是旧版本，它会连上
					r.markOnline(t, r.env.Version)
				}
			}
		}
		drv := posixUpdaterDriver{env: r.env, s: r.h.sys}
		if code := runUpdater(context.Background(), r.env, r.dataDir, drv); code != 1 {
			t.Fatalf("回滚不是成功，应退出 1，实际 %d", code)
		}
		if got := r.h.read(t, r.bin); got != oldAgentBody {
			t.Fatalf("新版本没连上，应还原旧程序: %q", got)
		}
		r.hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4", "rolling_back:5", "rolled_back:6")
		if fileExists(r.unitPath()) {
			t.Fatal("回滚之后也要删掉自己的单元文件")
		}
		if r.name == svcProcd {
			if n := len(r.h.cmds); n == 0 || r.h.cmds[n-1] != procdUpdaterDropLine {
				t.Fatalf("回滚的收尾也要注销一次性服务，且排在最后: %v", r.h.cmds)
			}
		}
		r.wantNoProcdEntry()
		if _, ok := agent.ReadUpgradeClaim(r.stage); ok {
			t.Fatal("回滚之后也要撤掉认领")
		}
		if n := r.note(t); n.Outcome != termproto.UpgradeOutcomeRolledBack {
			t.Fatalf("结果应是已回滚: %+v", n)
		}
	})
}

func TestPosixUpdaterUpgradesAUserLevelLaunchdAgent(t *testing.T) {
	r := newUserLaunchdHandoffRig(t)
	r.isRestart = func(line string) bool { return strings.HasPrefix(line, "launchctl kickstart -k gui/501/"+launchdLabel) }
	if err := r.handoff(); err != nil {
		t.Fatal(err)
	}
	r.h.cmds = nil
	r.onLine = func(line string) {
		if r.isRestart(line) {
			r.markOnline(t, "1.8.0")
		}
	}
	if code := runUpdater(context.Background(), r.env, r.dataDir, posixUpdaterDriver{env: r.env, s: r.h.sys}); code != 0 {
		t.Fatalf("升级应成功，退出码 %d：%s", code, errOut(r.env))
	}
	if got := r.h.read(t, r.bin); got != newAgentBody {
		t.Fatalf("已安装的程序应换成新版本: %q", got)
	}
	if len(r.h.cmds) < 4 || !strings.HasPrefix(r.h.cmds[0], "launchctl bootout gui/501/"+launchdLabel) {
		t.Fatalf("用户级服务应在 gui/501 域里重启: %v", r.h.cmds)
	}
	for _, c := range r.h.cmds {
		if strings.Contains(c, " system") {
			t.Errorf("用户级任务不应碰 system 域: %s", c)
		}
	}
	if fileExists(r.unitPath()) {
		t.Fatal("升级结束后应删掉自己的单元文件")
	}
}

// 升级器进程（runUpdater）先创建上报器、再交给驱动：驱动必须把它原样交给引擎，不能让引擎再造一个——
// 升级进度队列只能有一个写入者。引擎自己造的会在收尾时把作业单清掉；调用方给的由调用方关闭，Run 返回时作业单还在。
func TestPosixUpdaterDriverRunsWithTheCallersReporter(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		job, ok := agent.ReadUpgradeJob(r.stage, r.now)
		if !ok {
			t.Fatal("前提：交接后应有作业单")
		}
		rep := agent.NewUpgradeReporter(r.stage, agent.ReporterOptions{})
		r.onLine = func(line string) {
			if r.isRestart(line) {
				r.markOnline(t, "1.8.0")
			}
		}
		if err := (posixUpdaterDriver{env: r.env, s: r.h.sys}).Run(context.Background(), job, rep); err != nil {
			t.Fatal(err)
		}
		if !fileExists(agent.UpgradeJobPath(r.stage)) {
			t.Fatal("上报器是调用方的：Run 返回时作业单应还在，由调用方关闭（引擎自己造的上报器会提前把它清掉）")
		}
		rep.Close(5 * time.Second)
		if fileExists(agent.UpgradeJobPath(r.stage)) {
			t.Fatal("调用方关闭上报器之后（成功已收尾）作业单应被清掉")
		}
		r.hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4")
	})
}

// wantSubsequence 断言 want 里的命令按顺序都出现在 got 里（中间可以夹别的，例如升级后的状态查询）。
func wantSubsequence(t *testing.T, got, want []string) {
	t.Helper()
	i := 0
	for _, c := range got {
		if i < len(want) && c == want[i] {
			i++
		}
	}
	if i != len(want) {
		t.Fatalf("命令里应按顺序包含 %v，实际:\n%s", want, strings.Join(got, "\n"))
	}
}

func TestPosixUpdaterDriverOnlyTrustsTheJobsItRecognises(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		drv := posixUpdaterDriver{env: r.env, s: r.h.sys}
		good := r.wantSpec()
		mk := func(mutate func(*agent.UpdaterSpec)) agent.UpgradeJob {
			p := good
			spec := agent.UpdaterSpec{Staged: r.staged, RemoveSource: true, DataDir: r.dataDir, Posix: &p}
			if mutate != nil {
				mutate(&spec)
			}
			return agent.UpgradeJob{ID: r.jobID, ToVersion: "1.8.0", Updater: &spec}
		}
		other := agent.PosixManagerProcd
		if r.name == svcProcd {
			other = agent.PosixManagerLaunchd
		}
		for name, c := range map[string]struct {
			job  agent.UpgradeJob
			want string
		}{
			"没有升级器参数":          {agent.UpgradeJob{ID: r.jobID, ToVersion: "1.8.0"}, "没有 launchd / procd 升级器的参数"},
			"只有 Windows 的参数":   {mk(func(s *agent.UpdaterSpec) { s.Posix = nil; s.Win = &agent.WinUpdaterSpec{} }), "没有 launchd / procd 升级器的参数"},
			"作业单是为另一种服务管理器准备的": {mk(func(s *agent.UpdaterSpec) { s.Posix.Manager = other }), "这台主机的服务管理器不是它"},
			"一次性单元的名字不是约定的":    {mk(func(s *agent.UpdaterSpec) { s.Posix.Job = "something-else" }), "不是约定的"},
		} {
			t.Run(name, func(t *testing.T) {
				r.h.cmds = nil
				// Finish 也不能去动不认识的单元：在单元文件的位置放一个替身，它必须还在。
				decoy := posixUnitPath(r.h.sys, good)
				if err := os.WriteFile(decoy, []byte("替身"), 0o755); err != nil {
					t.Fatal(err)
				}
				err := drv.Run(context.Background(), c.job, nil)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("应拒绝并说明原因（%q）: %v", c.want, err)
				}
				drv.Finish(c.job)
				if len(r.h.cmds) != 0 {
					t.Fatalf("拒绝时不能执行任何命令: %v", r.h.cmds)
				}
				if got := r.h.read(t, r.bin); got != oldAgentBody || !fileExists(r.staged) {
					t.Fatal("拒绝时已安装的程序与暂存的新程序都不能动")
				}
				if !fileExists(decoy) {
					t.Fatal("不认识的作业单：Finish 不能删单元文件")
				}
			})
		}
	})
}

func TestPosixUpdaterFinishRemovesOnlyItsOwnUnitFile(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		job, ok := agent.ReadUpgradeJob(r.stage, r.now)
		if !ok {
			t.Fatal("前提：交接后应有带升级器参数的作业单")
		}
		agentUnit := mustScope(t, r).unitPath
		before := r.h.read(t, agentUnit)
		cmdsBefore := len(r.h.cmds)
		(posixUpdaterDriver{env: r.env, s: r.h.sys}).Finish(job)
		if len(r.h.cmds) != cmdsBefore {
			t.Fatalf("Finish 不能对服务管理器发命令（升级器就运行在那个单元里）: %v", r.h.cmds[cmdsBefore:])
		}
		if fileExists(r.unitPath()) {
			t.Fatal("应删掉升级器自己的单元文件")
		}
		if r.h.read(t, agentUnit) != before {
			t.Fatal("Agent 自己的服务配置不能被删或改")
		}
		if !fileExists(agent.UpgradeJobPath(r.stage)) || !fileExists(r.staged) {
			t.Fatal("Finish 只删单元文件，作业单与暂存的新程序归引擎处理")
		}
	})
}

// Dispose 只在 procd 上做事：launchd 的升级器自己 bootout 会结束自己，它留下的任务由下一次交接前的 bootout 清理。
// 注销命令失败（条目已经不在、没有 ubus）不是错误，不能影响退出。
func TestPosixUpdaterDisposeOnlyDropsTheProcdEntry(t *testing.T) {
	forEachHandoff(t, func(t *testing.T, r *handoffRig) {
		if err := r.handoff(); err != nil {
			t.Fatal(err)
		}
		r.h.cmds = nil
		drv := posixUpdaterDriver{env: r.env, s: r.h.sys}
		drv.Dispose()
		if r.name == svcLaunchd {
			if len(r.h.cmds) != 0 {
				t.Fatalf("launchd 的升级器不对自己的任务发命令: %v", r.h.cmds)
			}
			return
		}
		r.wantCmds([]string{procdUpdaterDropLine})
		r.wantNoProcdEntry()
		if !strings.Contains(out(r.env), "procd") {
			t.Fatalf("注销会结束自己，所以要先把话说在前面: %q", out(r.env))
		}
		drv.Dispose() // 条目已经不在：ubus 报 Not found，照样安静地过去
		if got := errOut(r.env); got != "" {
			t.Fatalf("注销失败不该产生错误输出: %q", got)
		}
	})
}

func TestRealUpdaterDriverRefusesOnASystemdHost(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("只在 Linux 上验证：Linux 的 systemd 靠 systemd-run 启动升级，没有专用升级器")
	}
	s, err := realSys()
	if err != nil {
		t.Skipf("取不到这台主机的系统信息: %v", err)
	}
	if s.onProcdHost() {
		t.Skip("这台主机是 OpenWrt 系固件（procd），有专用升级器")
	}
	d, err := realUpdaterDriver(testEnv(t))
	if err == nil || d != nil || !strings.Contains(err.Error(), "systemd-run") {
		t.Fatalf("systemd 主机没有专用升级器，应报错并指向 systemd-run: %v %v", d, err)
	}
}

// ---------- 卸载 ----------

func TestUninstallRemovesTheUpdatersLeftoverUnits(t *testing.T) {
	forEachPosixManager(t, func(t *testing.T, r *posixRig) {
		stage := agent.UpgradeDir(r.dataDir)
		plist := filepath.Join(stage, launchdUpdaterLabel+".plist")
		script := r.h.sys.p(procdUpdaterScript)
		for _, p := range []string{plist, script} {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("遗留"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// 数据目录里名单之外的文件不动（升级目录整个跟着程序走，见 TestUninstallWithoutPurgeRemovesOnlyTheUpgradeArtifacts）。
		neighbour := filepath.Join(r.dataDir, "keep.txt")
		if err := os.WriteFile(neighbour, []byte("别的文件"), 0o600); err != nil {
			t.Fatal(err)
		}
		if r.sim != nil {
			r.sim.registered[procdUpdaterName] = true // 升级器被打断：脚本还在，procd 里的服务条目也还在
		}
		res, err := doUninstall(r.env, common{}, false, resolved{dataDir: r.dataDir}, r.h.sys)
		if err != nil {
			t.Fatal(err)
		}
		if r.sim != nil {
			if r.sim.registered[procdUpdaterName] {
				t.Error("卸载应把一次性升级器的 procd 服务条目也注销（脚本没了就再没法 stop 它）")
			}
			if !strings.Contains(strings.Join(res.Removed, "\n"), "procd 服务条目 "+procdUpdaterName) {
				t.Errorf("注销掉的服务条目要如实列出: %v", res.Removed)
			}
		} else if strings.Contains(strings.Join(r.h.cmds, "\n"), "ubus") {
			t.Errorf("launchd 的主机没有 procd，不该发 ubus 命令: %v", r.h.cmds)
		}
		for _, p := range []string{plist, script} {
			if fileExists(p) {
				t.Errorf("卸载应清掉升级器遗留的单元文件: %s", p)
			}
		}
		removed := strings.Join(res.Removed, "\n")
		for _, want := range []string{plist, procdUpdaterScript} {
			if !strings.Contains(removed, want) {
				t.Errorf("清掉的东西要如实列出（%s）: %v", want, res.Removed)
			}
		}
		if !fileExists(neighbour) {
			t.Fatal("只清名单里的东西，数据目录里别的文件不动")
		}
	})
}

// 卸载时没有这个服务条目（ubus 报 Not found）：不能在清单里谎称清掉了什么。
func TestUninstallOnProcdDoesNotClaimAnEntryItNeverFound(t *testing.T) {
	r := newPosixRig(t, svcProcd)
	res, err := doUninstall(r.env, common{}, false, resolved{dataDir: r.dataDir}, r.h.sys)
	if err != nil {
		t.Fatal(err)
	}
	if !containsCmd(r.h.cmds, procdUpdaterDropLine) {
		t.Fatalf("procd 上卸载总要试着注销一次性升级器的条目: %v", r.h.cmds)
	}
	if strings.Contains(strings.Join(res.Removed, "\n"), "procd 服务条目") {
		t.Fatalf("条目本来就不在，不能列为清掉了: %v", res.Removed)
	}
}

func TestUninstallWithoutADataDirNeverDeletesRelativeFiles(t *testing.T) {
	r := newPosixRig(t, svcLaunchd)
	t.Chdir(t.TempDir())
	rel := filepath.Join("upgrade", launchdUpdaterLabel+".plist")
	if err := os.MkdirAll("upgrade", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rel, []byte("当前目录里的同名文件"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := doUninstall(r.env, common{}, false, resolved{}, r.h.sys); err != nil {
		t.Fatal(err)
	}
	if !fileExists(rel) {
		t.Fatal("数据目录没确定时不能拼相对路径去删当前目录里的文件")
	}
}
