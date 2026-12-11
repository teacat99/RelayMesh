package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 升级作业与进度上报（#338 / M5 切片 A）。要钉住的几件事：
//   - 汇报只是观测：先落盘、再尽力送出，Hub 不可达、拒绝、慢，都不影响调用方（升级本身）；
//   - 步骤按序号送达，断网后补报不乱序、不重复送已经送达的；
//   - 票据只在作业单与请求路径里，日志与错误信息里没有；
//   - Hub 回 404 就是「明确不要了」，停止汇报；其他失败才保留队列待补；
//   - Agent 连上 Hub 后的补报只读 + 只发，绝不改写升级进程拥有的队列；
//   - 过期、损坏、属于别次升级的作业与队列一律不用。

// hubReports 是一台假 Hub：只实现 POST /i/<票据>/report，并记下收到的汇报。
type hubReports struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	reports []termproto.UpgradeReport
	paths   []string
	ctypes  []string

	requests  atomic.Int32 // 所有请求（含被拒绝的）
	status    atomic.Int32 // 非 0：用这个状态码回应（302 会重定向到 /elsewhere）
	failFirst atomic.Int32 // 先回 503 的次数
	elsewhere atomic.Int32 // 重定向目标被访问的次数
}

func newHubReports(t *testing.T) *hubReports {
	t.Helper()
	h := &hubReports{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { h.elsewhere.Add(1) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		h.requests.Add(1)
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8192))
		if n := h.failFirst.Load(); n > 0 {
			h.failFirst.Add(-1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if st := int(h.status.Load()); st != 0 {
			if st == http.StatusFound {
				http.Redirect(w, r, "/elsewhere", http.StatusFound)
				return
			}
			w.WriteHeader(st)
			return
		}
		var rep termproto.UpgradeReport
		_ = json.Unmarshal(body, &rep)
		h.mu.Lock()
		h.reports = append(h.reports, rep)
		h.paths = append(h.paths, r.Method+" "+r.URL.Path)
		h.ctypes = append(h.ctypes, r.Header.Get("Content-Type"))
		h.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)
	return h
}

// steps 把收到的汇报写成 "步骤:序号" 的列表，便于一次断言整个序列。
func (h *hubReports) steps() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, r := range h.reports {
		out = append(out, r.Step+":"+strconv.FormatInt(r.Seq, 10))
	}
	return out
}

func (h *hubReports) wantSteps(want ...string) {
	h.t.Helper()
	if got := h.steps(); strings.Join(got, " ") != strings.Join(want, " ") {
		h.t.Fatalf("Hub 收到的汇报 = %v，期望 %v", got, want)
	}
}

// logLines 收集汇报器的日志（线程安全）。
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, strings.TrimSpace(fmt.Sprintf(format, args...)))
}

func (l *logLines) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// jobStage 写好一份指向假 Hub 的作业单，返回升级目录。
func jobStage(t *testing.T, hub *hubReports) string {
	t.Helper()
	stage := filepath.Join(t.TempDir(), "upgrade")
	job := NewUpgradeJob(upgradeTestID, upgradeTestTicket, hub.srv.URL, TrustOptions{Insecure: true}, "1.0.0", upgradeTestVersion, time.Now())
	if err := WriteUpgradeJob(stage, job); err != nil {
		t.Fatal(err)
	}
	return stage
}

