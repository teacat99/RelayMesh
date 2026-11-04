package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
)

// 归档导出登记簿（#272）：MCP 令牌导出项目归档时，Hub 不把包放进对话、也不往主机目录写文件，
// 而是登记一次导出并给出一张「一次性下载票据」，调用方（脚本 / 智能体用 curl）凭同一把令牌去取。
//
// 登记簿只在内存里：Hub 重启后所有未用的票据作废（票据本来只有 10 分钟寿命）。它记的是导出的状态与限额，
// 不记包的内容；票据本身只以 SHA-256 的形式作为索引，日志与审计里从不出现。

const (
	// archiveTicketTTL 是一张票据能用来「开始下载」的时间。已经开始的下载不会在到期时被切断。
	archiveTicketTTL = 10 * time.Minute
	// archiveRecordRetention 是导出记录在结束（或过期）之后还能被 status 查到的时间。
	archiveRecordRetention = time.Hour
	// archiveExportsPerHour 是每把令牌每小时最多登记的导出数；archivePlansPerHour 是 plan 的预览数。
	archiveExportsPerHour = 6
	archivePlansPerHour   = 60
	// archiveMaxOpenTickets 是每把令牌同时拥有的「还没用掉的票据」上限。
	archiveMaxOpenTickets = 3
	// archiveMaxAttempts 是一张票据最多开始下载的次数（中途失败可以重试，但不是无限次）。
	archiveMaxAttempts = 5
	// archiveMaxRecords 是登记簿里记录条数的总上限（防止内存被无限登记撑大）。
	archiveMaxRecords = 400
	// archiveStatusLimit 是 status 不带 export_id 时列出的最近导出条数。
	archiveStatusLimit = 10
)

// 导出的状态。expired 不落在记录上：issued / failed 的记录过了期，查看时算 expired。
const (
	archiveStateIssued      = "issued"
	archiveStateDownloading = "downloading"
	archiveStateDone        = "done"
	archiveStateFailed      = "failed"
	archiveStateExpired     = "expired"
)

// archiveError 是归档导出的带码错误：Code 稳定（MCP 与 REST 都用它），Msg 是一句带下一步的中文；
// HTTP 是下载端点上对应的状态码。
type archiveError struct {
	Code  string
	Msg   string
	HTTP  int
	Retry time.Duration
}

func (e *archiveError) Error() string     { return e.Msg }
func (e *archiveError) ErrorCode() string { return e.Code }

func newArchiveError(status int, code, msg string) *archiveError {
	return &archiveError{Code: code, Msg: msg, HTTP: status}
}

// archiveExport 是登记簿里的一次导出。带「不可变」标注的字段在登记之后不再改变，可以不加锁读取；其余字段只在登记簿的锁里读写。
type archiveExport struct {
	// ---- 不可变 ----
	id        string
	ticketKey string // SHA-256(票据) 的十六进制；票据本身不存
	projectID uint
	project   archive.SummaryProject
	credID    uint
	credName  string
	tokenSHA  string // 取得这张票据的令牌的 SHA-256：下载时必须出示同一把令牌，令牌重新生成后旧票据立即作废
	label     string // 审计署名：令牌名称 + 自报身份
	include   []string
	groups    []string
	afterSeq  int64
	fileName  string
	issuedAt  time.Time
	expiresAt time.Time
	// 增量备份（阶段 2）：mode 是 full | incremental；since 是增量的起点基线；baselineID 是这次导出要登记的新基线
	// （登记导出时就生成，好让调用方提前知道；空 = 这次导出不登记基线，比如只续导某个群的消息）。
	mode       string
	since      string
	baselineID string

	// ---- 可变（登记簿的锁保护）----
	state       string
	attempts    int
	finishedAt  time.Time
	bytes       int64
	manifestSHA string
	zipSHA      string
	counts      archive.Counts
	watermark   archive.Watermark
	errMsg      string
	hasResult   bool
	// baselineState：这次导出登记的基线现在怎样了（见 archiveBaseline* 常量）；delta 是增量包相对基线的变化条数。
	baselineState string
	delta         archive.DeltaSet
}

