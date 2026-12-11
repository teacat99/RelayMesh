package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// 专用升级器的作业参数与认领协议（#338 / M5 切片 B）。要钉住的几件事：
//   - 升级器会据作业单做有特权的动作，所以参数校验要严：路径必须绝对、暂存文件必须在升级目录里、
//     各映像必须同目录且互不相同、任务名只能是安全字符；
//   - 补写参数不改票据、截止时间与进度队列，参数不合规时作业单保持原样；
//   - 认领先到先得；认领者活着就拒绝，死了（进程没了 / 主机重启过）才允许接手——开机补跑靠它；
//   - 新作业与清理作业都会清掉认领，旧认领不能冒充这次交接成功。

// updaterFixture 造一份 Linux 上也能跑的升级器参数（路径都是临时目录里的真实绝对路径）。
func updaterFixture(t *testing.T) (dataDir, stage string, spec UpdaterSpec) {
	t.Helper()
	root := t.TempDir()
	dataDir = filepath.Join(root, "data")
	stage = UpgradeDir(dataDir)
	bin := filepath.Join(root, "bin")
	spec = UpdaterSpec{
		Staged:       filepath.Join(stage, "relaymesh-agent.new"),
		RemoveSource: true,
		DataDir:      dataDir,
		Win: &WinUpdaterSpec{
			AgentImage:   filepath.Join(bin, "relaymesh-agentw.exe"),
			ConsoleImage: filepath.Join(bin, "relaymesh-agent.exe"),
			AgentTask:    "RelayMeshAgent",
			UpdaterTask:  "RelayMeshAgent-updater",
			UpdaterImage: filepath.Join(bin, "relaymesh-agent-updaterw.exe"),
		},
	}
	return dataDir, stage, spec
}

