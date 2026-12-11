package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// Q257 c：未被智能体读到的追加保留多久成为设置项（默认 7 天，1 小时到 90 天，0 = 永不过期），
// 过期的追加可以「重新排队」，快到期时界面能提示。

func setRetention(t *testing.T, st *Store, hours int) {
	t.Helper()
	if _, err := st.UpdateInboxConfig(context.Background(), func(cur InboxConfig) InboxConfig {
		cur.RetentionHours = &hours
		return cur
	}); err != nil {
		t.Fatalf("UpdateInboxConfig(retention=%d): %v", hours, err)
	}
}

// 直接写一行指定状态与创建时间的追加（绕过 QueueWorkflowFeedback，才能造出「几天前」的记录）。
func seedRow(t *testing.T, st *Store, wf, text, status string, age time.Duration) model.QueuedFeedback {
	t.Helper()
	created := time.Now().Add(-age)
	q := model.QueuedFeedback{WorkflowID: wf, ResponseText: text, Status: status, Kind: "append", CreatedAt: created, UpdatedAt: created}
	if err := st.DB().Create(&q).Error; err != nil {
		t.Fatalf("seed %q: %v", text, err)
	}
	return q
}

func TestInboxRetention_ConfigDefaultsClampAndValidation(t *testing.T) {
	var zero InboxConfig
	if zero.RetentionHoursEffective() != InboxRetentionDefaultHours || zero.Retention() != 7*24*time.Hour {
		t.Fatalf("没填保留期应是默认 7 天: %d / %v", zero.RetentionHoursEffective(), zero.Retention())
	}
	if InboxRetentionDefaultHours != 168 || InboxRetentionMaxHours != 2160 || InboxExpireAfter != 7*24*time.Hour {
		t.Fatalf("默认 168 小时、上限 2160 小时（90 天），且与原来的 7 天常量一致: %d %d %v", InboxRetentionDefaultHours, InboxRetentionMaxHours, InboxExpireAfter)
	}
	cases := []struct {
		name string
		in   *int
		want int
	}{
		{"nil 取默认", nil, 168},
		{"0 永不过期", ptrInt(0), 0},
		{"1 小时", ptrInt(1), 1},
		{"上限 2160", ptrInt(2160), 2160},
		{"超过上限按上限", ptrInt(5000), 2160},
		{"负数当没填", ptrInt(-3), 168},
	}
	for _, c := range cases {
		got := InboxConfig{RetentionHours: c.in}.RetentionHoursEffective()
		if got != c.want {
			t.Errorf("%s：RetentionHoursEffective=%d，期望 %d", c.name, got, c.want)
		}
	}
	if (InboxConfig{RetentionHours: ptrInt(0)}).Retention() != 0 {
		t.Error("0 应换算成 0 时长（永不过期）")
	}
	valid := map[int]bool{0: true, 1: true, 24: true, 168: true, 2160: true, -1: false, 2161: false, 100000: false}
	for h, want := range valid {
		if ValidInboxRetentionHours(h) != want {
			t.Errorf("ValidInboxRetentionHours(%d) 应为 %v", h, want)
		}
	}
	// 旧库里已存的配置没有这个字段：读出来是 nil → 默认，而不是 0（永不过期）。
	var old InboxConfig
	if err := json.Unmarshal([]byte(`{"enabled":true,"receipt_hint":true,"hooks":true,"prompt_clause":true,"hook_install_hint":true}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.RetentionHours != nil || old.RetentionHoursEffective() != 168 {
		t.Fatalf("旧配置（没有 retention_hours）应按默认 7 天: %+v", old)
	}
}

func ptrInt(v int) *int { return &v }

// 拒绝重新排队有好几道关（状态、类型、是否读到过、是否排过，外加占位更新的条件），只看 conflict 分不出是哪一道拦下的：
// 再核对错误信息里的原因，每道关各自被测试钉住。
func wantMsg(t *testing.T, err error, sub, what string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), sub) {
		t.Fatalf("%s：错误信息应包含 %q，得到 %v", what, sub, err)
	}
}

func TestInboxRetention_UpdateAppliesImmediatelyAndPersists(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	if st.InboxRetention() != InboxExpireAfter {
		t.Fatalf("没设置过时应是默认 7 天: %v", st.InboxRetention())
	}
	setRetention(t, st, 6)
	if st.InboxRetention() != 6*time.Hour {
		t.Fatalf("保存后应立即生效: %v", st.InboxRetention())
	}
	if got := st.GetInboxConfig(ctx).RetentionHoursEffective(); got != 6 {
		t.Fatalf("读回应是 6 小时: %d", got)
	}
	setRetention(t, st, 0)
	if st.InboxRetention() != 0 {
		t.Fatalf("0 = 永不过期，应是 0 时长: %v", st.InboxRetention())
	}
	if cut := st.inboxCutoff(time.Now()); !cut.Equal(time.Unix(0, 0)) {
		t.Fatalf("永不过期时界线应是 Unix 零点（创建时间 >= 界线恒成立）: %v", cut)
	}
	// 改别的开关不能把保留期改回默认
	if _, err := st.UpdateInboxConfig(ctx, func(cur InboxConfig) InboxConfig { cur.ReceiptHint = false; return cur }); err != nil {
		t.Fatal(err)
	}
	if st.InboxRetention() != 0 || st.GetInboxConfig(ctx).RetentionHoursEffective() != 0 {
		t.Fatalf("只改别的开关，保留期应保持：%v", st.InboxRetention())
	}
}

// 保留期在重启后要从库里恢复（内存里的原子值是缓存，不是唯一来源）。
func TestInboxRetention_SurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/rm.db"
	st, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	setRetention(t, st, 12)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if st2.InboxRetention() != 12*time.Hour {
		t.Fatalf("重新打开后应恢复 12 小时，得到 %v", st2.InboxRetention())
	}
}

func TestInboxRetention_SweepFollowsSetting(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	setRetention(t, st, 2)
	old := seedRow(t, st, "wf", "三小时前的", "pending", 3*time.Hour)
	fresh := seedRow(t, st, "wf", "一小时前的", "pending", time.Hour)
	queueText(t, st, "wf", "触发清理的新追加") // 追加时会无条件清理本工作流

	if got := rowByID(t, st, old.ID); got.Status != "expired" || got.State != model.InboxStateExpired {
		t.Fatalf("超过 2 小时保留期的应被标为过期: %+v", got)
	}
	if got := rowByID(t, st, fresh.ID); got.Status != "pending" || got.State != model.InboxStateQueued {
		t.Fatalf("1 小时前的还在保留期内: %+v", got)
	}

	// 永不过期：400 天前的也不动，也仍被当作排队中、读得到。
	setRetention(t, st, 0)
	ancient := seedRow(t, st, "wf", "四百天前的", "pending", 400*24*time.Hour)
	queueText(t, st, "wf", "再追加一条")
	if got := rowByID(t, st, ancient.ID); got.Status != "pending" {
		t.Fatalf("永不过期不应动旧追加: %+v", got)
	}
	sum, err := st.InboxSummary(ctx, "wf", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// fresh + ancient + 两条新追加 = 4 条未读（old 已过期不算）
	if sum.Unread != 4 {
		t.Fatalf("永不过期时 400 天前的也算未读，期望 4 条未读，得到 %d", sum.Unread)
	}
	list, err := st.ListInboxItems(ctx, "wf")
	if err != nil {
		t.Fatal(err)
	}
	var sawAncient bool
	for _, q := range list {
		if q.ID == ancient.ID {
			sawAncient = true
			if q.State != model.InboxStateQueued || q.ExpiresAt != nil {
				t.Fatalf("永不过期的排队中追加：state=queued 且没有到期时间: %+v", q)
			}
		}
	}
	if !sawAncient {
		t.Fatal("永不过期时，400 天前仍未读的追加应出现在列表里")
	}
}

// 把保留期改短后，早于新界线的追加要在保存时就标成过期，而不是在读路径的清理（最多每 5 分钟一次）之前
// 从列表里「消失」几分钟——查询按新界线把它们滤掉了，状态却还是 pending。
func TestInboxRetention_ShorteningSweepsImmediately(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	a := seedRow(t, st, "wf", "两天前的", "pending", 48*time.Hour)
	b := seedRow(t, st, "wf", "十分钟前的", "pending", 10*time.Minute)
	// 先读一遍，让读路径的节流计时开始（之后 5 分钟内读路径不会再清理）
	if _, err := st.ListInboxItems(ctx, "wf"); err != nil {
		t.Fatal(err)
	}
	if got := rowByID(t, st, a.ID); got.Status != "pending" {
		t.Fatalf("默认 7 天，两天前的还在保留期内: %+v", got)
	}
	setRetention(t, st, 24)
	if got := rowByID(t, st, a.ID); got.Status != "expired" {
		t.Fatalf("改成 24 小时后，两天前的应在保存时就标为过期: %+v", got)
	}
	if got := rowByID(t, st, b.ID); got.Status != "pending" {
		t.Fatalf("十分钟前的不受影响: %+v", got)
	}
	items, err := st.ListInboxItems(ctx, "wf")
	if err != nil {
		t.Fatal(err)
	}
	states := map[uint]string{}
	for _, q := range items {
		states[q.ID] = q.State
	}
	if states[a.ID] != model.InboxStateExpired || states[b.ID] != model.InboxStateQueued {
		t.Fatalf("列表里应同时有已过期的和排队中的，不能少一条: %v", states)
	}
}

func TestInboxRetention_ExpiresAtOnlyForPendingWithDeadline(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	setRetention(t, st, 6)
	pending := seedRow(t, st, "wf", "两小时前的", "pending", 2*time.Hour)
	now := time.Now()
	acked := model.QueuedFeedback{
		WorkflowID: "wf", ResponseText: "已确认的", Status: "consumed", Kind: "append",
		DeliveredAt: &now, DeliveredVia: InboxViaHook, AckedAt: &now, CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
	}
	if err := st.DB().Create(&acked).Error; err != nil {
		t.Fatal(err)
	}
	expired := seedRow(t, st, "wf", "已过期的", "expired", 9*time.Hour)

	items, err := st.ListInboxItems(ctx, "wf")
	if err != nil {
		t.Fatal(err)
	}
	got := map[uint]model.QueuedFeedback{}
	for _, q := range items {
		got[q.ID] = q
	}
	p := got[pending.ID]
	if p.ExpiresAt == nil {
		t.Fatalf("排队中的追加应带到期时间: %+v", p)
	}
	want := pending.CreatedAt.Add(6 * time.Hour)
	if d := p.ExpiresAt.Sub(want); d < -2*time.Second || d > 2*time.Second {
		t.Fatalf("到期时间应是创建时间 + 6 小时（%v），得到 %v", want, p.ExpiresAt)
	}
	if got[acked.ID].ExpiresAt != nil || got[expired.ID].ExpiresAt != nil {
		t.Fatalf("已确认、已过期的不再有到期时间: %+v %+v", got[acked.ID].ExpiresAt, got[expired.ID].ExpiresAt)
	}
	// 永不过期：排队中的也没有到期时间
	setRetention(t, st, 0)
	items, err = st.ListInboxItems(ctx, "wf")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range items {
		if q.ID == pending.ID && q.ExpiresAt != nil {
			t.Fatalf("永不过期不应有到期时间: %v", q.ExpiresAt)
		}
	}
}

func TestInboxRequeue_CopiesExpiredAppendAndMarksOriginal(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	created := time.Now().Add(-10 * 24 * time.Hour)
	orig := model.QueuedFeedback{
		WorkflowID: "wf", ResponseText: "一直没被读到的指令", Status: "expired", Kind: "append",
		HostName: "host-a", ProjectDirectory: "/tmp/proj",
		UserMessages: model.StringArray{"补充一句"},
		Images:       model.SessionImages{{Name: "a.png", Format: "png", Data: "AAAA"}},
		CreatedAt:    created, UpdatedAt: created,
	}
	if err := st.DB().Create(&orig).Error; err != nil {
		t.Fatal(err)
	}

	q, err := st.RequeueExpiredFeedback(ctx, orig.ID)
	if err != nil {
		t.Fatalf("重新排队应成功: %v", err)
	}
	if q.ID == orig.ID || q.Status != "pending" || q.State != model.InboxStateQueued || q.Kind != "append" {
		t.Fatalf("应是一条新的排队中追加: %+v", q)
	}
	if q.ResponseText != orig.ResponseText || q.HostName != "host-a" || q.ProjectDirectory != "/tmp/proj" ||
		len(q.UserMessages) != 1 || q.UserMessages[0] != "补充一句" || len(q.Images) != 1 {
		t.Fatalf("新追加应原样带上正文 / 补充 / 图片 / 主机与目录: %+v", q)
	}
	if time.Since(q.CreatedAt) > time.Minute {
		t.Fatalf("新追加的创建时间应是现在（保留期重新计）：%v", q.CreatedAt)
	}
	after := rowByID(t, st, orig.ID)
	if after.Status != "expired" || after.State != model.InboxStateExpired {
		t.Fatalf("原记录保持已过期: %+v", after)
	}
	if after.RequeuedAt == nil || time.Since(*after.RequeuedAt) > time.Minute {
		t.Fatalf("原记录应记下重新排队的时间: %+v", after.RequeuedAt)
	}
	// 记下重新排队时间不能改动 updated_at：它同时是「进入已过期状态的时间」
	if after.UpdatedAt.Sub(created).Abs() > time.Second {
		t.Fatalf("重新排队不应改动原记录的 updated_at: %v → %v", created, after.UpdatedAt)
	}
	// 同一条不能重复排队
	_, err = st.RequeueExpiredFeedback(ctx, orig.ID)
	wantKind(t, err, ErrConflict, "重复重新排队")
	wantMsg(t, err, "已经重新排队过了", "重复重新排队")
	if n := countPending(t, st, "wf"); n != 1 {
		t.Fatalf("重复点击不应多排出一条：待处理 %d 条", n)
	}
}

func countPending(t *testing.T, st *Store, wf string) int {
	t.Helper()
	list, err := st.ListPendingQueuedFeedbacks(context.Background(), wf)
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

func TestInboxRequeue_RejectsWhatIsNotRequeueable(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()

	_, err := st.RequeueExpiredFeedback(ctx, 9999)
	wantKind(t, err, ErrNotFound, "不存在的编号")

	pending := seedRow(t, st, "wf", "还在排队的", "pending", time.Minute)
	_, err = st.RequeueExpiredFeedback(ctx, pending.ID)
	wantKind(t, err, ErrConflict, "排队中的不用重新排队")
	wantMsg(t, err, "只有已过期的追加才能重新排队", "排队中的不用重新排队")

	// 智能体读到过（只是没确认就过期了）：不需要再排一次队
	now := time.Now()
	read := model.QueuedFeedback{
		WorkflowID: "wf", ResponseText: "读到过但没确认", Status: "expired", Kind: "append",
		DeliveredAt: &now, DeliveredVia: InboxViaHook, CreatedAt: now.Add(-9 * 24 * time.Hour), UpdatedAt: now.Add(-2 * 24 * time.Hour),
	}
	if err := st.DB().Create(&read).Error; err != nil {
		t.Fatal(err)
	}
	_, err = st.RequeueExpiredFeedback(ctx, read.ID)
	wantKind(t, err, ErrConflict, "智能体读到过的")
	wantMsg(t, err, "已经读到过", "智能体读到过的")

	// 不是用户自己的追加（确认项答复、群聊 @ 提醒、分支消息）不能由这里重新排队
	for _, kind := range []string{"answer", "chat_mention", "branch"} {
		row := model.QueuedFeedback{
			WorkflowID: "wf", ResponseText: "系统消息 " + kind, Status: "expired", Kind: kind,
			CreatedAt: now.Add(-9 * 24 * time.Hour), UpdatedAt: now.Add(-2 * 24 * time.Hour),
		}
		if err := st.DB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		_, err = st.RequeueExpiredFeedback(ctx, row.ID)
		wantKind(t, err, ErrConflict, "kind="+kind)
		wantMsg(t, err, "只有您自己的追加", "kind="+kind)
	}
	if n := countPending(t, st, "wf"); n != 1 {
		t.Fatalf("被拒绝的重新排队不能产生新追加：待处理应只有原来那条，得到 %d", n)
	}
}

// 未确认条数已满时重新排队会失败：占位要还回去，处理完再点一次才能成功。
func TestInboxRequeue_ReleasesClaimWhenInboxIsFull(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	expired := seedRow(t, st, "wf", "想重新排队的", "expired", 9*24*time.Hour)
	var ids []uint
	for i := 0; i < InboxMaxPending; i++ {
		ids = append(ids, queueText(t, st, "wf", fmt.Sprintf("占位 %d", i)).ID)
	}
	_, err := st.RequeueExpiredFeedback(ctx, expired.ID)
	if err == nil {
		t.Fatal("收件箱已满时重新排队应失败")
	}
	after := rowByID(t, st, expired.ID)
	if after.RequeuedAt != nil || after.Status != "expired" {
		t.Fatalf("没排成就不能留下「已重新排队」的标记: %+v", after)
	}
	// 腾出位置后可以再点一次
	if err := st.DB().Model(&model.QueuedFeedback{}).Where("id = ?", ids[0]).Update("status", "revoked").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := st.RequeueExpiredFeedback(ctx, expired.ID); err != nil {
		t.Fatalf("腾出位置后应能重新排队: %v", err)
	}
}

// 并发点击（两个页面同时点）只有一次能排上。
func TestInboxRequeue_ConcurrentClicksQueueOnlyOnce(t *testing.T) {
	st := newInboxStore(t)
	ctx := context.Background()
	expired := seedRow(t, st, "wf", "并发点击", "expired", 9*24*time.Hour)
	const n = 8
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			_, err := st.RequeueExpiredFeedback(ctx, expired.ID)
			results <- err
		}()
	}
	ok := 0
	for i := 0; i < n; i++ {
		if err := <-results; err == nil {
			ok++
		} else if appKind(err) != ErrConflict {
			t.Fatalf("失败的应是 conflict，得到 %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("并发点击应只有 1 次成功，得到 %d 次", ok)
	}
	if n := countPending(t, st, "wf"); n != 1 {
		t.Fatalf("应只排出一条：%d", n)
	}
}

// 事务里不能再读库（单连接会自锁）：保留期读内存里的原子值，界线计算在事务回调里调用也要安全。
func TestInboxRetention_CutoffSafeInsideTransaction(t *testing.T) {
	st := newInboxStore(t)
	setRetention(t, st, 3)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = st.WithTx(context.Background(), func(tx *gorm.DB) error {
			_ = st.inboxCutoff(time.Now())
			_ = st.InboxRetention()
			return nil
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("事务回调里计算保留期界线卡住了（单连接自锁）")
	}
}
