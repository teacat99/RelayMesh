//go:build !windows

// 升级进程的进度汇报（#338 / M5 切片 A）：Web / 自动升级交接出来的升级，每前进一步就向 Hub 汇报一次。
// 要钉住的几件事：
//   - 事务日志每迁移一次状态就汇报一次，按序号送达；成功不汇报（以新版本的握手为准）；
//   - 汇报只是观测：没有作业单、作业单对不上、Hub 不可达或拒绝，升级与回滚照常进行，结果不变；
//   - Hub 暂时不可达时步骤留在本地，Agent 连上之后补报（只读 + 只发）；
//   - 票据不进命令行、不进日志。

package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

const (
	reportTestID     = "00112233445566778899aabbccddeeff"
	reportTestTicket = "0123456789abcdef0123456789abcdef"
)

// reportHub 是一台假 Hub：只实现 POST /i/<票据>/report。
type reportHub struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	got      []termproto.UpgradeReport
	paths    []string
	requests atomic.Int32
	status   atomic.Int32 // 非 0：用这个状态码回应
}

func newReportHub(t *testing.T) *reportHub {
	t.Helper()
	h := &reportHub{t: t}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.requests.Add(1)
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8192))
		if st := int(h.status.Load()); st != 0 {
			w.WriteHeader(st)
			return
		}
		var rep termproto.UpgradeReport
		_ = json.Unmarshal(body, &rep)
		h.mu.Lock()
		h.got = append(h.got, rep)
		h.paths = append(h.paths, r.Method+" "+r.URL.Path)
		h.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *reportHub) steps() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, r := range h.got {
		out = append(out, r.Step+":"+strconv.FormatInt(r.Seq, 10))
	}
	return out
}

func (h *reportHub) wantSteps(want ...string) {
	h.t.Helper()
	if got := h.steps(); strings.Join(got, " ") != strings.Join(want, " ") {
		h.t.Fatalf("Hub 收到的汇报 = %v，期望 %v", got, want)
	}
}

func (h *reportHub) detailOf(step string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.got {
		if r.Step == step {
			return r.Detail
		}
	}
	return ""
}

// attachJob 模拟 Agent 在交接之前写下的作业单：指向假 Hub，目标版本与这次升级一致。
func (a *autoUpgrade) attachJob(t *testing.T, hub *reportHub, to string) {
	t.Helper()
	job := agent.NewUpgradeJob(reportTestID, reportTestTicket, hub.srv.URL, agent.TrustOptions{Insecure: true}, "1.7.0-test", to, time.Now())
	if err := agent.WriteUpgradeJob(agent.UpgradeDir(a.dataDir), job); err != nil {
		t.Fatal(err)
	}
}

func (a *autoUpgrade) jobFiles() (job, queue bool) {
	_, e1 := os.Lstat(agent.UpgradeJobPath(agent.UpgradeDir(a.dataDir)))
	_, e2 := os.Lstat(filepath.Join(agent.UpgradeDir(a.dataDir), "report-queue.json"))
	return e1 == nil, e2 == nil
}

func (a *autoUpgrade) stderr() string {
	return a.env.Stderr.(*syncBuffer).String()
}

// noTicketAnywhere 断言票据没有出现在升级进程的命令行、输出里。
func (a *autoUpgrade) noTicketAnywhere(t *testing.T, res upgradeResult) {
	t.Helper()
	for name, text := range map[string]string{
		"服务管理器命令": strings.Join(a.h.cmds, "\n"),
		"升级结果命令":  strings.Join(res.Commands, "\n"),
		"标准错误":    a.stderr(),
		"标准输出":    a.env.Stdout.(*syncBuffer).String(),
	} {
		if strings.Contains(text, reportTestTicket) {
			t.Errorf("%s里出现了票据: %s", name, text)
		}
	}
}

func TestUpgradeReportsEveryStepOfASuccessfulUpgradeButNotTheSuccessItself(t *testing.T) {
	a := newAutoUpgrade(t)
	hub := newReportHub(t)
	a.attachJob(t, hub, "1.8.0")
	a.onRestart(func(int) { a.markOnline(t, "1.8.0") })

	res, err := a.run()
	if err != nil {
		t.Fatal(err)
	}
	if !res.Confirmed {
		t.Fatalf("升级应成功: %+v", res)
	}
	// 成功以新版本自己的握手为准：升级进程只汇报到「已重启」，不再为成功多报一次（那时 Hub 的升级窗口早已随握手关闭）。
	hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4")
	hub.mu.Lock()
	for i, p := range hub.paths {
		if p != "POST /i/"+reportTestTicket+"/report" {
			t.Errorf("第 %d 条请求不对: %s", i+1, p)
		}
		if hub.got[i].ID != reportTestID {
			t.Errorf("第 %d 条应带上升级标识: %+v", i+1, hub.got[i])
		}
	}
	hub.mu.Unlock()
	if job, queue := a.jobFiles(); job || queue {
		t.Fatalf("成功收尾后作业单（含票据）与队列都应清掉: job=%v queue=%v", job, queue)
	}
	a.noTicketAnywhere(t, res)
}

