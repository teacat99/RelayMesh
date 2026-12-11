package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 升级作业与进度上报（#338 / M5 切片 A）。
//
// Web 一键升级的最后一步由另一个进程完成（relaymesh-agent upgrade --auto-rollback，在 Agent 的进程树之外启动）：
// 它替换程序、重启服务、等新版本连上 Hub，连不上就还原。这段时间里旧 Agent 已经被重启、没有人再向 Hub 汇报，
// Hub 只能干等到「新版本握手」或超时。本文件让升级进程自己把每一步告诉 Hub：
//
//	<升级目录>/job.json          Agent 在交接之前写下的「作业单」：升级标识、一次性票据、Hub 地址与信任方式（0600，15 分钟内有效）
//	<升级目录>/report-queue.json 升级进程的本地进度队列：先落盘，再尽力 POST <Hub>/i/<票据>/report；Hub 暂时不可达时留着，下次补报
//
// 约束：
//   - 汇报只是观测：Hub 不据此做任何决定（以新版本的握手为准），升级与回滚本身绝不依赖它送达；
//   - 票据只在作业文件与请求路径里出现：不进命令行、不进日志（错误信息里的票据一律抹掉）；
//   - Hub 回 404 是「明确不要了」（票据 / 窗口 / 作业已不在）：不再重试；网络错误、5xx、429 才保留队列待补；
//   - 队列文件只有升级进程一个写入者：Agent 连上 Hub 后的补报是只读 + 只发（SendOnly），Hub 按序号去重，重复无害。
const (
	upgradeJobFile    = "job.json"
	reportQueueFile   = "report-queue.json"
	upgradeJobVersion = 1

	// UpgradeJobTTL 是升级作业的有效期：自交接起超过它，作业文件与队列一律作废并清掉（票据不应一直留在磁盘上）。
	UpgradeJobTTL = 15 * time.Minute

	// maxReportQueue 是本地队列最多保留的步骤数（一次升级最多十来步，超过说明出了问题，丢最旧的）。
	maxReportQueue = 64

	defaultReportTimeout = 3 * time.Second
)

// UpgradeJob 是 Agent 交接前写下的升级作业单。
type UpgradeJob struct {
	V int `json:"v"`
	// ID 是这次升级的标识（Hub 在 upgrade 帧里给出的）。
	ID string `json:"id"`
	// Ticket 是 Hub 随帧给出的一次性升级票据：同时是 /i/<票据>/ 上报接口的凭据。
	Ticket string `json:"ticket"`
	// Server 是 Hub 的 HTTP(S) 基地址（来自 Agent 自己配置的服务端，不接受 Hub 在帧里指定）。
	Server string `json:"server"`
	// Pins / Insecure 是连接 Hub 时的信任方式，与 Agent 自己一致。
	Pins     []string `json:"pins,omitempty"`
	Insecure bool     `json:"insecure,omitempty"`

	FromVersion string `json:"from_version,omitempty"`
	ToVersion   string `json:"to_version,omitempty"`
	StartedAt   int64  `json:"started_at"`
	// Deadline 是作业失效的时刻（Unix 秒）。
	Deadline int64 `json:"deadline"`
	// Updater 是专用升级器的执行参数（Windows / macOS / OpenWrt；Linux 的升级进程靠命令行，不用它）：
	// Agent 在交接前补写；缺失的作业单只能用来汇报，升级器拒绝据此执行。
	Updater *UpdaterSpec `json:"updater,omitempty"`
}

func (j UpgradeJob) validate() error {
	switch {
	case !termproto.ValidUpgradeID(j.ID):
		return errors.New("升级标识格式不对")
	case !termproto.ValidUpgradeTicket(j.Ticket):
		return errors.New("升级票据格式不对")
	case strings.TrimSpace(j.Server) == "":
		return errors.New("Hub 地址为空")
	case j.Deadline <= j.StartedAt:
		return errors.New("作业截止时间不合理")
	}
	if j.Updater != nil {
		return j.Updater.validate()
	}
	return nil
}

