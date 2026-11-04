package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #272 阶段 2：归档基线的存取。要钉死的是归属（别的令牌 / 别的项目一律「不存在」）、
// 「先 pending 后 ready」的两步登记、保留规则（每个（项目，令牌）5 条、30 天）与孤儿清理。

var blT0 = time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

type blEnv struct {
	st     *Store
	ctx    context.Context
	p1, p2 *model.Project
	c1, c2 *model.MCPCredential
	seq    int
}

func newBlEnv(t *testing.T) *blEnv {
	t.Helper()
	st := newBranchStore(t)
	ctx := context.Background()
	e := &blEnv{st: st, ctx: ctx}
	var err error
	if e.p1, err = st.CreateProject(ctx, ProjectInput{Slug: "alpha", Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	if e.p2, err = st.CreateProject(ctx, ProjectInput{Slug: "beta", Name: "Beta"}); err != nil {
		t.Fatal(err)
	}
	mk := func(name string) *model.MCPCredential {
		c := &model.MCPCredential{Name: name, IsActive: true}
		if err := st.CreateCredential(ctx, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	e.c1, e.c2 = mk("备份一"), mk("备份二")
	return e
}

func (e *blEnv) baseline(t *testing.T, proj *model.Project, cred *model.MCPCredential, at time.Time) *model.ArchiveBaseline {
	t.Helper()
	e.seq++
	b := &model.ArchiveBaseline{
		ID: fmt.Sprintf("bl-%012d", e.seq), ProjectID: proj.ID, CredentialID: cred.ID, Kind: model.ArchiveBaselineFull,
		ManifestSHA256: strings.Repeat("a", 64), Records: 10 + e.seq, Digests: []byte{0x1f, 0x8b, byte(e.seq)},
		ExportedAt: at, CreatedAt: at,
	}
	b.SetIncludeList([]string{"workflows", "tasks"})
	if err := e.st.SaveArchiveBaseline(e.ctx, b); err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *blEnv) ready(t *testing.T, proj *model.Project, cred *model.MCPCredential, at time.Time) *model.ArchiveBaseline {
	t.Helper()
	b := e.baseline(t, proj, cred, at)
	if err := e.st.CommitArchiveBaseline(e.ctx, b.ID, at); err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *blEnv) count(t *testing.T) int {
	t.Helper()
	var n int64
	if err := e.st.DB().Model(&model.ArchiveBaseline{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func TestArchiveBaseline_PendingIsNotUsableUntilCommitted(t *testing.T) {
	e := newBlEnv(t)
	b := e.baseline(t, e.p1, e.c1, blT0)
	if _, err := e.st.GetArchiveBaseline(e.ctx, b.ID, e.p1.ID, e.c1.ID, blT0); !errors.Is(err, ErrArchiveBaselineMissing) {
		t.Fatalf("登记中的基线不能当起点：%v", err)
	}
	if list, err := e.st.ListArchiveBaselines(e.ctx, e.c1.ID, nil, blT0); err != nil || len(list) != 0 {
		t.Fatalf("登记中的基线不该出现在列表里：%v %v", list, err)
	}
	if err := e.st.CommitArchiveBaseline(e.ctx, b.ID, blT0); err != nil {
		t.Fatal(err)
	}
	got, err := e.st.GetArchiveBaseline(e.ctx, b.ID, e.p1.ID, e.c1.ID, blT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got.State != model.ArchiveBaselineReady || len(got.Digests) != 3 || got.Kind != model.ArchiveBaselineFull || got.ManifestSHA256 != strings.Repeat("a", 64) {
		t.Fatalf("取回的基线不对：%+v", got)
	}
	if inc := got.IncludeList(); len(inc) != 2 || inc[0] != "workflows" || inc[1] != "tasks" {
		t.Fatalf("范围没存对：%v", inc)
	}
	// 再提交一次：不是登记中了
	if err := e.st.CommitArchiveBaseline(e.ctx, b.ID, blT0); !errors.Is(err, ErrArchiveBaselineMissing) {
		t.Fatalf("重复提交应报不存在：%v", err)
	}
	if err := e.st.CommitArchiveBaseline(e.ctx, "bl-nope", blT0); !errors.Is(err, ErrArchiveBaselineMissing) {
		t.Fatalf("提交不存在的基线应报不存在：%v", err)
	}
}

func TestArchiveBaseline_OwnershipIsEnforced(t *testing.T) {
	e := newBlEnv(t)
	b := e.ready(t, e.p1, e.c1, blT0)
	for name, args := range map[string][2]uint{
		"别的项目":     {e.p2.ID, e.c1.ID},
		"别的令牌":     {e.p1.ID, e.c2.ID},
		"项目与令牌都不是": {e.p2.ID, e.c2.ID},
	} {
		if _, err := e.st.GetArchiveBaseline(e.ctx, b.ID, args[0], args[1], blT0); !errors.Is(err, ErrArchiveBaselineMissing) {
			t.Errorf("%s：应当和不存在一样，实际 %v", name, err)
		}
	}
	// 过期只对主人可见；别人看到的仍是「不存在」，不能借错误码探测编号
	late := blT0.Add(ArchiveBaselineTTL + time.Second)
	if _, err := e.st.GetArchiveBaseline(e.ctx, b.ID, e.p1.ID, e.c1.ID, late); !errors.Is(err, ErrArchiveBaselineExpired) {
		t.Errorf("主人应看到过期：%v", err)
	}
	if _, err := e.st.GetArchiveBaseline(e.ctx, b.ID, e.p1.ID, e.c2.ID, late); !errors.Is(err, ErrArchiveBaselineMissing) {
		t.Errorf("别人应看到不存在：%v", err)
	}
	// 恰好到期的那一刻也算过期（保留期是左闭右开）
	if _, err := e.st.GetArchiveBaseline(e.ctx, b.ID, e.p1.ID, e.c1.ID, blT0.Add(ArchiveBaselineTTL)); !errors.Is(err, ErrArchiveBaselineExpired) {
		t.Errorf("到期时刻应算过期：%v", err)
	}
	if _, err := e.st.GetArchiveBaseline(e.ctx, b.ID, e.p1.ID, e.c1.ID, blT0.Add(ArchiveBaselineTTL-time.Second)); err != nil {
		t.Errorf("到期前一秒仍可用：%v", err)
	}
}

func TestArchiveBaseline_SaveRules(t *testing.T) {
	e := newBlEnv(t)
	pending := e.baseline(t, e.p1, e.c1, blT0)

	// 同一主人重写自己还没转正的基线：允许（同一张下载票据重试时会重新生成包）
	redo := *pending
	redo.Digests = []byte{9, 9, 9, 9}
	redo.CreatedAt = blT0.Add(time.Minute)
	if err := e.st.SaveArchiveBaseline(e.ctx, &redo); err != nil {
		t.Fatalf("同一主人重写 pending 应允许：%v", err)
	}
	if e.count(t) != 1 {
		t.Fatalf("重写不该多出一行：%d", e.count(t))
	}
	if err := e.st.CommitArchiveBaseline(e.ctx, pending.ID, blT0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ := e.st.GetArchiveBaseline(e.ctx, pending.ID, e.p1.ID, e.c1.ID, blT0.Add(time.Minute))
	if got == nil || len(got.Digests) != 4 {
		t.Fatalf("应是重写后的摘要：%+v", got)
	}

	// 已经 ready 的不能被覆盖；别的令牌 / 项目也不能占用同一个编号
	for name, mut := range map[string]func(*model.ArchiveBaseline){
		"覆盖 ready": func(b *model.ArchiveBaseline) {},
		"别的令牌":     func(b *model.ArchiveBaseline) { b.CredentialID = e.c2.ID },
		"别的项目":     func(b *model.ArchiveBaseline) { b.ProjectID = e.p2.ID },
	} {
		dup := *pending
		mut(&dup)
		err := e.st.SaveArchiveBaseline(e.ctx, &dup)
		var ae *AppError
		if !errors.As(err, &ae) || ae.Kind != ErrConflict {
			t.Errorf("%s：应报冲突，实际 %v", name, err)
		}
	}

	// 字段校验
	for name, mut := range map[string]func(*model.ArchiveBaseline){
		"没有编号":     func(b *model.ArchiveBaseline) { b.ID = "" },
		"没有项目":     func(b *model.ArchiveBaseline) { b.ProjectID = 0 },
		"没有令牌":     func(b *model.ArchiveBaseline) { b.CredentialID = 0 },
		"没有摘要":     func(b *model.ArchiveBaseline) { b.Digests = nil },
		"种类不认识":    func(b *model.ArchiveBaseline) { b.Kind = "weird" },
		"SHA 长度不对": func(b *model.ArchiveBaseline) { b.ManifestSHA256 = "abc" },
	} {
		b := &model.ArchiveBaseline{ID: "bl-x", ProjectID: e.p1.ID, CredentialID: e.c1.ID, Kind: model.ArchiveBaselineFull, ManifestSHA256: strings.Repeat("b", 64), Digests: []byte{1}}
		mut(b)
		err := e.st.SaveArchiveBaseline(e.ctx, b)
		var ae *AppError
		if !errors.As(err, &ae) || ae.Kind != ErrInvalidInput {
			t.Errorf("%s：应报参数错误，实际 %v", name, err)
		}
	}
}

func TestArchiveBaseline_DiscardOnlyRemovesPending(t *testing.T) {
	e := newBlEnv(t)
	pending := e.baseline(t, e.p1, e.c1, blT0)
	ready := e.ready(t, e.p1, e.c1, blT0.Add(time.Minute))
	if err := e.st.DiscardArchiveBaseline(e.ctx, pending.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DiscardArchiveBaseline(e.ctx, ready.ID); err != nil {
		t.Fatal(err)
	}
	if e.count(t) != 1 {
		t.Fatalf("丢弃只该删掉登记中的那一条：剩 %d 行", e.count(t))
	}
	if _, err := e.st.GetArchiveBaseline(e.ctx, ready.ID, e.p1.ID, e.c1.ID, blT0.Add(time.Minute)); err != nil {
		t.Fatalf("ready 的基线不该被丢弃：%v", err)
	}
	if err := e.st.DiscardArchiveBaseline(e.ctx, "bl-nope"); err != nil {
		t.Fatalf("丢弃不存在的基线不是错误：%v", err)
	}
}

func TestArchiveBaseline_RetentionKeepsLatestFivePerOwner(t *testing.T) {
	e := newBlEnv(t)
	var ids []string
	for i := 0; i < 7; i++ {
		ids = append(ids, e.ready(t, e.p1, e.c1, blT0.Add(time.Duration(i)*time.Hour)).ID)
	}
	other := []*model.ArchiveBaseline{
		e.ready(t, e.p1, e.c2, blT0), e.ready(t, e.p1, e.c2, blT0.Add(time.Hour)),
		e.ready(t, e.p2, e.c1, blT0), e.ready(t, e.p2, e.c1, blT0.Add(time.Hour)),
	}
	now := blT0.Add(8 * time.Hour)
	list, err := e.st.ListArchiveBaselines(e.ctx, e.c1.ID, []uint{e.p1.ID}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != ArchiveBaselineKeep {
		t.Fatalf("每个（项目，令牌）只留最近 %d 条，实际 %d：%v", ArchiveBaselineKeep, len(list), list)
	}
	for i, b := range list {
		if b.ID != ids[len(ids)-1-i] {
			t.Errorf("第 %d 条应是 %s（新的在前），实际 %s", i, ids[len(ids)-1-i], b.ID)
		}
		if len(b.Digests) != 0 {
			t.Errorf("列表不该读摘要体：%s", b.ID)
		}
	}
	for _, gone := range ids[:2] {
		if _, err := e.st.GetArchiveBaseline(e.ctx, gone, e.p1.ID, e.c1.ID, now); !errors.Is(err, ErrArchiveBaselineMissing) {
			t.Errorf("最旧的 %s 应已被挤掉：%v", gone, err)
		}
	}
	for _, b := range other {
		if _, err := e.st.GetArchiveBaseline(e.ctx, b.ID, b.ProjectID, b.CredentialID, now); err != nil {
			t.Errorf("别的（项目，令牌）的基线不该受影响：%s %v", b.ID, err)
		}
	}
	// 列表按令牌隔离
	if l, _ := e.st.ListArchiveBaselines(e.ctx, e.c2.ID, nil, now); len(l) != 2 {
		t.Errorf("令牌二应只看到自己的 2 条：%d", len(l))
	}
	// 登记中的不占名额：再登记一条 pending，不挤掉任何 ready
	e.baseline(t, e.p1, e.c1, blT0.Add(9*time.Hour))
	if l, _ := e.st.ListArchiveBaselines(e.ctx, e.c1.ID, []uint{e.p1.ID}, now); len(l) != ArchiveBaselineKeep {
		t.Errorf("pending 不该挤掉 ready：%d", len(l))
	}
}

func TestArchiveBaseline_PruneRemovesExpiredStalePendingAndOrphans(t *testing.T) {
	e := newBlEnv(t)
	now := blT0.Add(40 * 24 * time.Hour)
	// 直接写库：登记函数在提交时自己会清理，会把这里要单独验证的各类行提前删掉。
	raw := func(proj *model.Project, cred *model.MCPCredential, state string, at time.Time) *model.ArchiveBaseline {
		t.Helper()
		e.seq++
		b := &model.ArchiveBaseline{
			ID: fmt.Sprintf("bl-%012d", e.seq), ProjectID: proj.ID, CredentialID: cred.ID, State: state, Kind: model.ArchiveBaselineFull,
			ManifestSHA256: strings.Repeat("a", 64), Digests: []byte{1}, ExportedAt: at, CreatedAt: at,
		}
		if err := e.st.DB().Create(b).Error; err != nil {
			t.Fatal(err)
		}
		return b
	}
	old := raw(e.p1, e.c1, model.ArchiveBaselineReady, blT0)                                      // 40 天前：过期
	fresh := raw(e.p1, e.c1, model.ArchiveBaselineReady, now.Add(-time.Hour))                     // 刚登记的 ready
	stale := raw(e.p1, e.c1, model.ArchiveBaselinePending, now.Add(-2*ArchiveBaselinePendingTTL)) // 登记中太久（进程崩溃留下的）
	recent := raw(e.p1, e.c1, model.ArchiveBaselinePending, now.Add(-time.Minute))                // 登记中、很新：可能正在写
	orphanCred := raw(e.p1, e.c2, model.ArchiveBaselineReady, now.Add(-time.Hour))                // 令牌之后被删
	orphanProj := raw(e.p2, e.c1, model.ArchiveBaselineReady, now.Add(-time.Hour))                // 项目之后被删
	if err := e.st.DeleteCredential(e.ctx, e.c2.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DB().Delete(&model.Project{}, e.p2.ID).Error; err != nil {
		t.Fatal(err)
	}
	n, err := e.st.PruneArchiveBaselines(e.ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Fatalf("应删掉过期、登记中太久、令牌没了、项目没了这 4 条，实际 %d", n)
	}
	var left []string
	if err := e.st.DB().Model(&model.ArchiveBaseline{}).Order("id").Pluck("id", &left).Error; err != nil {
		t.Fatal(err)
	}
	if len(left) != 2 || left[0] != fresh.ID || left[1] != recent.ID {
		t.Fatalf("应只剩 fresh 与 recent：%v（old=%s stale=%s oc=%s op=%s）", left, old.ID, stale.ID, orphanCred.ID, orphanProj.ID)
	}
}

func TestArchiveBaseline_CommitPrunesExpiredAndOrphansToo(t *testing.T) {
	e := newBlEnv(t)
	e.ready(t, e.p1, e.c2, blT0)
	if err := e.st.DeleteCredential(e.ctx, e.c2.ID); err != nil {
		t.Fatal(err)
	}
	now := blT0.Add(time.Hour)
	e.ready(t, e.p1, e.c1, now) // 提交时顺手清理
	var n int64
	e.st.DB().Model(&model.ArchiveBaseline{}).Where("credential_id = ?", e.c2.ID).Count(&n)
	if n != 0 {
		t.Fatalf("令牌被删之后它的基线应在下一次提交时被清掉：%d", n)
	}
}

func TestArchiveBaseline_DeleteForCredential(t *testing.T) {
	e := newBlEnv(t)
	e.ready(t, e.p1, e.c1, blT0)
	e.ready(t, e.p2, e.c1, blT0)
	keep := e.ready(t, e.p1, e.c2, blT0)

	n, err := e.st.DeleteArchiveBaselines(e.ctx, e.c1.ID, e.p1.ID)
	if err != nil || n != 1 {
		t.Fatalf("只该删这把令牌在项目一里的 1 条：%d %v", n, err)
	}
	if l, _ := e.st.ListArchiveBaselines(e.ctx, e.c1.ID, nil, blT0); len(l) != 1 || l[0].ProjectID != e.p2.ID {
		t.Fatalf("项目二里的应还在：%v", l)
	}
	n, err = e.st.DeleteArchiveBaselines(e.ctx, e.c1.ID, 0)
	if err != nil || n != 1 {
		t.Fatalf("projectID=0 应删这把令牌剩下的全部：%d %v", n, err)
	}
	if _, err := e.st.GetArchiveBaseline(e.ctx, keep.ID, e.p1.ID, e.c2.ID, blT0); err != nil {
		t.Fatalf("别的令牌的基线不该被删：%v", err)
	}
}

// 列表只列没过期的：过了保留期的基线既不能当起点，也不该出现在 status 的可用清单里（它们只是还没被下一次清理删掉）。
func TestArchiveBaseline_ListHidesExpiredOnes(t *testing.T) {
	e := newBlEnv(t)
	old := e.ready(t, e.p1, e.c1, blT0)
	fresh := e.ready(t, e.p1, e.c1, blT0.Add(20*24*time.Hour)) // 提交时的清理以那一刻为准：old 才 20 天，还在
	now := blT0.Add(31 * 24 * time.Hour)                       // old 已 31 天，fresh 才 11 天

	if _, err := e.st.GetArchiveBaseline(e.ctx, old.ID, e.p1.ID, e.c1.ID, now); !errors.Is(err, ErrArchiveBaselineExpired) {
		t.Fatalf("31 天的基线应报过期：%v", err)
	}
	list, err := e.st.ListArchiveBaselines(e.ctx, e.c1.ID, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != fresh.ID {
		ids := make([]string, 0, len(list))
		for _, b := range list {
			ids = append(ids, b.ID)
		}
		t.Fatalf("列表里应只有没过期的 %s，实际 %v（过期的是 %s）", fresh.ID, ids, old.ID)
	}
}

// 增量导出用条数确认「基线之前的消息还原样在」：按群、按 seq 上限数。
func TestArchiveSource_GroupMessageCount(t *testing.T) {
	st := newBranchStore(t)
	ctx := context.Background()
	p, err := st.CreateProject(ctx, ProjectInput{Slug: "alpha", Name: "Alpha"})
	if err != nil {
		t.Fatal(err)
	}
	db := st.DB()
	for _, id := range []string{"grp:cnt1", "grp:cnt2"} {
		if err := db.Create(&model.Conversation{ID: id, Kind: model.ConversationKindGroup, Title: id, ProjectID: fmt.Sprint(p.ID), CreatedBy: "human", CreatedAt: blT0, UpdatedAt: blT0}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 5; i++ {
		if err := db.Create(&model.ChatMessage{ConversationID: "grp:cnt1", Seq: int64(i), SenderKind: "human", Kind: "text", Body: "x", CreatedAt: blT0}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.ChatMessage{ConversationID: "grp:cnt2", Seq: 1, SenderKind: "human", Kind: "text", Body: "y", CreatedAt: blT0}).Error; err != nil {
		t.Fatal(err)
	}
	src, err := st.NewArchiveSource(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		group string
		upto  int64
		want  int
	}{{"grp:cnt1", 5, 5}, {"grp:cnt1", 3, 3}, {"grp:cnt1", 0, 0}, {"grp:cnt1", 99, 5}, {"grp:cnt2", 5, 1}, {"grp:none", 5, 0}} {
		got, err := src.GroupMessageCount(ctx, c.group, c.upto)
		if err != nil || got != c.want {
			t.Errorf("%s upto=%d：想要 %d，得到 %d %v", c.group, c.upto, c.want, got, err)
		}
	}
}
