package api

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
)

// 归档导出登记簿（#272）的状态机与限额：票据只存哈希、过期、用完、失败重试、尝试次数、每小时与同时未用的上限、记录保留期。

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestRegistry() (*archiveRegistry, *fakeClock) {
	clk := &fakeClock{t: time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)}
	r := newArchiveRegistry()
	r.now = clk.now
	return r, clk
}

func testIssueInput(cred uint) archiveIssueInput {
	return archiveIssueInput{
		credID: cred, credName: "bk", tokenSHA: strings.Repeat("ab", 32), label: "令牌「bk」",
		project: archive.SummaryProject{ID: 7, Slug: "p", Name: "项目"}, fileName: "x.zip",
	}
}

func errCode(err error) string {
	var ae *archiveError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func okManifest() archiveOutcome {
	return archiveOutcome{
		Manifest:    &archive.Manifest{Counts: archive.Counts{Tasks: 2}, Watermark: archive.Watermark{TaskMaxID: 9}},
		ManifestSHA: "m" + strings.Repeat("0", 63), ZipSHA: "z" + strings.Repeat("0", 63), Bytes: 1234, Wrote: true,
	}
}

func TestArchiveRegistryTicketIsStoredOnlyAsHash(t *testing.T) {
	r, _ := newTestRegistry()
	e, secret, err := r.issue(testIssueInput(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(secret) < 64 {
		t.Fatalf("票据至少 256 位（64 个十六进制字符）: %d", len(secret))
	}
	if strings.Contains(fmt.Sprintf("%+v", e), secret) {
		t.Fatal("登记簿记录里不能出现票据本身")
	}
	if got := r.lookup(secret); got != e {
		t.Fatal("凭票据应能找到那次导出")
	}
	if r.lookup(secret+"0") != nil || r.lookup("") != nil || r.lookup(strings.Repeat("0", 64)) != nil {
		t.Fatal("不对的票据不能命中任何记录")
	}
	_, other, _ := r.issue(testIssueInput(1))
	if other == secret {
		t.Fatal("每次签发的票据必须不同")
	}
}

func TestArchiveRegistrySingleUseAndRetryAfterFailure(t *testing.T) {
	r, _ := newTestRegistry()
	e, _, _ := r.issue(testIssueInput(1))

	if err := r.claim(e); err != nil {
		t.Fatal(err)
	}
	if code := errCode(r.claim(e)); code != "ticket_busy" {
		t.Fatalf("正在下载的票据不能再被占用: %q", code)
	}
	// 失败：票据保留，有效期内可以重试。
	r.finish(e, archiveOutcome{Err: errors.New("broken pipe"), Bytes: 10, Wrote: true})
	if v, _ := r.get(1, e.id); v.State != archiveStateFailed || v.Error == "" || v.Attempts != 1 {
		t.Fatalf("失败后应是 failed 并带原因: %#v", v)
	}
	if err := r.claim(e); err != nil {
		t.Fatalf("失败后有效期内应能重试: %v", err)
	}
	r.finish(e, okManifest())
	v, _ := r.get(1, e.id)
	if v.State != archiveStateDone || v.Counts == nil || v.Counts.Tasks != 2 || v.Watermark == nil || v.Watermark.TaskMaxID != 9 || v.ManifestSHA256 == "" || v.ZipSHA256 == "" || v.Bytes != 1234 || v.Error != "" {
		t.Fatalf("完成后应带结果: %#v", v)
	}
	if code := errCode(r.claim(e)); code != "ticket_used" {
		t.Fatalf("完整取完之后票据作废: %q", code)
	}
}

func TestArchiveRegistryExpiryAndAttempts(t *testing.T) {
	r, clk := newTestRegistry()
	e, _, _ := r.issue(testIssueInput(1))
	clk.advance(archiveTicketTTL - time.Second)
	if err := r.claim(e); err != nil {
		t.Fatalf("到期之前应能开始下载: %v", err)
	}
	// 已经开始的下载不会在到期时被切断：到期之后才结束也算完成。
	clk.advance(time.Minute)
	r.finish(e, okManifest())
	if v, _ := r.get(1, e.id); v.State != archiveStateDone {
		t.Fatalf("开始于有效期内的下载，到期后结束也应是 done: %#v", v)
	}

	e2, _, _ := r.issue(testIssueInput(1))
	clk.advance(archiveTicketTTL)
	if code := errCode(r.claim(e2)); code != "ticket_expired" {
		t.Fatalf("过期的票据不能开始下载: %q", code)
	}
	if v, _ := r.get(1, e2.id); v.State != archiveStateExpired {
		t.Fatalf("没用掉就过期的应显示 expired: %#v", v)
	}

	// 尝试次数用尽。
	e3, _, _ := r.issue(testIssueInput(2))
	for i := 0; i < archiveMaxAttempts; i++ {
		if err := r.claim(e3); err != nil {
			t.Fatalf("第 %d 次尝试应允许: %v", i+1, err)
		}
		r.finish(e3, archiveOutcome{Err: errors.New("boom")})
	}
	if code := errCode(r.claim(e3)); code != "ticket_exhausted" {
		t.Fatalf("尝试次数用尽后应拒绝: %q", code)
	}
}

func TestArchiveRegistryLimits(t *testing.T) {
	r, clk := newTestRegistry()
	// 同时最多 archiveMaxOpenTickets 张没用掉的票据。
	var open []*archiveExport
	for i := 0; i < archiveMaxOpenTickets; i++ {
		e, _, err := r.issue(testIssueInput(1))
		if err != nil {
			t.Fatalf("第 %d 张应能签发: %v", i+1, err)
		}
		open = append(open, e)
	}
	if _, _, err := r.issue(testIssueInput(1)); errCode(err) != "too_many_open" {
		t.Fatalf("第 %d 张应被拒绝: %v", archiveMaxOpenTickets+1, err)
	}
	// 别的令牌不受影响。
	if _, _, err := r.issue(testIssueInput(2)); err != nil {
		t.Fatalf("另一把令牌应能签发: %v", err)
	}
	// 取走（done）后不再占名额；累计到每小时上限后拒绝，一小时后恢复。
	issued := archiveMaxOpenTickets
	for _, e := range open {
		_ = r.claim(e)
		r.finish(e, okManifest())
	}
	for issued < archiveExportsPerHour {
		e, _, err := r.issue(testIssueInput(1))
		if err != nil {
			t.Fatalf("第 %d 次应能签发: %v", issued+1, err)
		}
		_ = r.claim(e)
		r.finish(e, okManifest())
		issued++
	}
	_, _, err := r.issue(testIssueInput(1))
	var ae *archiveError
	if !errors.As(err, &ae) || ae.Code != "rate_limited" || ae.Retry <= 0 || !strings.Contains(ae.Msg, "分钟") {
		t.Fatalf("超过每小时上限应 rate_limited 并给出等待时间: %v", err)
	}
	clk.advance(time.Hour + time.Second)
	if _, _, err := r.issue(testIssueInput(1)); err != nil {
		t.Fatalf("一小时后应恢复: %v", err)
	}
}

func TestArchiveRegistryPlanLimitAndOwnership(t *testing.T) {
	r, clk := newTestRegistry()
	for i := 0; i < archivePlansPerHour; i++ {
		if err := r.allowPlan(1); err != nil {
			t.Fatalf("第 %d 次预览应允许: %v", i+1, err)
		}
	}
	if code := errCode(r.allowPlan(1)); code != "rate_limited" {
		t.Fatalf("超过每小时预览上限应拒绝: %q", code)
	}
	if err := r.allowPlan(2); err != nil {
		t.Fatalf("别的令牌不受影响: %v", err)
	}
	clk.advance(time.Hour + time.Second)
	if err := r.allowPlan(1); err != nil {
		t.Fatalf("一小时后应恢复: %v", err)
	}

	// status 只看得到自己令牌名下的导出。
	mine, _, _ := r.issue(testIssueInput(10))
	if _, ok := r.get(11, mine.id); ok {
		t.Fatal("别的令牌不能查看这次导出")
	}
	if _, ok := r.get(10, "ex-nope"); ok {
		t.Fatal("不存在的编号应查不到")
	}
	if got := r.list(11); len(got) != 0 {
		t.Fatalf("别的令牌的列表应为空: %#v", got)
	}
	if got := r.list(10); len(got) != 1 || got[0].ExportID != mine.id {
		t.Fatalf("自己的列表应有这一条: %#v", got)
	}
}

func TestArchiveRegistryListIsNewestFirstAndCapped(t *testing.T) {
	r, clk := newTestRegistry()
	// 每小时 6 次的限额加上 1 小时的保留期，让一把令牌在正常使用下几乎碰不到列表上限；这里直接放进记录来验证排序与截断。
	var ids []string
	for i := 0; i < archiveStatusLimit+3; i++ {
		e := &archiveExport{id: fmt.Sprintf("ex-%02d", i), credID: 1, issuedAt: clk.now(), expiresAt: clk.now().Add(archiveTicketTTL), state: archiveStateDone, finishedAt: clk.now()}
		r.byID[e.id] = e
		ids = append(ids, e.id)
		clk.advance(time.Second)
	}
	got := r.list(1)
	if len(got) != archiveStatusLimit {
		t.Fatalf("列表应截到 %d 条: %d", archiveStatusLimit, len(got))
	}
	if got[0].ExportID != ids[len(ids)-1] || got[len(got)-1].ExportID != ids[len(ids)-archiveStatusLimit] {
		t.Fatalf("应是最新的 %d 条、新的在前: %s … %s", archiveStatusLimit, got[0].ExportID, got[len(got)-1].ExportID)
	}
}

func TestArchiveRegistryPrunesOldRecords(t *testing.T) {
	r, clk := newTestRegistry()
	e, secret, _ := r.issue(testIssueInput(1))
	_ = r.claim(e)
	r.finish(e, okManifest())
	// 保留期从「结束」与「票据到期」中较晚的那个算起（票据有效期 10 分钟，结束得早也要等到它到期）。
	clk.advance(archiveTicketTTL + archiveRecordRetention - time.Minute)
	if _, ok := r.get(1, e.id); !ok {
		t.Fatal("保留期内应还能查到")
	}
	clk.advance(2 * time.Minute)
	if _, ok := r.get(1, e.id); ok {
		t.Fatal("超过保留期应被清掉")
	}
	if r.lookup(secret) != nil {
		t.Fatal("被清掉的记录，票据也应查不到")
	}
	// 正在下载的记录无论多久都不清（下载结束才进入保留期）。
	e2, _, _ := r.issue(testIssueInput(1))
	_ = r.claim(e2)
	clk.advance(10 * time.Hour)
	if _, ok := r.get(1, e2.id); !ok {
		t.Fatal("正在下载的记录不能被清掉")
	}
}