// NewUpgradeJob 按这次升级的信息填一份作业单（V 与截止时间由这里补）。
func NewUpgradeJob(id, ticket, server string, trust TrustOptions, from, to string, now time.Time) UpgradeJob {
	return UpgradeJob{
		V: upgradeJobVersion, ID: id, Ticket: ticket, Server: server,
		Pins: append([]string(nil), trust.Pins...), Insecure: trust.Insecure,
		FromVersion: from, ToVersion: to,
		StartedAt: now.Unix(), Deadline: now.Add(UpgradeJobTTL).Unix(),
	}
}

// UpgradeJobPath 是作业单的路径（stageDir 是升级目录，即 UpgradeDir(数据目录)）。
func UpgradeJobPath(stageDir string) string { return filepath.Join(stageDir, upgradeJobFile) }

func reportQueuePath(stageDir string) string { return filepath.Join(stageDir, reportQueueFile) }

// WriteUpgradeJob 落盘一份新的作业单，同时清掉上一次升级遗留的进度队列（新作业的序号从 1 开始）。
func WriteUpgradeJob(stageDir string, j UpgradeJob) error {
	if stageDir == "" {
		return errors.New("升级目录为空")
	}
	j.V = upgradeJobVersion
	if err := j.validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	// 新作业：上一次的进度队列与升级器认领都作废（序号从 1 开始，也不能让旧认领冒充这次交接成功）。
	_ = os.Remove(reportQueuePath(stageDir))
	_ = os.Remove(UpgradeClaimPath(stageDir))
	return writeFileAtomic(UpgradeJobPath(stageDir), append(data, '\n'), 0o600)
}

// ReadUpgradeJob 读取仍然有效的作业单；没有、损坏或已过期时返回 false。
func ReadUpgradeJob(stageDir string, now time.Time) (UpgradeJob, bool) {
	data, err := os.ReadFile(UpgradeJobPath(stageDir))
	if err != nil {
		return UpgradeJob{}, false
	}
	var j UpgradeJob
	if json.Unmarshal(data, &j) != nil || j.V != upgradeJobVersion || j.validate() != nil {
		return UpgradeJob{}, false
	}
	if now.Unix() > j.Deadline {
		return UpgradeJob{}, false
	}
	return j, true
}

// RemoveUpgradeJob 删除作业单、进度队列与升级器的认领。
func RemoveUpgradeJob(stageDir string) {
	if stageDir == "" {
		return
	}
	_ = os.Remove(UpgradeJobPath(stageDir))
	_ = os.Remove(reportQueuePath(stageDir))
	_ = os.Remove(UpgradeClaimPath(stageDir))
}

type reportItem struct {
	Seq    int64  `json:"seq"`
	Step   string `json:"step"`
	Detail string `json:"detail,omitempty"`
}

type reportQueue struct {
	// JobID 标明队列属于哪次升级；与作业单不一致的队列（上一次升级遗留）一律当作空队列。
	JobID   string `json:"job"`
	NextSeq int64  `json:"next_seq"`
	// Dead：Hub 明确拒绝（404）过，不再尝试。
	Dead  bool         `json:"dead,omitempty"`
	Items []reportItem `json:"items"`
}

// prune 删掉序号不大于 seq 的步骤（已送达的）。
func (q *reportQueue) prune(seq int64) {
	keep := q.Items[:0]
	for _, it := range q.Items {
		if it.Seq > seq {
			keep = append(keep, it)
		}
	}
	q.Items = keep
}