func TestUpgradeReportsTheRollbackAndItsReason(t *testing.T) {
	a := newAutoUpgrade(t)
	a.opts.timeout = 3 * time.Second
	hub := newReportHub(t)
	a.attachJob(t, hub, "1.8.0")
	a.onRestart(func(n int) {
		if n == 2 { // 第二次重启发生在还原之后：起来的是旧版本，它会连上
			a.markOnline(t, a.env.Version)
		}
	})

	res, err := a.run()
	if err == nil {
		t.Fatal("回滚不是成功，应返回错误")
	}
	hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4", "rolling_back:5", "rolled_back:6")
	if d := hub.detailOf("rolling_back"); !strings.Contains(d, "没有在 3 秒内连上服务端") {
		t.Errorf("开始还原时应说明原因: %q", d)
	}
	if d := hub.detailOf("rolled_back"); !strings.Contains(d, "已还原为旧版本并确认它重新连上了服务端") {
		t.Errorf("终态应说明结果: %q", d)
	}
	if job, queue := a.jobFiles(); job || queue {
		t.Fatalf("终态已送达，作业单与队列应清掉: job=%v queue=%v", job, queue)
	}
	a.noTicketAnywhere(t, res)
}

func TestUpgradeReportsAFailureWhenTheRolledBackVersionStaysOffline(t *testing.T) {
	a := newAutoUpgrade(t)
	a.opts.timeout = 2 * time.Second
	hub := newReportHub(t)
	a.attachJob(t, hub, "1.8.0")

	if _, err := a.run(); err == nil {
		t.Fatal("应返回错误")
	}
	got := hub.steps()
	if len(got) == 0 || !strings.HasPrefix(got[len(got)-1], "failed:") {
		t.Fatalf("旧版本也没上线，应以 failed 收尾: %v", got)
	}
	if d := hub.detailOf("failed"); !strings.Contains(d, "需要人工检查") {
		t.Errorf("终态应说明需要人工处理: %q", d)
	}
}