func readQueueFile(t *testing.T, stage string) reportQueue {
	t.Helper()
	data, err := os.ReadFile(reportQueuePath(stage))
	if err != nil {
		t.Fatalf("应有进度队列文件: %v", err)
	}
	var q reportQueue
	if err := json.Unmarshal(data, &q); err != nil {
		t.Fatal(err)
	}
	return q
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// ---------- 作业单 ----------

func TestUpgradeJobRoundTripAndExpiry(t *testing.T) {
	stage := filepath.Join(t.TempDir(), "upgrade")
	now := time.Unix(1_800_000_000, 0)
	job := NewUpgradeJob(upgradeTestID, upgradeTestTicket, "https://hub.example.com/base", TrustOptions{Pins: []string{"sha256:" + strings.Repeat("ab", 32)}}, "1.0.0", "2.0.0", now)
	if err := WriteUpgradeJob(stage, job); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(UpgradeJobPath(stage)); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("作业单里有票据，只应有所有者可读写: %v %v", st, err)
		}
		if st, err := os.Stat(stage); err != nil || st.Mode().Perm() != 0o700 {
			t.Fatalf("升级目录应只有所有者可进入: %v %v", st, err)
		}
	}
	got, ok := ReadUpgradeJob(stage, now.Add(time.Minute))
	if !ok {
		t.Fatal("有效期内应读得到作业单")
	}
	if got.ID != upgradeTestID || got.Ticket != upgradeTestTicket || got.Server != "https://hub.example.com/base" ||
		got.FromVersion != "1.0.0" || got.ToVersion != "2.0.0" || got.Insecure || len(got.Pins) != 1 || got.V != 1 {
		t.Fatalf("作业单内容不对: %+v", got)
	}
	if got.Deadline-got.StartedAt != int64(UpgradeJobTTL/time.Second) {
		t.Fatalf("有效期应为 %v: %+v", UpgradeJobTTL, got)
	}
	if _, ok := ReadUpgradeJob(stage, now.Add(UpgradeJobTTL)); !ok {
		t.Fatal("截止时刻当秒仍应有效")
	}
	if _, ok := ReadUpgradeJob(stage, now.Add(UpgradeJobTTL+time.Second)); ok {
		t.Fatal("过了有效期就不能再用：票据不该一直有用")
	}
}

func TestUpgradeJobRejectsBadContent(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	good := NewUpgradeJob(upgradeTestID, upgradeTestTicket, "https://hub.example.com", TrustOptions{}, "1", "2", now)
	for name, mutate := range map[string]func(*UpgradeJob){
		"票据不是 32 位十六进制": func(j *UpgradeJob) { j.Ticket = "short" },
		"票据夹带路径":        func(j *UpgradeJob) { j.Ticket = strings.Repeat("a", 30) + "/." },
		"升级标识不合规":       func(j *UpgradeJob) { j.ID = "nope" },
		"Hub 地址为空":      func(j *UpgradeJob) { j.Server = "  " },
		"截止时间不晚于开始":     func(j *UpgradeJob) { j.Deadline = j.StartedAt },
	} {
		t.Run(name, func(t *testing.T) {
			stage := filepath.Join(t.TempDir(), "upgrade")
			j := good
			mutate(&j)
			if err := WriteUpgradeJob(stage, j); err == nil {
				t.Fatal("不合规的作业单不应写下")
			}
			if fileExists(UpgradeJobPath(stage)) {
				t.Fatal("拒绝时不应留下文件")
			}
		})
	}

	// 磁盘上被改坏的作业单一律不用。
	stage := filepath.Join(t.TempDir(), "upgrade")
	if err := WriteUpgradeJob(stage, good); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"不是 JSON":   "garbage",
		"版本号不认识":    `{"v":2,"id":"` + upgradeTestID + `","ticket":"` + upgradeTestTicket + `","server":"x","started_at":1,"deadline":9999999999}`,
		"票据被改成别的东西": `{"v":1,"id":"` + upgradeTestID + `","ticket":"../../etc","server":"x","started_at":1,"deadline":9999999999}`,
	} {
		if err := os.WriteFile(UpgradeJobPath(stage), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadUpgradeJob(stage, now); ok {
			t.Fatalf("%s：不该当作有效的作业单", name)
		}
	}
}