// ReporterOptions 配置进度上报器。
type ReporterOptions struct {
	// Logf 输出诊断（从不含票据）；为 nil 则静默。
	Logf func(format string, args ...any)
	// Now 供测试注入时间。
	Now func() time.Time
	// Client 非 nil 时用它代替「按作业单里的信任方式构造」的 HTTP 客户端（测试注入）。
	Client func(j UpgradeJob) (*http.Client, error)
	// Timeout 是单次请求的上限，默认 3 秒。
	Timeout time.Duration
	// SendOnly 为真时只读队列、只发送，绝不写队列文件：Agent 连上 Hub 后补报用，那时升级进程可能还在写队列。
	SendOnly bool
}

// UpgradeReporter 把升级进程的每一步先落盘、再尽力送给 Hub。零值不可用；NewUpgradeReporter 在没有有效作业单时返回 nil，
// 所有方法对 nil 安全，调用方不必判空。
type UpgradeReporter struct {
	dir  string
	job  UpgradeJob
	opts ReporterOptions

	mu       sync.Mutex
	flushing bool
	wg       sync.WaitGroup
	sentSeq  int64 // 本实例已送达的最大序号
	terminal bool  // 有终态步骤已送达
	dead     bool  // Hub 明确拒绝过
}

// NewUpgradeReporter 读取 stageDir 里的作业单，返回上报器；没有有效作业单时返回 nil。
// 作业单存在但已过期、或损坏时顺手清掉（票据不留在磁盘上）。
func NewUpgradeReporter(stageDir string, opts ReporterOptions) *UpgradeReporter {
	if stageDir == "" {
		return nil
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultReportTimeout
	}
	j, ok := ReadUpgradeJob(stageDir, opts.Now())
	if !ok {
		if _, err := os.Lstat(UpgradeJobPath(stageDir)); err == nil {
			RemoveUpgradeJob(stageDir)
		}
		return nil
	}
	return &UpgradeReporter{dir: stageDir, job: j, opts: opts}
}

// JobID 返回作业对应的升级标识；nil 返回空串。
func (r *UpgradeReporter) JobID() string {
	if r == nil {
		return ""
	}
	return r.job.ID
}

// ToVersion 返回作业的目标版本；nil 返回空串。
func (r *UpgradeReporter) ToVersion() string {
	if r == nil {
		return ""
	}
	return r.job.ToVersion
}

func (r *UpgradeReporter) logf(format string, args ...any) {
	if r.opts.Logf != nil {
		r.opts.Logf(format, args...)
	}
}

// Report 记下一步并尽力送出：先把步骤落盘（不会因 Hub 不可达而丢），再在后台按序送出队列里没送达的步骤。
// 不阻塞升级：真正的等待只发生在 Close。
func (r *UpgradeReporter) Report(step, detail string) {
	if r == nil || r.opts.SendOnly || !termproto.ValidUpgradeStep(step) {
		return
	}
	r.mu.Lock()
	q := r.loadQueue()
	if q.Dead || r.dead {
		r.mu.Unlock()
		return
	}
	q.NextSeq++
	q.Items = append(q.Items, reportItem{Seq: q.NextSeq, Step: step, Detail: termproto.SanitizeText(detail, termproto.MaxUpgradeDetailRunes)})
	if over := len(q.Items) - maxReportQueue; over > 0 {
		q.Items = q.Items[over:]
	}
	if err := r.saveQueue(q); err != nil {
		r.logf("无法保存升级进度队列（只影响向 Hub 汇报）: %v", err)
	}
	start := r.startFlushLocked()
	r.mu.Unlock()
	if start {
		go r.flushLoop()
	}
}

// Complete 告诉上报器这次升级已经成功收尾（新版本连上了 Hub）。成功以新版本自己的握手为准、不再上报；
// 这里只是让 Close 把作业单与队列清掉（票据不必再留在磁盘上）。
func (r *UpgradeReporter) Complete() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.terminal = true
	r.mu.Unlock()
}

// Flush 立刻开始送出队列里还没送达的步骤（不阻塞）。
func (r *UpgradeReporter) Flush() {
	if r == nil {
		return
	}
	r.mu.Lock()
	start := r.startFlushLocked()
	r.mu.Unlock()
	if start {
		go r.flushLoop()
	}
}