func TestUpgradeReportsAnAbortBeforeTheSwapAsInterrupted(t *testing.T) {
	a := newAutoUpgrade(t)
	hub := newReportHub(t)
	a.attachJob(t, hub, "1.8.0")
	// 旧程序的备份位置被一个目录占着：留不下备份就不动手。
	if err := os.MkdirAll(filepath.Join(a.h.sys.p(sysAgentBin+".prev"), "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := a.run(); err == nil {
		t.Fatal("应在动手之前放弃")
	}
	hub.wantSteps("prepared:1", "interrupted:2")
	if d := hub.detailOf("interrupted"); !strings.Contains(d, "无法保存旧版本") {
		t.Errorf("应说明放弃的原因: %q", d)
	}
}

func TestUpgradeReportsDeferralWhenTheHostIsAboutToShutDown(t *testing.T) {
	a := newAutoUpgrade(t)
	hub := newReportHub(t)
	a.attachJob(t, hub, "1.8.0")
	a.h.sys.host = stoppingProbe()

	if _, err := a.run(); err == nil {
		t.Fatal("应顺延并返回错误")
	}
	// 事务日志还没建（什么都没改）就顺延了：只有一条 interrupted。
	hub.wantSteps("interrupted:1")
	if d := hub.detailOf("interrupted"); !strings.Contains(d, "主机正在关机或即将重启") {
		t.Errorf("应说明顺延的原因: %q", d)
	}
}

func TestUpgradeWithoutAJobReportsNothingAndUpgradesAsBefore(t *testing.T) {
	a := newAutoUpgrade(t) // 没有作业单：手动执行 upgrade --auto-rollback，或者旧版本 Agent 交接
	hub := newReportHub(t)
	a.onRestart(func(int) { a.markOnline(t, "1.8.0") })
	res, err := a.run()
	if err != nil || !res.Confirmed {
		t.Fatalf("升级应照常成功: %+v %v", res, err)
	}
	if hub.requests.Load() != 0 {
		t.Fatalf("没有作业单就不该有任何汇报: %d", hub.requests.Load())
	}
}

func TestUpgradeIgnoresAJobForAnotherVersion(t *testing.T) {
	a := newAutoUpgrade(t)
	hub := newReportHub(t)
	a.attachJob(t, hub, "9.9.9") // 作业单是另一次升级留下的（目标版本对不上）：别把这次升级汇报到那一次头上
	a.onRestart(func(int) { a.markOnline(t, "1.8.0") })
	if _, err := a.run(); err != nil {
		t.Fatal(err)
	}
	if hub.requests.Load() != 0 {
		t.Fatalf("对不上的作业单不该产生汇报: %d", hub.requests.Load())
	}
	if job, _ := a.jobFiles(); !job {
		t.Fatal("别人的作业单不该被这次升级删掉")
	}
}

func TestUpgradeIsUnaffectedWhenTheHubIsDown(t *testing.T) {
	a := newAutoUpgrade(t)
	hub := newReportHub(t)
	a.attachJob(t, hub, "1.8.0")
	hub.srv.Close() // 连接被拒绝
	a.onRestart(func(int) { a.markOnline(t, "1.8.0") })

	start := time.Now()
	res, err := a.run()
	if err != nil || !res.Confirmed {
		t.Fatalf("Hub 不可达不能影响升级: %+v %v", res, err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("汇报不得拖慢升级: %v", took)
	}
	if got := a.h.read(t, sysAgentBin); got != newAgentBody {
		t.Fatalf("程序应已换成新版本: %q", got)
	}
	a.noTicketAnywhere(t, res)
}

func TestUpgradeStopsReportingWhenTheHubRefusesButStillUpgrades(t *testing.T) {
	a := newAutoUpgrade(t)
	hub := newReportHub(t)
	hub.status.Store(http.StatusNotFound) // 升级窗口被管理员关了，或 Hub 重启过
	a.attachJob(t, hub, "1.8.0")
	a.onRestart(func(int) { a.markOnline(t, "1.8.0") })

	res, err := a.run()
	if err != nil || !res.Confirmed {
		t.Fatalf("被 Hub 拒绝不能影响升级: %+v %v", res, err)
	}
	if n := hub.requests.Load(); n != 1 {
		t.Fatalf("404 是「明确不要了」，应只试一次: %d", n)
	}
	if job, queue := a.jobFiles(); job || queue {
		t.Fatalf("作业单与队列应清掉: job=%v queue=%v", job, queue)
	}
}

func TestRolledBackStepsStayLocalWhileTheHubIsDownAndTheAgentReportsThemLater(t *testing.T) {
	a := newAutoUpgrade(t)
	a.opts.timeout = 2 * time.Second
	hub := newReportHub(t)
	a.attachJob(t, hub, "1.8.0")
	hub.status.Store(http.StatusServiceUnavailable) // Hub 暂时不可用（例如正在热更）
	a.onRestart(func(n int) {
		if n == 2 {
			a.markOnline(t, a.env.Version)
		}
	})

	res, err := a.run()
	if err == nil {
		t.Fatal("回滚应返回错误")
	}
	// 升级与回滚照常完成；汇报送不出去，留在本地等补报。
	if got := a.h.read(t, sysAgentBin); got != oldAgentBody {
		t.Fatalf("应还原为旧程序: %q", got)
	}
	job, queue := a.jobFiles()
	if !job || !queue {
		t.Fatalf("没送达的步骤应留在本地: job=%v queue=%v", job, queue)
	}
	data, rerr := os.ReadFile(filepath.Join(agent.UpgradeDir(a.dataDir), "report-queue.json"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, want := range []string{`"step":"prepared"`, `"step":"swapped"`, `"step":"rolling_back"`, `"step":"rolled_back"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("队列里应有 %s: %s", want, data)
		}
	}
	a.noTicketAnywhere(t, res)

	// 旧版本（还原后）的 Agent 连上 Hub 之后补报：按序全部送到，终态送达后作业单与队列清掉。
	hub.status.Store(0)
	agent.FlushUpgradeReports(agent.UpgradeDir(a.dataDir), nil)
	got := hub.steps()
	if len(got) < 2 || !strings.HasPrefix(got[0], "prepared:1") || !strings.HasPrefix(got[len(got)-1], "rolled_back:") {
		t.Fatalf("补报应按序送出全部步骤并以 rolled_back 收尾: %v", got)
	}
	if job, queue := a.jobFiles(); job || queue {
		t.Fatalf("补报送达终态后，作业单与队列应清掉: job=%v queue=%v", job, queue)
	}
}