func writeBasicJob(t *testing.T, stage string, now time.Time) UpgradeJob {
	t.Helper()
	j := NewUpgradeJob(upgradeTestID, upgradeTestTicket, "https://hub.example.com", TrustOptions{}, "1.0.0", "2.0.0", now)
	if err := WriteUpgradeJob(stage, j); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestUpdaterSpecValidation(t *testing.T) {
	_, _, good := updaterFixture(t)
	if err := good.validate(); err != nil {
		t.Fatalf("合规的参数应通过: %v", err)
	}
	noWin := good
	noWin.Win = nil
	if err := noWin.validate(); err != nil {
		t.Fatalf("没有 Windows 小节（其他系统的升级器）也应通过: %v", err)
	}

	elsewhere := filepath.Join(t.TempDir(), "other")
	for name, mutate := range map[string]func(*UpdaterSpec){
		"数据目录是相对路径": func(s *UpdaterSpec) { s.DataDir = "data" },
		"暂存文件是相对路径": func(s *UpdaterSpec) { s.Staged = "relaymesh-agent.new" },
		"数据目录与暂存文件都是相对路径（彼此一致）": func(s *UpdaterSpec) {
			s.DataDir, s.Staged = "data", filepath.Join(UpgradeDir("data"), "relaymesh-agent.new")
		},
		"暂存文件不在升级目录里":    func(s *UpdaterSpec) { s.Staged = filepath.Join(elsewhere, "x") },
		"暂存文件在升级目录的子目录里": func(s *UpdaterSpec) { s.Staged = filepath.Join(UpgradeDir(s.DataDir), "sub", "x") },
		"Agent 映像是相对路径":  func(s *UpdaterSpec) { s.Win.AgentImage = "agentw.exe" },
		"三个映像都是相对路径（彼此一致）": func(s *UpdaterSpec) {
			s.Win.AgentImage, s.Win.ConsoleImage, s.Win.UpdaterImage = "agentw.exe", "agent.exe", "updaterw.exe"
		},
		"控制台映像不在同一目录":       func(s *UpdaterSpec) { s.Win.ConsoleImage = filepath.Join(elsewhere, "a.exe") },
		"升级器映像不在同一目录":       func(s *UpdaterSpec) { s.Win.UpdaterImage = filepath.Join(elsewhere, "u.exe") },
		"升级器映像与 Agent 映像相同": func(s *UpdaterSpec) { s.Win.UpdaterImage = s.Win.AgentImage },
		"升级器映像与控制台映像相同":     func(s *UpdaterSpec) { s.Win.UpdaterImage = s.Win.ConsoleImage },
		"任务名带空格":            func(s *UpdaterSpec) { s.Win.AgentTask = "Relay Mesh" },
		"任务名带路径分隔符":         func(s *UpdaterSpec) { s.Win.UpdaterTask = `\Microsoft\x` },
		"任务名为空":             func(s *UpdaterSpec) { s.Win.AgentTask = "" },
		"升级器任务与 Agent 任务同名": func(s *UpdaterSpec) { s.Win.UpdaterTask = s.Win.AgentTask },
	} {
		t.Run(name, func(t *testing.T) {
			s := good
			w := *good.Win
			s.Win = &w
			mutate(&s)
			if err := s.validate(); err == nil {
				t.Fatal("不合规的参数应被拒绝")
			}
		})
	}
}

func TestAttachUpdaterSpecKeepsTicketDeadlineAndQueue(t *testing.T) {
	dataDir, stage, spec := updaterFixture(t)
	now := time.Now()
	orig := writeBasicJob(t, stage, now)
	queue := []byte(`{"job":"` + upgradeTestID + `","next_seq":2,"items":[{"seq":2,"step":"swapped"}]}`)
	if err := os.WriteFile(reportQueuePath(stage), queue, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := AttachUpdaterSpec(stage, spec, now); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadUpgradeJob(stage, now)
	if !ok {
		t.Fatal("补写后作业单应仍然有效")
	}
	if got.Updater == nil || got.Updater.Staged != spec.Staged || got.Updater.DataDir != dataDir ||
		got.Updater.Win == nil || got.Updater.Win.AgentImage != spec.Win.AgentImage || !got.Updater.RemoveSource {
		t.Fatalf("参数没有写进去: %+v", got.Updater)
	}
	if got.ID != orig.ID || got.Ticket != orig.Ticket || got.Server != orig.Server ||
		got.StartedAt != orig.StartedAt || got.Deadline != orig.Deadline {
		t.Fatalf("补写不该改动票据、标识与截止时间: %+v vs %+v", got, orig)
	}
	if after, err := os.ReadFile(reportQueuePath(stage)); err != nil || !bytes.Equal(after, queue) {
		t.Fatalf("补写不该动进度队列: %v %q", err, after)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(UpgradeJobPath(stage)); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("补写后作业单仍应只有所有者可读写: %v %v", st, err)
		}
	}
}

func TestAttachUpdaterSpecRefusesWithoutAValidJobOrWithBadSpec(t *testing.T) {
	_, stage, spec := updaterFixture(t)
	now := time.Now()
	if err := AttachUpdaterSpec(stage, spec, now); err == nil {
		t.Fatal("没有作业单时不能补写")
	}
	if fileExists(UpgradeJobPath(stage)) {
		t.Fatal("拒绝时不应凭空造出作业单")
	}

	writeBasicJob(t, stage, now)
	before, err := os.ReadFile(UpgradeJobPath(stage))
	if err != nil {
		t.Fatal(err)
	}
	if err := AttachUpdaterSpec(stage, spec, now.Add(UpgradeJobTTL+time.Minute)); err == nil {
		t.Fatal("作业单已过期时不能补写")
	}
	bad := spec
	bad.Staged = "relative"
	if err := AttachUpdaterSpec(stage, bad, now); err == nil {
		t.Fatal("参数不合规时不能补写")
	}
	if after, err := os.ReadFile(UpgradeJobPath(stage)); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("被拒绝的补写不该改动作业单: %v", err)
	}
}