// Close 最多等 timeout 让后台的送出收尾。终态步骤已送达（或 Hub 明确不要了）时清掉作业单与队列：票据不必再留在磁盘上。
// 没送完就留着：Agent 下次连上 Hub 时会补报，到期后自行清理。
func (r *UpgradeReporter) Close(timeout time.Duration) {
	if r == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
	r.mu.Lock()
	finished := r.terminal || r.dead
	r.mu.Unlock()
	if finished {
		RemoveUpgradeJob(r.dir)
	}
}

// FlushUpgradeReports 供 Agent 在每次连上 Hub 之后调用：升级进程如果没能把最后几步送出去，由新（或还原后的）Agent 补报。
// 只读 + 只发，最多等 10 秒；没有有效作业单时几乎没有开销。
func FlushUpgradeReports(stageDir string, logf func(format string, args ...any)) {
	r := NewUpgradeReporter(stageDir, ReporterOptions{Logf: logf, SendOnly: true})
	if r == nil {
		return
	}
	r.Flush()
	r.Close(10 * time.Second)
}

// recoveryReportWait 是 Agent 启动恢复收尾时，等 Hub 收下终态步骤的上限（送不出去的会留在队列里，下次连上 Hub 再补）。
const recoveryReportWait = 6 * time.Second

// ReportRecoveryStep 供 Agent 的启动恢复使用：升级进程已经不在了（被杀、断电、卡死），没有人替这次升级报终态，
// 由 Agent 把终态步骤（rolled_back / interrupted / failed）立刻交给 Hub，而不是等到下一次握手（#343 F5）。
// 只有作业单还有效、且它的目标版本就是 toVersion 时才报（避免把别次升级的终态报到这一次头上）；
// 步骤先落盘再送出，Hub 暂时不可达时留在队列里，Agent 下次连上 Hub 时由 FlushUpgradeReports 补报。
// 最多等 recoveryReportWait；没有有效作业单时几乎没有开销。
func ReportRecoveryStep(stageDir, toVersion, step, detail string, logf func(format string, args ...any)) {
	r := NewUpgradeReporter(stageDir, ReporterOptions{Logf: logf})
	if r == nil || r.ToVersion() != toVersion {
		return
	}
	r.Report(step, detail)
	r.Close(recoveryReportWait)
}

func (r *UpgradeReporter) startFlushLocked() bool {
	if r.flushing {
		return false
	}
	r.flushing = true
	r.wg.Add(1)
	return true
}