// archiveExportView 是 status 返回的一次导出。不含票据（票据只在 export 的返回里出现一次）。
type archiveExportView struct {
	ExportID       string                 `json:"export_id"`
	State          string                 `json:"state"`
	Project        archive.SummaryProject `json:"project"`
	Include        []string               `json:"include"`
	Group          []string               `json:"group,omitempty"`
	AfterSeq       int64                  `json:"after_seq,omitempty"`
	Mode           string                 `json:"mode"`
	Since          string                 `json:"since,omitempty"`
	BaselineID     string                 `json:"baseline_id,omitempty"`
	BaselineState  string                 `json:"baseline_state,omitempty"`
	FileName       string                 `json:"file_name"`
	IssuedAt       string                 `json:"issued_at"`
	ExpiresAt      string                 `json:"expires_at"`
	Attempts       int                    `json:"attempts"`
	FinishedAt     string                 `json:"finished_at,omitempty"`
	Bytes          int64                  `json:"bytes,omitempty"`
	ManifestSHA256 string                 `json:"manifest_sha256,omitempty"`
	ZipSHA256      string                 `json:"zip_sha256,omitempty"`
	Counts         *archive.Counts        `json:"counts,omitempty"`
	Watermark      *archive.Watermark     `json:"watermark,omitempty"`
	Delta          archive.DeltaSet       `json:"delta,omitempty"`
	Error          string                 `json:"error,omitempty"`
	Hint           string                 `json:"hint,omitempty"`
}

// archiveOutcome 是一次下载（打包并写出）的结果，交给登记簿与审计。
type archiveOutcome struct {
	Manifest    *archive.Manifest
	ManifestSHA string
	ZipSHA      string
	Bytes       int64
	Err         error
	// Wrote 表示已经开始打包写出（审计只记写过的；准备阶段就失败的没有数据离开过 Hub）。
	Wrote bool
	// Baseline 是这次导出登记的基线最后怎样了：archiveBaselineReady / Discarded / Failed；空 = 这次没有登记基线。
	Baseline string
}

type archiveRegistry struct {
	mu       sync.Mutex
	now      func() time.Time
	byID     map[string]*archiveExport
	byTicket map[string]*archiveExport
	issued   map[uint][]time.Time // 每把令牌最近一小时登记过的时刻
	plans    map[uint][]time.Time
}

func newArchiveRegistry() *archiveRegistry {
	return &archiveRegistry{
		now:      time.Now,
		byID:     map[string]*archiveExport{},
		byTicket: map[string]*archiveExport{},
		issued:   map[uint][]time.Time{},
		plans:    map[uint][]time.Time{},
	}
}