func TestJobWithoutTheUpdaterSectionIsStillGoodForReportingButCarriesNoParameters(t *testing.T) {
	_, stage, _ := updaterFixture(t)
	now := time.Now()
	writeBasicJob(t, stage, now)
	got, ok := ReadUpgradeJob(stage, now)
	if !ok || got.Updater != nil {
		t.Fatalf("切片 A 写的作业单（没有 updater 小节）应仍可读，且不带执行参数: %v %+v", ok, got.Updater)
	}
}

func TestReadUpgradeJobRejectsABrokenUpdaterSection(t *testing.T) {
	_, stage, spec := updaterFixture(t)
	now := time.Now()
	writeBasicJob(t, stage, now)
	if err := AttachUpdaterSpec(stage, spec, now); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(UpgradeJobPath(stage))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	m["updater"].(map[string]any)["staged"] = "/etc/passwd"
	broken, _ := json.Marshal(m)
	if err := os.WriteFile(UpgradeJobPath(stage), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadUpgradeJob(stage, now); ok {
		t.Fatal("updater 小节被改坏（暂存文件指到升级目录之外）的作业单不能用：升级器会据它做有特权的动作")
	}
}

// ---------- 认领 ----------

func fakeTxnEnv(alive map[int]bool, boot string) TxnEnv {
	return TxnEnv{
		Now:      func() time.Time { return time.Unix(1_800_000_000, 0) },
		PidAlive: func(pid int) bool { return alive[pid] },
		BootID:   func() string { return boot },
	}
}

func writeClaim(t *testing.T, stage string, c UpgradeClaim) {
	t.Helper()
	data, _ := json.Marshal(c)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(UpgradeClaimPath(stage), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaimIsFirstComeFirstServedAndIdempotentForTheOwner(t *testing.T) {
	_, stage, _ := updaterFixture(t)
	env := fakeTxnEnv(map[int]bool{os.Getpid(): true}, "boot-1")
	c, err := ClaimUpgradeJob(stage, upgradeTestID, env)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != upgradeTestID || c.PID != os.Getpid() || c.BootID != "boot-1" || c.At != 1_800_000_000 {
		t.Fatalf("认领内容不对: %+v", c)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(UpgradeClaimPath(stage)); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("认领文件只应有所有者可读写: %v %v", st, err)
		}
	}
	if got, ok := ReadUpgradeClaim(stage); !ok || got != c {
		t.Fatalf("读回来的认领不一致: %v %+v", ok, got)
	}
	// 同一进程再认领：幂等。
	if again, err := ClaimUpgradeJob(stage, upgradeTestID, env); err != nil || again != c {
		t.Fatalf("所有者重复认领应幂等成功: %v %+v", err, again)
	}
}

func TestClaimRefusesWhileAnotherOwnerIsAlive(t *testing.T) {
	_, stage, _ := updaterFixture(t)
	other := UpgradeClaim{ID: upgradeTestID, PID: 424242, BootID: "boot-1", At: 1}
	writeClaim(t, stage, other)
	env := fakeTxnEnv(map[int]bool{424242: true, os.Getpid(): true}, "boot-1")
	if _, err := ClaimUpgradeJob(stage, upgradeTestID, env); !errors.Is(err, ErrUpgradeClaimed) {
		t.Fatalf("认领者还活着时应拒绝: %v", err)
	}
	if got, _ := ReadUpgradeClaim(stage); got != other {
		t.Fatalf("被拒绝时不该改动别人的认领: %+v", got)
	}
	// 别的作业的认领者活着，同样不能抢（同一时刻只能有一个升级器在改程序）。
	if _, err := ClaimUpgradeJob(stage, strings.Repeat("d", 32), env); !errors.Is(err, ErrUpgradeClaimed) {
		t.Fatalf("别次作业的认领者活着时也应拒绝: %v", err)
	}
}

func TestClaimIsTakenOverWhenTheOwnerIsGone(t *testing.T) {
	for name, tc := range map[string]struct {
		prior UpgradeClaim
		env   TxnEnv
	}{
		"认领者进程已经不在": {
			prior: UpgradeClaim{ID: upgradeTestID, PID: 424242, BootID: "boot-1", At: 1},
			env:   fakeTxnEnv(map[int]bool{os.Getpid(): true}, "boot-1"),
		},
		"主机重启过（进程号恰好被别的进程占用）": {
			prior: UpgradeClaim{ID: upgradeTestID, PID: 424242, BootID: "boot-OLD", At: 1},
			env:   fakeTxnEnv(map[int]bool{424242: true, os.Getpid(): true}, "boot-NEW"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, stage, _ := updaterFixture(t)
			writeClaim(t, stage, tc.prior)
			c, err := ClaimUpgradeJob(stage, upgradeTestID, tc.env)
			if err != nil {
				t.Fatalf("认领者已经不在，应允许接手: %v", err)
			}
			if got, ok := ReadUpgradeClaim(stage); !ok || got.PID != os.Getpid() || got != c {
				t.Fatalf("接手后认领应属于本进程: %v %+v", ok, got)
			}
		})
	}
}

func TestClaimReplacesAnUnreadableClaimFile(t *testing.T) {
	_, stage, _ := updaterFixture(t)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(UpgradeClaimPath(stage), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimUpgradeJob(stage, upgradeTestID, fakeTxnEnv(nil, "b")); err != nil {
		t.Fatalf("读不懂的认领文件不该卡住升级: %v", err)
	}
	if got, ok := ReadUpgradeClaim(stage); !ok || got.PID != os.Getpid() {
		t.Fatalf("应被本进程的认领替换: %v %+v", ok, got)
	}
}

func TestClaimNeedsAJobAndADirectory(t *testing.T) {
	if _, err := ClaimUpgradeJob("", upgradeTestID, TxnEnv{}); err == nil {
		t.Fatal("没有升级目录不能认领")
	}
	if _, err := ClaimUpgradeJob(t.TempDir(), "", TxnEnv{}); err == nil {
		t.Fatal("没有作业标识不能认领")
	}
}

func TestReadUpgradeClaimIgnoresGarbage(t *testing.T) {
	_, stage, _ := updaterFixture(t)
	for name, content := range map[string]string{
		"不是 JSON":  "x",
		"没有标识":     `{"pid":5}`,
		"进程号不合理":   `{"id":"` + upgradeTestID + `","pid":0}`,
		"文件大得离谱":   `{"id":"` + upgradeTestID + `","pid":5,"x":"` + strings.Repeat("a", 5000) + `"}`,
		"进程号是负数":   `{"id":"` + upgradeTestID + `","pid":-3}`,
		"类型不对的 id": `{"id":7,"pid":5}`,
	} {
		if err := os.MkdirAll(stage, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(UpgradeClaimPath(stage), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadUpgradeClaim(stage); ok {
			t.Fatalf("%s：不该当作有效认领", name)
		}
	}
	if _, ok := ReadUpgradeClaim(filepath.Join(t.TempDir(), "none")); ok {
		t.Fatal("没有认领文件时应返回 false")
	}
}

func TestWaitUpgradeClaimSeesTheClaimOfThatJobOnly(t *testing.T) {
	_, stage, _ := updaterFixture(t)
	clock := time.Unix(1_800_000_000, 0)
	now := func() time.Time { return clock }

	// 别次作业的认领不算。
	writeClaim(t, stage, UpgradeClaim{ID: strings.Repeat("e", 32), PID: 7, At: 1})
	var slept time.Duration
	sleep := func(d time.Duration) { slept += d; clock = clock.Add(d) }
	if WaitUpgradeClaim(stage, upgradeTestID, 3*time.Second, time.Second, now, sleep) {
		t.Fatal("别次作业的认领不能让这次交接成功")
	}
	if slept < 3*time.Second {
		t.Fatalf("应等满超时再放弃，实际只等了 %v", slept)
	}

	// 等待期间升级器认领了这次作业：看到就返回。
	polls := 0
	sleep2 := func(d time.Duration) {
		polls++
		clock = clock.Add(d)
		if polls == 2 {
			writeClaim(t, stage, UpgradeClaim{ID: upgradeTestID, PID: 8, At: 2})
		}
	}
	if !WaitUpgradeClaim(stage, upgradeTestID, 30*time.Second, time.Second, now, sleep2) {
		t.Fatal("升级器认领后应返回 true")
	}
	if polls != 2 {
		t.Fatalf("看到认领就该立刻返回，不要多等: 轮询了 %d 次", polls)
	}
	// 已经认领：不睡觉直接返回。
	slept = 0
	if !WaitUpgradeClaim(stage, upgradeTestID, 30*time.Second, time.Second, now, sleep) || slept != 0 {
		t.Fatalf("已有认领时应立即返回: slept=%v", slept)
	}
}

func TestNewJobAndJobCleanupBothDropTheClaim(t *testing.T) {
	_, stage, _ := updaterFixture(t)
	now := time.Now()
	writeBasicJob(t, stage, now)
	writeClaim(t, stage, UpgradeClaim{ID: upgradeTestID, PID: 7, At: 1})
	// 新作业：旧认领不能冒充这次交接成功。
	if err := WriteUpgradeJob(stage, NewUpgradeJob(strings.Repeat("c", 32), upgradeTestTicket, "https://hub.example.com", TrustOptions{}, "1", "2", now)); err != nil {
		t.Fatal(err)
	}
	if fileExists(UpgradeClaimPath(stage)) {
		t.Fatal("写新作业时必须清掉旧认领")
	}
	writeClaim(t, stage, UpgradeClaim{ID: strings.Repeat("c", 32), PID: 7, At: 1})
	RemoveUpgradeJob(stage)
	if fileExists(UpgradeClaimPath(stage)) || fileExists(UpgradeJobPath(stage)) {
		t.Fatal("清理作业时认领也要一起删")
	}
	writeClaim(t, stage, UpgradeClaim{ID: upgradeTestID, PID: 7, At: 1})
	RemoveUpgradeClaim(stage)
	if fileExists(UpgradeClaimPath(stage)) {
		t.Fatal("RemoveUpgradeClaim 应删除认领文件")
	}
	RemoveUpgradeClaim("") // 空目录不是错误
}

// ---------- launchd / procd 的升级器参数（#338 / M5 切片 C） ----------

// posixSpecFixture 造一份 launchd 或 procd 的升级器参数（单元名与路径都是真实安装用的约定值）。
func posixSpecFixture(t *testing.T, manager string) UpdaterSpec {
	t.Helper()
	_, _, spec := updaterFixture(t)
	spec.Win = nil
	switch manager {
	case PosixManagerLaunchd:
		spec.Posix = &PosixUpdaterSpec{
			Manager: manager, Job: "com.relaymesh.agent.updater",
			JobFile: filepath.Join(UpgradeDir(spec.DataDir), "com.relaymesh.agent.updater.plist"),
		}
	case PosixManagerProcd:
		spec.Posix = &PosixUpdaterSpec{Manager: manager, Job: "relaymesh-agent-updater", JobFile: "/etc/init.d/relaymesh-agent-updater"}
	case PosixManagerUserland:
		// 用户态看护（#359）：没有单元，Job 只是个固定的名字；请求文件在看护的状态目录里（任意绝对目录，文件名是约定的）。
		spec.Posix = &PosixUpdaterSpec{Manager: manager, Job: "supervise", JobFile: filepath.Join(t.TempDir(), PosixUserlandRequestBase)}
	default:
		t.Fatalf("未知的服务管理器 %q", manager)
	}
	return spec
}

func skipPosixSpecOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("procd 的 /etc/init.d 路径在 Windows 上不是绝对路径；launchd / procd 的升级器不会在 Windows 上运行")
	}
}

func TestUpdaterSpecPosixValidation(t *testing.T) {
	skipPosixSpecOnWindows(t)
	for _, m := range []string{PosixManagerLaunchd, PosixManagerProcd, PosixManagerUserland} {
		good := posixSpecFixture(t, m)
		if err := good.validate(); err != nil {
			t.Fatalf("%s：合规的参数应通过: %v", m, err)
		}
	}

	elsewhere := filepath.Join(t.TempDir(), "other")
	type tc struct {
		manager string
		mutate  func(*UpdaterSpec)
	}
	for name, c := range map[string]tc{
		"同时给出 Windows 与 launchd 的小节": {PosixManagerLaunchd, func(s *UpdaterSpec) {
			_, _, w := updaterFixture(t)
			s.Win = w.Win
		}},
		"同时给出 Windows 与 procd 的小节": {PosixManagerProcd, func(s *UpdaterSpec) {
			_, _, w := updaterFixture(t)
			s.Win = w.Win
		}},
		"不认识的服务管理器":          {PosixManagerLaunchd, func(s *UpdaterSpec) { s.Posix.Manager = "systemd" }},
		"服务管理器为空":            {PosixManagerProcd, func(s *UpdaterSpec) { s.Posix.Manager = "" }},
		"launchd 的单元名带空格":    {PosixManagerLaunchd, func(s *UpdaterSpec) { s.Posix.Job = "com.relaymesh agent" }},
		"launchd 的单元名带路径分隔符": {PosixManagerLaunchd, func(s *UpdaterSpec) { s.Posix.Job = "../x" }},
		// 下面几条的单元文件名与（不合规的）单元名保持一致，文件位置的检查拦不住它们，只有「单元名要过白名单」这一条能拦：
		"launchd 的单元名带空格而 plist 名与它一致": {PosixManagerLaunchd, func(s *UpdaterSpec) {
			s.Posix.Job = "com.relaymesh agent"
			s.Posix.JobFile = filepath.Join(UpgradeDir(s.DataDir), s.Posix.Job+".plist")
		}},
		"launchd 的单元名以点开头而 plist 名与它一致": {PosixManagerLaunchd, func(s *UpdaterSpec) {
			s.Posix.Job = ".hidden"
			s.Posix.JobFile = filepath.Join(UpgradeDir(s.DataDir), s.Posix.Job+".plist")
		}},
		"procd 的服务名是 .. 而脚本路径与它一致": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.Job = ".."
			s.Posix.JobFile = "/etc/init.d/.."
		}},
		"procd 的服务名是 . 而脚本路径与它一致": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.Job = "."
			s.Posix.JobFile = "/etc/init.d/."
		}},
		"procd 的服务名带空格而脚本路径与它一致": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.Job = "relaymesh agent-updater"
			s.Posix.JobFile = "/etc/init.d/" + s.Posix.Job
		}},
		"procd 的服务名带分号而脚本路径与它一致": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.Job = "a;b"
			s.Posix.JobFile = "/etc/init.d/" + s.Posix.Job
		}},
		"procd 的服务名过长而脚本路径与它一致": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.Job = strings.Repeat("a", 129)
			s.Posix.JobFile = "/etc/init.d/" + s.Posix.Job
		}},
		"procd 的服务名为空":       {PosixManagerProcd, func(s *UpdaterSpec) { s.Posix.Job = "" }},
		"procd 的服务名带路径分隔符":   {PosixManagerProcd, func(s *UpdaterSpec) { s.Posix.Job = "a/b" }},
		"launchd 的单元文件是相对路径": {PosixManagerLaunchd, func(s *UpdaterSpec) { s.Posix.JobFile = "com.relaymesh.agent.updater.plist" }},
		"procd 的单元文件是相对路径":   {PosixManagerProcd, func(s *UpdaterSpec) { s.Posix.JobFile = "relaymesh-agent-updater" }},
		"launchd 的 plist 不在升级目录里": {PosixManagerLaunchd, func(s *UpdaterSpec) {
			s.Posix.JobFile = filepath.Join(elsewhere, s.Posix.Job+".plist")
		}},
		"launchd 的 plist 在升级目录的子目录里": {PosixManagerLaunchd, func(s *UpdaterSpec) {
			s.Posix.JobFile = filepath.Join(UpgradeDir(s.DataDir), "sub", s.Posix.Job+".plist")
		}},
		"launchd 的 plist 名字与单元名不符": {PosixManagerLaunchd, func(s *UpdaterSpec) {
			s.Posix.JobFile = filepath.Join(UpgradeDir(s.DataDir), "other.plist")
		}},
		"launchd 的单元文件不是 plist（没有后缀）": {PosixManagerLaunchd, func(s *UpdaterSpec) {
			s.Posix.JobFile = filepath.Join(UpgradeDir(s.DataDir), s.Posix.Job)
		}},
		"launchd 的参数里放了 procd 的 init 脚本路径": {PosixManagerLaunchd, func(s *UpdaterSpec) {
			s.Posix.JobFile = "/etc/init.d/" + s.Posix.Job
		}},
		"procd 的 init 脚本不在 /etc/init.d": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.JobFile = filepath.Join(elsewhere, s.Posix.Job)
		}},
		"procd 的 init 脚本在 /etc/init.d 的子目录里": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.JobFile = "/etc/init.d/sub/" + s.Posix.Job
		}},
		"procd 的 init 脚本用 .. 绕出 /etc/init.d": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.JobFile = "/etc/init.d/../rc.d/" + s.Posix.Job
		}},
		"procd 的 init 脚本名与服务名不符": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.JobFile = "/etc/init.d/relaymesh-agent"
		}},
		"procd 的参数里放了升级目录里的 plist": {PosixManagerProcd, func(s *UpdaterSpec) {
			s.Posix.JobFile = filepath.Join(UpgradeDir(s.DataDir), s.Posix.Job)
		}},
		// 用户态看护：请求文件由看护校验后消费，这里只守住「绝对路径 + 约定的文件名」，免得作业单被篡改成指向别的文件。
		"userland 的请求文件是相对路径": {PosixManagerUserland, func(s *UpdaterSpec) { s.Posix.JobFile = PosixUserlandRequestBase }},
		"userland 的请求文件名不是约定的": {PosixManagerUserland, func(s *UpdaterSpec) {
			s.Posix.JobFile = filepath.Join(filepath.Dir(s.Posix.JobFile), "txn.json")
		}},
		"userland 的请求文件是会话守护看护的": {PosixManagerUserland, func(s *UpdaterSpec) {
			s.Posix.JobFile = filepath.Join(filepath.Dir(s.Posix.JobFile), "holder.updater-request")
		}},
		"userland 的请求文件是 procd 的脚本": {PosixManagerUserland, func(s *UpdaterSpec) {
			s.Posix.JobFile = "/etc/init.d/" + s.Posix.Job
		}},
		"userland 的单元名带空格": {PosixManagerUserland, func(s *UpdaterSpec) { s.Posix.Job = "super vise" }},
		"userland 的单元名为空":  {PosixManagerUserland, func(s *UpdaterSpec) { s.Posix.Job = "" }},
	} {
		t.Run(name, func(t *testing.T) {
			s := posixSpecFixture(t, c.manager)
			p := *s.Posix
			s.Posix = &p
			c.mutate(&s)
			if err := s.validate(); err == nil {
				t.Fatal("不合规的参数应被拒绝")
			}
		})
	}
}