// flushLoop 按序送出队列里没送达的步骤，直到队列清空、遇到可重试的失败或 Hub 明确拒绝。
// 「队列是否清空」的判断与 flushing 标志的复位在同一把锁里完成，不会漏掉送出期间新追加的步骤。
func (r *UpgradeReporter) flushLoop() {
	defer r.wg.Done()
	client, err := r.client()
	if err != nil {
		r.logf("无法建立向 Hub 汇报升级进度的连接（只影响向 Hub 汇报）: %v", err)
		r.mu.Lock()
		r.flushing = false
		r.mu.Unlock()
		return
	}
	for {
		r.mu.Lock()
		q := r.loadQueue()
		var pending []reportItem
		if !q.Dead && !r.dead {
			for _, it := range q.Items {
				if it.Seq > r.sentSeq {
					pending = append(pending, it)
				}
			}
		}
		if len(pending) == 0 {
			r.flushing = false
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()

		if !r.sendPending(client, pending) {
			r.mu.Lock()
			r.flushing = false
			r.mu.Unlock()
			return
		}
	}
}

type reportResult int

const (
	reportDelivered reportResult = iota
	reportRejected               // Hub 明确不要了（404）
	reportRetry                  // 网络错误 / 5xx / 429：保留队列，下次再试
)

// sendPending 依次送出 items；返回 false 表示本轮到此为止（可重试的失败，或被明确拒绝）。
func (r *UpgradeReporter) sendPending(client *http.Client, items []reportItem) bool {
	for _, it := range items {
		switch r.post(client, it) {
		case reportDelivered:
			r.mu.Lock()
			r.sentSeq = it.Seq
			if termproto.UpgradeStepTerminal(it.Step) {
				r.terminal = true
			}
			if !r.opts.SendOnly {
				q := r.loadQueue()
				q.prune(it.Seq)
				if err := r.saveQueue(q); err != nil {
					r.logf("无法更新升级进度队列: %v", err)
				}
			}
			r.mu.Unlock()
		case reportRejected:
			r.mu.Lock()
			r.dead = true
			if !r.opts.SendOnly {
				q := r.loadQueue()
				q.Dead, q.Items = true, nil
				if err := r.saveQueue(q); err != nil {
					r.logf("无法更新升级进度队列: %v", err)
				}
			}
			r.mu.Unlock()
			return false
		default:
			return false
		}
	}
	return true
}

func (r *UpgradeReporter) post(client *http.Client, it reportItem) reportResult {
	body, err := json.Marshal(termproto.UpgradeReport{ID: r.job.ID, Step: it.Step, Detail: it.Detail, Seq: it.Seq})
	if err != nil {
		return reportRetry
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.opts.Timeout)
	defer cancel()
	url := strings.TrimRight(r.job.Server, "/") + "/i/" + r.job.Ticket + "/report"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return reportRetry
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		// 传输层的错误会带上完整 URL，也就是票据：抹掉再写日志。
		r.logf("向 Hub 汇报升级进度 %s 没有送达（稍后重试）: %s", it.Step, strings.ReplaceAll(err.Error(), r.job.Ticket, "***"))
		return reportRetry
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return reportDelivered
	case resp.StatusCode == http.StatusNotFound:
		r.logf("Hub 不再接收这次升级的进度汇报（升级窗口已关闭或作业已结束），停止汇报")
		return reportRejected
	default:
		r.logf("向 Hub 汇报升级进度 %s 被拒绝（HTTP %d，稍后重试）", it.Step, resp.StatusCode)
		return reportRetry
	}
}

func (r *UpgradeReporter) client() (*http.Client, error) {
	if r.opts.Client != nil {
		return r.opts.Client(r.job)
	}
	target, err := ParseServer(r.job.Server)
	if err != nil {
		return nil, err
	}
	c, err := TrustOptions{Pins: r.job.Pins, Insecure: r.job.Insecure}.HTTPClient(target)
	if err != nil {
		return nil, err
	}
	// 票据在 URL 路径里：任何重定向都不跟（跟了就可能把票据带到别处）。
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c, nil
}

// loadQueue 读队列；文件不存在、损坏、或属于另一次升级时返回空队列。条目逐个校验（来自磁盘，不可全信）。
// 调用方持有 r.mu。
func (r *UpgradeReporter) loadQueue() reportQueue {
	empty := reportQueue{JobID: r.job.ID}
	data, err := os.ReadFile(reportQueuePath(r.dir))
	if err != nil {
		return empty
	}
	var q reportQueue
	if json.Unmarshal(data, &q) != nil || q.JobID != r.job.ID {
		return empty
	}
	items := q.Items[:0]
	var last int64
	for _, it := range q.Items {
		if it.Seq <= last || !termproto.ValidUpgradeStep(it.Step) {
			continue
		}
		last = it.Seq
		it.Detail = termproto.SanitizeText(it.Detail, termproto.MaxUpgradeDetailRunes)
		items = append(items, it)
	}
	q.Items = items
	if q.NextSeq < last {
		q.NextSeq = last
	}
	return q
}

func (r *UpgradeReporter) saveQueue(q reportQueue) error {
	data, err := json.Marshal(q)
	if err != nil {
		return fmt.Errorf("序列化升级进度队列: %w", err)
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(reportQueuePath(r.dir), append(data, '\n'), 0o600)
}