func TestWriteUpgradeJobDropsTheQueueOfThePreviousUpgrade(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	if err := os.WriteFile(reportQueuePath(stage), []byte(`{"job":"`+upgradeTestID+`","next_seq":3,"items":[{"seq":3,"step":"swapped"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteUpgradeJob(stage, NewUpgradeJob(strings.Repeat("c", 32), upgradeTestTicket, hub.srv.URL, TrustOptions{Insecure: true}, "1", "2", time.Now())); err != nil {
		t.Fatal(err)
	}
	if fileExists(reportQueuePath(stage)) {
		t.Fatal("新作业的序号从 1 开始，上一次升级遗留的队列必须清掉")
	}
}

func TestRemoveUpgradeJobRemovesBothFiles(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	r := NewUpgradeReporter(stage, ReporterOptions{})
	hub.status.Store(http.StatusServiceUnavailable)
	r.Report(termproto.UpgradeStepPrepared, "")
	r.Close(3 * time.Second)
	if !fileExists(UpgradeJobPath(stage)) || !fileExists(reportQueuePath(stage)) {
		t.Fatal("前提：作业单与队列都应在")
	}
	RemoveUpgradeJob(stage)
	if fileExists(UpgradeJobPath(stage)) || fileExists(reportQueuePath(stage)) {
		t.Fatal("两个文件都应删掉")
	}
	RemoveUpgradeJob("") // 空目录不是错误，也不能删到别处
}

// ---------- 上报器 ----------

func TestReporterDeliversStepsInOrderAndCleansUpAfterATerminalStep(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	logs := &logLines{}
	r := NewUpgradeReporter(stage, ReporterOptions{Logf: logs.logf})
	if r == nil || r.JobID() != upgradeTestID || r.ToVersion() != upgradeTestVersion {
		t.Fatalf("有效作业单应得到上报器: %+v", r)
	}

	for _, s := range []string{
		termproto.UpgradeStepPrepared, termproto.UpgradeStepBackedUp, termproto.UpgradeStepSwapped,
		termproto.UpgradeStepRestarted, termproto.UpgradeStepRollingBack,
	} {
		r.Report(s, "")
	}
	r.Report(termproto.UpgradeStepRolledBack, "新版本没有连上，已还原为旧版本")
	r.Close(5 * time.Second)

	hub.wantSteps("prepared:1", "backed_up:2", "swapped:3", "restarted:4", "rolling_back:5", "rolled_back:6")
	hub.mu.Lock()
	for i, p := range hub.paths {
		if p != "POST /i/"+upgradeTestTicket+"/report" {
			t.Errorf("第 %d 条的请求不对: %s", i+1, p)
		}
		if hub.ctypes[i] != "application/json" {
			t.Errorf("第 %d 条的 Content-Type 不对: %s", i+1, hub.ctypes[i])
		}
		if hub.reports[i].ID != upgradeTestID {
			t.Errorf("第 %d 条应带上升级标识: %+v", i+1, hub.reports[i])
		}
	}
	if last := hub.reports[5]; last.Detail != "新版本没有连上，已还原为旧版本" {
		t.Errorf("终态应带上原因: %+v", last)
	}
	hub.mu.Unlock()
	if fileExists(UpgradeJobPath(stage)) || fileExists(reportQueuePath(stage)) {
		t.Fatal("终态步骤已送达：作业单（含票据）与队列都应清掉")
	}
	if strings.Contains(logs.all(), upgradeTestTicket) {
		t.Fatalf("日志里不应出现票据: %s", logs.all())
	}
}

func TestReporterKeepsStepsWhileTheHubIsUnreachableAndSendsThemInOrderLater(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	r := NewUpgradeReporter(stage, ReporterOptions{})

	hub.failFirst.Store(1) // Hub 暂时不可用
	r.Report(termproto.UpgradeStepPrepared, "")
	r.Close(3 * time.Second)
	if q := readQueueFile(t, stage); len(q.Items) != 1 || q.Items[0].Step != "prepared" || q.NextSeq != 1 {
		t.Fatalf("没送达的步骤应留在队列里: %+v", q)
	}
	if got := hub.steps(); len(got) != 0 {
		t.Fatalf("不该有任何送达: %v", got)
	}
	if !fileExists(UpgradeJobPath(stage)) {
		t.Fatal("还没送完，作业单要留着等补报")
	}

	// Hub 恢复后，下一次汇报会把前面欠下的一并按序补上。
	r.Report(termproto.UpgradeStepSwapped, "")
	r.Close(3 * time.Second)
	hub.wantSteps("prepared:1", "swapped:2")
	if q := readQueueFile(t, stage); len(q.Items) != 0 || q.NextSeq != 2 {
		t.Fatalf("送达的步骤应从队列里划掉，序号继续递增: %+v", q)
	}
}

func TestReporterNeverBlocksOnASlowHub(t *testing.T) {
	block := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(block) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	t.Cleanup(func() { unblock(); srv.Close() })
	stage := filepath.Join(t.TempDir(), "upgrade")
	if err := WriteUpgradeJob(stage, NewUpgradeJob(upgradeTestID, upgradeTestTicket, srv.URL, TrustOptions{Insecure: true}, "1", "2", time.Now())); err != nil {
		t.Fatal(err)
	}
	// 单次请求的超时给足 2 秒：Report 若会等 Hub，三次调用至少要 6 秒；它们实际只落盘。
	r := NewUpgradeReporter(stage, ReporterOptions{Timeout: 2 * time.Second})

	start := time.Now()
	for _, s := range []string{termproto.UpgradeStepPrepared, termproto.UpgradeStepBackedUp, termproto.UpgradeStepSwapped} {
		r.Report(s, "")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Report 不得等 Hub：3 次调用用了 %v", took)
	}
	// Close 的等待由调用方给的上限封顶，不管请求还要多久。
	start = time.Now()
	r.Close(300 * time.Millisecond)
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("Close 应在给定的上限内返回，用了 %v", took)
	}
	if q := readQueueFile(t, stage); len(q.Items) != 3 {
		t.Fatalf("慢 Hub 没有应答，三步都应留在队列里: %+v", q)
	}
	// 放行之后让后台的送出收尾，免得它在测试结束、临时目录被清理之后还在写文件。
	unblock()
	r.Close(5 * time.Second)
}

func TestReporterStopsWhenTheHubRefusesTheTicket(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	logs := &logLines{}
	r := NewUpgradeReporter(stage, ReporterOptions{Logf: logs.logf})

	hub.status.Store(http.StatusNotFound)
	r.Report(termproto.UpgradeStepPrepared, "")
	r.Close(3 * time.Second)
	if hub.requests.Load() != 1 {
		t.Fatalf("应只试一次: %d", hub.requests.Load())
	}
	if fileExists(UpgradeJobPath(stage)) || fileExists(reportQueuePath(stage)) {
		t.Fatal("Hub 明确不要了：作业单与队列都应清掉，票据不再留在磁盘上")
	}

	// 之后同一个上报器不再尝试，也不再往磁盘上写东西。Report 返回时队列文件就不该重新出现
	// （不能等 Close：Close 在已停止的情况下会再清一次，把这里的错误盖住）。
	r.Report(termproto.UpgradeStepSwapped, "")
	if fileExists(reportQueuePath(stage)) {
		t.Fatal("被拒绝后 Report 不应再把步骤写回磁盘队列")
	}
	r.Close(time.Second)
	if hub.requests.Load() != 1 || fileExists(reportQueuePath(stage)) {
		t.Fatalf("被拒绝后不应再汇报: requests=%d", hub.requests.Load())
	}
	if !strings.Contains(logs.all(), "不再接收") || strings.Contains(logs.all(), upgradeTestTicket) {
		t.Fatalf("应说明停止汇报的原因，且不含票据: %s", logs.all())
	}
}

func TestReporterTreatsOtherFailuresAsRetryable(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusForbidden, http.StatusFound} {
		hub := newHubReports(t)
		stage := jobStage(t, hub)
		r := NewUpgradeReporter(stage, ReporterOptions{})
		hub.status.Store(int32(status))
		r.Report(termproto.UpgradeStepSwapped, "")
		r.Close(3 * time.Second)
		if q := readQueueFile(t, stage); len(q.Items) != 1 {
			t.Errorf("HTTP %d 应保留队列待补: %+v", status, q)
		}
		if !fileExists(UpgradeJobPath(stage)) {
			t.Errorf("HTTP %d 不应清掉作业单", status)
		}
		if hub.elsewhere.Load() != 0 {
			t.Errorf("HTTP %d：不得跟随重定向（票据在路径里）", status)
		}
	}
}

func TestReporterNeverLeaksTheTicketIntoLogs(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	logs := &logLines{}
	r := NewUpgradeReporter(stage, ReporterOptions{Logf: logs.logf})
	hub.srv.Close() // 连接被拒绝：Go 的错误信息里会带完整 URL，也就是票据

	r.Report(termproto.UpgradeStepPrepared, "")
	r.Close(3 * time.Second)
	if logs.all() == "" {
		t.Fatal("前提：送不出去应留下一条日志")
	}
	if strings.Contains(logs.all(), upgradeTestTicket) {
		t.Fatalf("日志里不应出现票据: %s", logs.all())
	}
	if q := readQueueFile(t, stage); len(q.Items) != 1 {
		t.Fatalf("没送达的步骤应留在队列里: %+v", q)
	}
}

func TestReporterIgnoresUnknownStepsAndNilIsSafe(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	r := NewUpgradeReporter(stage, ReporterOptions{})
	for _, s := range []string{"", "confirmed", "nonsense", "Prepared"} {
		r.Report(s, "x")
	}
	r.Close(time.Second)
	if hub.requests.Load() != 0 || fileExists(reportQueuePath(stage)) {
		t.Fatalf("不认识的步骤（含 confirmed：成功以握手为准）不应入队或送出: requests=%d", hub.requests.Load())
	}

	var nilReporter *UpgradeReporter
	nilReporter.Report(termproto.UpgradeStepPrepared, "")
	nilReporter.Complete()
	nilReporter.Flush()
	nilReporter.Close(time.Millisecond)
	if nilReporter.JobID() != "" || nilReporter.ToVersion() != "" {
		t.Fatal("nil 上报器的访问器应返回空串")
	}
	if NewUpgradeReporter("", ReporterOptions{}) != nil {
		t.Fatal("没有升级目录就没有上报器")
	}
	if NewUpgradeReporter(filepath.Join(t.TempDir(), "none"), ReporterOptions{}) != nil {
		t.Fatal("没有作业单就没有上报器")
	}
}

func TestReporterSanitizesDetail(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	r := NewUpgradeReporter(stage, ReporterOptions{})
	r.Report(termproto.UpgradeStepFailed, "bad\x1b[31m\x00 "+strings.Repeat("长", 1000))
	r.Close(3 * time.Second)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.reports) != 1 {
		t.Fatalf("应送达一条: %+v", hub.reports)
	}
	d := hub.reports[0].Detail
	if strings.ContainsAny(d, "\x1b\x00") || len([]rune(d)) > termproto.MaxUpgradeDetailRunes {
		t.Fatalf("说明应去掉控制字符并限长: %q", d)
	}
}

// 净化发生在入队时，而不只是读队列或送出时：Hub 不可达期间留在磁盘上的队列本身就该是干净的。
func TestReporterSanitizesDetailBeforeItReachesTheDiskQueue(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	r := NewUpgradeReporter(stage, ReporterOptions{})
	hub.status.Store(http.StatusServiceUnavailable)
	r.Report(termproto.UpgradeStepFailed, "bad\x1b[31m\x00 "+strings.Repeat("长", 1000))
	r.Close(3 * time.Second)
	raw, err := os.ReadFile(reportQueuePath(stage))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `\u001b`) || strings.Contains(string(raw), `\u0000`) {
		t.Fatalf("落盘的队列里不应有控制字符: %s", raw)
	}
	q := readQueueFile(t, stage)
	if len(q.Items) != 1 || len([]rune(q.Items[0].Detail)) > termproto.MaxUpgradeDetailRunes {
		t.Fatalf("落盘的说明应限长: %+v", q)
	}
}

func TestReporterDropsTheOldestStepsBeyondTheCap(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	r := NewUpgradeReporter(stage, ReporterOptions{})
	hub.status.Store(http.StatusServiceUnavailable)
	for i := 0; i < maxReportQueue+6; i++ {
		r.Report(termproto.UpgradeStepSwapped, "")
	}
	r.Close(5 * time.Second)
	q := readQueueFile(t, stage)
	if len(q.Items) != maxReportQueue || q.Items[0].Seq != 7 || q.Items[len(q.Items)-1].Seq != int64(maxReportQueue+6) || q.NextSeq != int64(maxReportQueue+6) {
		t.Fatalf("队列应只留最新的 %d 步，序号保持单调: first=%d last=%d next=%d len=%d",
			maxReportQueue, q.Items[0].Seq, q.Items[len(q.Items)-1].Seq, q.NextSeq, len(q.Items))
	}
}

func TestReporterIgnoresAQueueThatBelongsToAnotherJob(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	stale := `{"job":"` + strings.Repeat("d", 32) + `","next_seq":9,"items":[{"seq":9,"step":"failed","detail":"上一次"}]}`
	if err := os.WriteFile(reportQueuePath(stage), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewUpgradeReporter(stage, ReporterOptions{})
	r.Report(termproto.UpgradeStepPrepared, "")
	r.Close(3 * time.Second)
	hub.wantSteps("prepared:1")
}

func TestReporterSkipsCorruptQueueEntries(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	// 序号倒退、步骤不认识的条目一律丢掉，剩下的照常按序送。
	q := `{"job":"` + upgradeTestID + `","next_seq":4,"items":[{"seq":2,"step":"swapped"},{"seq":1,"step":"prepared"},{"seq":3,"step":"bogus"},{"seq":4,"step":"restarted"}]}`
	if err := os.WriteFile(reportQueuePath(stage), []byte(q), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewUpgradeReporter(stage, ReporterOptions{})
	r.Flush()
	r.Close(3 * time.Second)
	hub.wantSteps("swapped:2", "restarted:4")
}

func TestNewUpgradeReporterRemovesAnExpiredOrBrokenJob(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	late := func() time.Time { return time.Now().Add(UpgradeJobTTL + time.Minute) }
	if err := os.WriteFile(reportQueuePath(stage), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := NewUpgradeReporter(stage, ReporterOptions{Now: late}); r != nil {
		t.Fatal("过期的作业不该得到上报器")
	}
	if fileExists(UpgradeJobPath(stage)) || fileExists(reportQueuePath(stage)) {
		t.Fatal("过期的作业单应顺手清掉：票据不该一直留在磁盘上")
	}

	stage = filepath.Join(t.TempDir(), "upgrade")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(UpgradeJobPath(stage), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if NewUpgradeReporter(stage, ReporterOptions{}) != nil || fileExists(UpgradeJobPath(stage)) {
		t.Fatal("损坏的作业单应清掉")
	}
}

func TestReporterCompleteLetsCloseRemoveTheJobWithoutReporting(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	r := NewUpgradeReporter(stage, ReporterOptions{})
	r.Report(termproto.UpgradeStepRestarted, "")
	r.Complete() // 新版本连上了：成功以握手为准，不再汇报
	r.Close(3 * time.Second)
	hub.wantSteps("restarted:1")
	if fileExists(UpgradeJobPath(stage)) || fileExists(reportQueuePath(stage)) {
		t.Fatal("成功收尾后作业单与队列应清掉")
	}
}

func TestReporterClientRefusesPlainHTTPUnlessTheAgentWasInsecure(t *testing.T) {
	hub := newHubReports(t)
	stage := filepath.Join(t.TempDir(), "upgrade")
	// 作业单里没有 Insecure：明文 http 地址一律不发（与 Agent 自己连接 Hub 的规则一致，票据不会走明文）。
	if err := WriteUpgradeJob(stage, NewUpgradeJob(upgradeTestID, upgradeTestTicket, hub.srv.URL, TrustOptions{}, "1", "2", time.Now())); err != nil {
		t.Fatal(err)
	}
	logs := &logLines{}
	r := NewUpgradeReporter(stage, ReporterOptions{Logf: logs.logf})
	r.Report(termproto.UpgradeStepPrepared, "")
	r.Close(3 * time.Second)
	if hub.requests.Load() != 0 {
		t.Fatalf("不得向明文地址发出带票据的请求: %d", hub.requests.Load())
	}
	if !strings.Contains(logs.all(), "明文") || strings.Contains(logs.all(), upgradeTestTicket) {
		t.Fatalf("应说明原因且不含票据: %s", logs.all())
	}
	if q := readQueueFile(t, stage); len(q.Items) != 1 {
		t.Fatalf("步骤仍应留在队列里: %+v", q)
	}
}

// ---------- Agent 连上 Hub 之后的补报（只读 + 只发） ----------

func TestFlushUpgradeReportsIsReadOnlyAndKeepsTheOwnersQueue(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	owner := NewUpgradeReporter(stage, ReporterOptions{})
	hub.status.Store(http.StatusServiceUnavailable)
	owner.Report(termproto.UpgradeStepPrepared, "")
	owner.Report(termproto.UpgradeStepSwapped, "")
	owner.Close(3 * time.Second)
	before, err := os.ReadFile(reportQueuePath(stage))
	if err != nil {
		t.Fatal(err)
	}

	hub.status.Store(0) // Hub 恢复
	FlushUpgradeReports(stage, nil)
	hub.wantSteps("prepared:1", "swapped:2")
	after, err := os.ReadFile(reportQueuePath(stage))
	if err != nil || string(after) != string(before) {
		t.Fatalf("补报只读不写：升级进程仍在写队列，两边不能互相覆盖。\nbefore=%s\nafter=%s (%v)", before, after, err)
	}
	if !fileExists(UpgradeJobPath(stage)) {
		t.Fatal("没有终态步骤送达，作业单应保留")
	}
}

func TestFlushUpgradeReportsCleansUpAfterATerminalStep(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	owner := NewUpgradeReporter(stage, ReporterOptions{})
	hub.status.Store(http.StatusServiceUnavailable)
	owner.Report(termproto.UpgradeStepRollingBack, "")
	owner.Report(termproto.UpgradeStepRolledBack, "已还原")
	owner.Close(3 * time.Second)
	if !fileExists(UpgradeJobPath(stage)) {
		t.Fatal("前提：升级进程没能送出终态")
	}

	hub.status.Store(0)
	FlushUpgradeReports(stage, nil)
	hub.wantSteps("rolling_back:1", "rolled_back:2")
	if fileExists(UpgradeJobPath(stage)) || fileExists(reportQueuePath(stage)) {
		t.Fatal("终态已由补报送达，作业单与队列应清掉")
	}
}

func TestFlushUpgradeReportsWithoutAJobDoesNothing(t *testing.T) {
	FlushUpgradeReports(filepath.Join(t.TempDir(), "none"), nil)
	FlushUpgradeReports("", nil)
}

func TestSendOnlyReporterNeverAddsSteps(t *testing.T) {
	hub := newHubReports(t)
	stage := jobStage(t, hub)
	r := NewUpgradeReporter(stage, ReporterOptions{SendOnly: true})
	r.Report(termproto.UpgradeStepPrepared, "")
	r.Close(time.Second)
	if hub.requests.Load() != 0 || fileExists(reportQueuePath(stage)) {
		t.Fatal("只发不记的上报器不应产生任何步骤")
	}
}

// ---------- 名字与事务日志对齐 ----------

func TestUpgradeStepNamesMatchTheTransactionStates(t *testing.T) {
	// 上报接口的步骤名与事务日志的状态名是同一套：升级进程把状态原样汇报，不做翻译。
	pairs := map[string]string{
		TxnPrepared:    termproto.UpgradeStepPrepared,
		TxnBackedUp:    termproto.UpgradeStepBackedUp,
		TxnSwapped:     termproto.UpgradeStepSwapped,
		TxnRestarted:   termproto.UpgradeStepRestarted,
		TxnRollingBack: termproto.UpgradeStepRollingBack,
		TxnRolledBack:  termproto.UpgradeStepRolledBack,
		TxnInterrupted: termproto.UpgradeStepInterrupted,
		TxnFailed:      termproto.UpgradeStepFailed,
	}
	for state, step := range pairs {
		if state != step {
			t.Errorf("事务状态 %q 与上报步骤 %q 必须同名", state, step)
		}
		if !termproto.ValidUpgradeStep(state) {
			t.Errorf("事务状态 %q 应是合法的上报步骤", state)
		}
	}
	if termproto.ValidUpgradeStep(TxnConfirmed) {
		t.Error("成功（confirmed）以新版本的握手为准，不是上报步骤")
	}
	for _, step := range []string{TxnRolledBack, TxnInterrupted, TxnFailed} {
		if !termproto.UpgradeStepTerminal(step) {
			t.Errorf("%q 应是终态步骤", step)
		}
	}
	for _, step := range []string{TxnPrepared, TxnBackedUp, TxnSwapped, TxnRestarted, TxnRollingBack} {
		if termproto.UpgradeStepTerminal(step) {
			t.Errorf("%q 不是终态步骤", step)
		}
	}
}