func TestAttachPosixUpdaterSpecRoundTripsAndRefusesBadParameters(t *testing.T) {
	skipPosixSpecOnWindows(t)
	for _, m := range []string{PosixManagerLaunchd, PosixManagerProcd, PosixManagerUserland} {
		t.Run(m, func(t *testing.T) {
			spec := posixSpecFixture(t, m)
			// updaterFixture 在每次调用时造新的临时目录：补写要用与作业单同一个数据目录。
			stage := UpgradeDir(spec.DataDir)
			now := time.Now()
			writeBasicJob(t, stage, now)
			before, err := os.ReadFile(UpgradeJobPath(stage))
			if err != nil {
				t.Fatal(err)
			}

			bad := spec
			bp := *spec.Posix
			bp.JobFile = "/etc/passwd"
			bad.Posix = &bp
			if err := AttachUpdaterSpec(stage, bad, now); err == nil {
				t.Fatal("单元文件指到不该动的文件时不能补写")
			}
			if after, err := os.ReadFile(UpgradeJobPath(stage)); err != nil || !bytes.Equal(after, before) {
				t.Fatalf("被拒绝的补写不该改动作业单: %v", err)
			}

			if err := AttachUpdaterSpec(stage, spec, now); err != nil {
				t.Fatal(err)
			}
			got, ok := ReadUpgradeJob(stage, now)
			if !ok || got.Updater == nil || got.Updater.Posix == nil || *got.Updater.Posix != *spec.Posix {
				t.Fatalf("launchd / procd 小节应原样读回: %v %+v", ok, got.Updater)
			}
			if got.Updater.Win != nil {
				t.Fatalf("不该凭空出现 Windows 小节: %+v", got.Updater.Win)
			}
		})
	}
}