func cloneDelta(d archive.DeltaSet) archive.DeltaSet {
	out := make(archive.DeltaSet, len(d))
	for k, v := range d {
		out[k] = v
	}
	return out
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func ticketKey(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// recent 取 m[id] 里窗口内的时刻（顺手丢掉过期的）。调用方持有锁。
func (r *archiveRegistry) recent(m map[uint][]time.Time, id uint, now time.Time, window time.Duration) []time.Time {
	list := m[id]
	cut := 0
	for cut < len(list) && !list[cut].After(now.Add(-window)) {
		cut++
	}
	if cut > 0 {
		list = append([]time.Time(nil), list[cut:]...)
	}
	if len(list) == 0 {
		delete(m, id)
		return nil
	}
	m[id] = list
	return list
}

// open 表示这张票据还没用掉：未开始或失败过、且还没到期。
func (e *archiveExport) open(now time.Time) bool {
	return (e.state == archiveStateIssued || e.state == archiveStateFailed) && now.Before(e.expiresAt)
}

// prune 清掉结束（或过期）已久的记录。调用方持有锁。
func (r *archiveRegistry) prune(now time.Time) {
	for id, e := range r.byID {
		if e.state == archiveStateDownloading {
			continue
		}
		base := e.expiresAt
		if !e.finishedAt.IsZero() && e.finishedAt.After(base) {
			base = e.finishedAt
		}
		if now.After(base.Add(archiveRecordRetention)) {
			delete(r.byID, id)
			delete(r.byTicket, e.ticketKey)
		}
	}
	for id := range r.issued {
		r.recent(r.issued, id, now, time.Hour)
	}
	for id := range r.plans {
		r.recent(r.plans, id, now, time.Hour)
	}
}

func ceilMinutes(d time.Duration) int {
	m := int((d + time.Minute - 1) / time.Minute)
	if m < 1 {
		m = 1
	}
	return m
}

// allowPlan 登记一次 plan 预览，超过每小时的次数就拒绝。
func (r *archiveRegistry) allowPlan(credID uint) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	recent := r.recent(r.plans, credID, now, time.Hour)
	if len(recent) >= archivePlansPerHour {
		wait := recent[0].Add(time.Hour).Sub(now)
		return &archiveError{Code: "rate_limited", HTTP: http.StatusTooManyRequests, Retry: wait,
			Msg: fmt.Sprintf("这把令牌每小时最多预览 %d 次，已用完；约 %d 分钟后再试", archivePlansPerHour, ceilMinutes(wait))}
	}
	r.plans[credID] = append(recent, now)
	return nil
}

type archiveIssueInput struct {
	credID    uint
	credName  string
	tokenSHA  string
	label     string
	project   archive.SummaryProject
	include   []string
	groups    []string
	afterSeq  int64
	fileName  string
	counts    archive.Counts
	watermark archive.Watermark
	// 增量备份：见 archiveExport。
	mode       string
	since      string
	baselineID string
}

// issue 登记一次导出并返回它与票据（票据只在这里出现一次）。限额：每把令牌每小时 archiveExportsPerHour 次、
// 同时最多 archiveMaxOpenTickets 张没用掉的票据；登记簿总量有上限。
func (r *archiveRegistry) issue(in archiveIssueInput) (*archiveExport, string, error) {
	secret, err := randomHex(32) // 256 位
	if err != nil {
		return nil, "", newArchiveError(http.StatusInternalServerError, "internal", "生成下载票据失败，请稍后重试")
	}
	id, err := randomHex(12)
	if err != nil {
		return nil, "", newArchiveError(http.StatusInternalServerError, "internal", "生成导出编号失败，请稍后重试")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.prune(now)

	recent := r.recent(r.issued, in.credID, now, time.Hour)
	if len(recent) >= archiveExportsPerHour {
		wait := recent[0].Add(time.Hour).Sub(now)
		return nil, "", &archiveError{Code: "rate_limited", HTTP: http.StatusTooManyRequests, Retry: wait,
			Msg: fmt.Sprintf("这把令牌每小时最多登记 %d 次导出，已用完；约 %d 分钟后再试（定时备份请拉开间隔）", archiveExportsPerHour, ceilMinutes(wait))}
	}
	open := 0
	for _, e := range r.byID {
		if e.credID == in.credID && e.open(now) {
			open++
		}
	}
	if open >= archiveMaxOpenTickets {
		return nil, "", &archiveError{Code: "too_many_open", HTTP: http.StatusTooManyRequests, Retry: archiveTicketTTL,
			Msg: fmt.Sprintf("这把令牌已有 %d 张还没用掉的下载网址；请先把它们取走，或等它们过期（%d 分钟）再登记新的", open, int(archiveTicketTTL/time.Minute))}
	}
	if len(r.byID) >= archiveMaxRecords {
		return nil, "", &archiveError{Code: "busy", HTTP: http.StatusTooManyRequests, Retry: time.Minute,
			Msg: "导出登记已满，请稍后再试"}
	}

	e := &archiveExport{
		id: "ex-" + id, ticketKey: ticketKey(secret),
		projectID: in.project.ID, project: in.project,
		credID: in.credID, credName: in.credName, tokenSHA: in.tokenSHA, label: in.label,
		include: append([]string(nil), in.include...), groups: append([]string(nil), in.groups...), afterSeq: in.afterSeq,
		fileName: in.fileName, issuedAt: now, expiresAt: now.Add(archiveTicketTTL),
		state: archiveStateIssued, counts: in.counts, watermark: in.watermark,
		mode: in.mode, since: in.since, baselineID: in.baselineID,
	}
	r.byID[e.id] = e
	r.byTicket[e.ticketKey] = e
	r.issued[in.credID] = append(recent, now)
	return e, secret, nil
}

// lookup 凭票据找到那次导出；不存在（或记录已被清掉）返回 nil。
func (r *archiveRegistry) lookup(secret string) *archiveExport {
	if secret == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(r.now())
	return r.byTicket[ticketKey(secret)]
}

// claim 把一张票据标记为「正在下载」。过期、已用完、正在被取走、尝试次数用尽都拒绝。
// 它与下载端点上的 archiveBusy 配合：先抢到 archiveBusy，再 claim；claim 失败要放掉 archiveBusy。
func (r *archiveRegistry) claim(e *archiveExport) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	switch e.state {
	case archiveStateDone:
		return newArchiveError(http.StatusGone, "ticket_used", "这个下载网址已经用过了（只能完整取一次）；需要新的包请重新 export")
	case archiveStateDownloading:
		return newArchiveError(http.StatusConflict, "ticket_busy", "这个下载网址正在被取走；等它结束后用 status 查看结果")
	}
	if !now.Before(e.expiresAt) {
		return newArchiveError(http.StatusGone, "ticket_expired", fmt.Sprintf("这个下载网址已过期（有效期 %d 分钟）；请重新 export", int(archiveTicketTTL/time.Minute)))
	}
	if e.attempts >= archiveMaxAttempts {
		return newArchiveError(http.StatusGone, "ticket_exhausted", fmt.Sprintf("这个下载网址已尝试了 %d 次都没有取完；请排查原因后重新 export", archiveMaxAttempts))
	}
	e.state = archiveStateDownloading
	e.attempts++
	return nil
}

// finish 记下一次下载的结果：完整取完 = done（票据用掉了）；失败 = failed（有效期内可以重试同一个网址）。
func (r *archiveRegistry) finish(e *archiveExport, out archiveOutcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.finishedAt = r.now()
	e.bytes = out.Bytes
	e.baselineState = out.Baseline
	if out.Err == nil && out.Manifest != nil {
		e.state = archiveStateDone
		e.manifestSHA, e.zipSHA = out.ManifestSHA, out.ZipSHA
		e.counts, e.watermark = out.Manifest.Counts, out.Manifest.Watermark
		if out.Manifest.Delta != nil {
			e.delta = cloneDelta(*out.Manifest.Delta)
		}
		e.hasResult = true
		e.errMsg = ""
		return
	}
	e.state = archiveStateFailed
	msg := "导出没有完成"
	if out.Err != nil {
		msg = out.Err.Error()
	}
	e.errMsg = truncateRunes(msg, 240)
}

// viewLocked 把记录翻译成 status 的样子。调用方持有锁。
func (r *archiveRegistry) viewLocked(e *archiveExport, now time.Time) archiveExportView {
	state := e.state
	if (state == archiveStateIssued || state == archiveStateFailed) && !now.Before(e.expiresAt) {
		state = archiveStateExpired
	}
	v := archiveExportView{
		ExportID: e.id, State: state, Project: e.project, Include: archive.EffectiveInclude(e.include),
		Group: append([]string(nil), e.groups...), AfterSeq: e.afterSeq, FileName: e.fileName,
		Mode: e.mode, Since: e.since, BaselineID: e.baselineID, BaselineState: e.baselineState,
		IssuedAt: e.issuedAt.Format(time.RFC3339), ExpiresAt: e.expiresAt.Format(time.RFC3339), Attempts: e.attempts,
		Bytes: e.bytes, Error: e.errMsg,
	}
	if !e.finishedAt.IsZero() {
		v.FinishedAt = e.finishedAt.Format(time.RFC3339)
	}
	if e.hasResult {
		c, w := e.counts, e.watermark
		v.ManifestSHA256, v.ZipSHA256, v.Counts, v.Watermark = e.manifestSHA, e.zipSHA, &c, &w
		if len(e.delta) > 0 {
			v.Delta = cloneDelta(e.delta)
		}
	}
	switch state {
	case archiveStateIssued:
		v.Hint = "还没有下载：用 export 返回的 curl 命令取包，网址 10 分钟内有效。"
	case archiveStateDownloading:
		v.Hint = "正在下载；结束后再用 status 查看结果。"
	case archiveStateFailed:
		v.Hint = "这次下载没有完成，有效期内可以重试同一个下载网址；错误原因见 error。"
	case archiveStateExpired:
		v.Hint = "下载网址已过期（包没有生成过或没取完）；需要的话重新 export。"
	case archiveStateDone:
		v.Hint = "已完整取走。把下载好的 manifest.json 的 SHA-256 与 manifest_sha256 对照，确认包完整。"
		switch {
		case e.baselineState == archiveBaselineReady:
			v.Hint += " 它登记的基线 " + e.baselineID + " 现在可以做下一次增量的起点（export since=" + e.baselineID + "）。"
		case e.baselineID != "":
			v.Hint += " 注意：它登记的基线 " + e.baselineID + " 没有转为可用（见 baseline_state），下一次请先做全量导出。"
		}
	}
	return v
}

// get 返回这把令牌名下的一次导出；不是它的（或不存在）一律当作不存在。
func (r *archiveRegistry) get(credID uint, exportID string) (archiveExportView, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.prune(now)
	e := r.byID[exportID]
	if e == nil || e.credID != credID {
		return archiveExportView{}, false
	}
	return r.viewLocked(e, now), true
}

// list 返回这把令牌最近的导出（新的在前，最多 archiveStatusLimit 条）。
func (r *archiveRegistry) list(credID uint) []archiveExportView {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.prune(now)
	var mine []*archiveExport
	for _, e := range r.byID {
		if e.credID == credID {
			mine = append(mine, e)
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].issuedAt.After(mine[j].issuedAt) })
	if len(mine) > archiveStatusLimit {
		mine = mine[:archiveStatusLimit]
	}
	out := make([]archiveExportView, 0, len(mine))
	for _, e := range mine {
		out = append(out, r.viewLocked(e, now))
	}
	return out
}