func TestReadUpgradeJobRejectsABrokenPosixSection(t *testing.T) {
	skipPosixSpecOnWindows(t)
	spec := posixSpecFixture(t, PosixManagerProcd)
	stage := UpgradeDir(spec.DataDir)
	now := time.Now()
	writeBasicJob(t, stage, now)
	if err := AttachUpdaterSpec(stage, spec, now); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(UpgradeJobPath(stage))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	m["updater"].(map[string]any)["posix"].(map[string]any)["job_file"] = "/etc/init.d/../../etc/passwd"
	broken, _ := json.Marshal(m)
	if err := os.WriteFile(UpgradeJobPath(stage), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadUpgradeJob(stage, now); ok {
		t.Fatal("posix 小节被改坏（单元文件指到别处）的作业单不能用：升级器收尾时会删除它")
	}
}

func TestUpgradeClaimHeldOnlyForALivingOwner(t *testing.T) {
	_, stage, _ := updaterFixture(t)
	env := fakeTxnEnv(map[int]bool{424242: true}, "boot-1")
	if _, held := UpgradeClaimHeld(stage, env); held {
		t.Fatal("没有认领文件就不算有人持有")
	}

	claim := UpgradeClaim{ID: upgradeTestID, PID: 424242, BootID: "boot-1", At: 1}
	writeClaim(t, stage, claim)
	if got, held := UpgradeClaimHeld(stage, env); !held || got != claim {
		t.Fatalf("认领者还活着：应报告持有并带上认领内容: %v %+v", held, got)
	}

	if _, held := UpgradeClaimHeld(stage, fakeTxnEnv(map[int]bool{}, "boot-1")); held {
		t.Fatal("认领者进程已经不在：不算持有")
	}
	if _, held := UpgradeClaimHeld(stage, fakeTxnEnv(map[int]bool{424242: true}, "boot-2")); held {
		t.Fatal("主机重启过（开机标识变了）：就算同一个进程号被别的进程用了，也不算持有")
	}

	if err := os.WriteFile(UpgradeClaimPath(stage), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, held := UpgradeClaimHeld(stage, env); held {
		t.Fatal("认领文件损坏时不算持有（升级器会把它覆盖）")
	}
}
