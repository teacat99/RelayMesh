package semantic

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

const longBody = "这是一段足够长的正文，用来确保内容不会因为太短而被判定为不嵌入，同时带有各自独有的标记："

func TestV1OffMeansNoGoroutinesNoRequestsNoMemory(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "甲项目文档", longBody+"mk-v1-doc")
	time.Sleep(30 * time.Millisecond)
	before := runtime.NumGoroutine()

	quiet := func(why string, wantState State) {
		t.Helper()
		e.ctl.Notify()
		time.Sleep(60 * time.Millisecond)
		if e.ctl.Running() {
			t.Fatalf("%s：不该有工作协程", why)
		}
		if n := e.fake.Requests(); n != 0 {
			t.Fatalf("%s：不该有任何出站请求，实际 %d", why, n)
		}
		if loaded, _, _, _ := e.ctl.IndexLoaded(); loaded {
			t.Fatalf("%s：不该有内存索引", why)
		}
		if g := runtime.NumGoroutine(); g > before {
			t.Fatalf("%s：协程数从 %d 增加到 %d", why, before, g)
		}
		res := e.query("汽车维修")
		if res.State != wantState || len(res.Hits) != 0 {
			t.Fatalf("%s：查询应回 %s 且不带结果：%s %v", why, wantState, res.State, res.Hits)
		}
		if n := e.fake.Requests(); n != 0 {
			t.Fatalf("%s：查询也不该外发，实际 %d", why, n)
		}
		if st := e.status(false); st.State != wantState {
			t.Fatalf("%s：状态应是 %s：%s", why, wantState, st.State)
		}
	}

	quiet("总开关默认关", StateOff)

	// 打开总开关但一个项目都没勾
	_, err := e.ctl.SetEnabled(e.ctx, true)
	e.must(err)
	quiet("开了但没勾项目", StateNoProject)

	// 勾了项目，但内容类型全部取消
	e.must(func() error { _, err := e.ctl.SetScope(e.ctx, &[]string{}, &[]uint{p.ID}); return err }())
	quiet("没有允许的内容类型", StateNoKinds)

	// 先暂停，再恢复类型（顺序反过来的话，恢复类型的瞬间工作协程会先起来）
	e.must(e.ctl.Pause(e.ctx))
	_, err = e.ctl.SetScope(e.ctx, &[]string{"doc"}, nil)
	e.must(err)
	quiet("用户暂停", StatePaused)

	// 清除密钥
	e.must(e.ctl.Resume(e.ctx))
	waitFor(t, "继续后开始嵌入", 5*time.Second, func() bool { return e.fake.Requests() > 0 })
	e.waitCovered()
	e.fake.Reset()
	_, err = e.emb.ClearKey(e.ctx)
	e.must(err)
	e.ctl.Notify()
	waitFor(t, "清除密钥后工作协程退出", 5*time.Second, func() bool { return !e.ctl.Running() })
	if loaded, _, _, _ := e.ctl.IndexLoaded(); loaded {
		t.Fatal("清除密钥后不该保留内存索引")
	}
	if res := e.query("汽车维修"); res.State != StateNoKey {
		t.Fatalf("没有密钥时查询应回 no_key：%s", res.State)
	}
	if n := e.fake.Requests(); n != 0 {
		t.Fatalf("没有密钥时不该外发：%d", n)
	}
}

func TestCloseStopsWorkerAndReleases(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 5; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-close-%d", i))
	}
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	e.query("汽车维修") // 载入内存索引
	if loaded, _, _, _ := e.ctl.IndexLoaded(); !loaded {
		t.Fatal("查询之后应有内存索引")
	}
	e.ctl.Close()
	if e.ctl.Running() {
		t.Fatal("Close 之后不该有工作协程")
	}
	if loaded, _, _, _ := e.ctl.IndexLoaded(); loaded {
		t.Fatal("Close 之后应释放内存索引")
	}
	e.fake.Reset()
	e.ctl.Notify()
	time.Sleep(60 * time.Millisecond)
	if e.ctl.Running() || e.fake.Requests() != 0 {
		t.Fatal("Close 之后 Notify 不该再起协程或外发")
	}
	e.ctl.Close() // 可重复调用
}

// world 是同意范围测试用的内容：每个标记词都不是另一个的前缀，方便用 Contains 断言「发过 / 没发过」。
type world struct {
	A, B model.Project
}

func buildWorld(e *ctlEnv) world {
	w := world{A: e.project("alpha", "wf-a1"), B: e.project("beta", "wf-b1")}
	// 甲项目（会被勾选）
	e.doc("wf-a1", w.A.ID, "甲文档", longBody+"mk-a-doc-live 密码设置：password = hunter2secret，令牌 sk-LEAKTESTabcdefghijklmnop1234567890")
	arch := e.doc("wf-a1", w.A.ID, "甲归档文档", longBody+"mk-a-doc-archived")
	e.must(e.db.Model(&model.ProjectDoc{}).Where("id = ?", arch.ID).Update("status", model.DocStatusArchived).Error)
	del := e.doc("wf-a1", w.A.ID, "甲已删除文档", longBody+"mk-a-doc-deleted")
	e.must(e.db.Delete(&model.ProjectDoc{}, del.ID).Error)
	e.task("wf-a1", store.ProjectBoardKey(w.A.ID), "甲任务", longBody+"mk-a-task")
	e.confirm("wf-a1", "甲确认项", longBody+"mk-a-confirm")
	e.session("wf-a1", "甲会话", longBody+"mk-a-session")
	e.group("g-a", "甲群", uid(w.A.ID))
	e.chat("g-a", "wf-a1", longBody+"mk-a-chat")
	// 乙项目（不勾选）
	e.doc("wf-b1", w.B.ID, "乙文档", longBody+"mk-b-doc")
	e.task("wf-b1", store.ProjectBoardKey(w.B.ID), "乙任务", longBody+"mk-b-task")
	e.confirm("wf-b1", "乙确认项", longBody+"mk-b-confirm")
	e.session("wf-b1", "乙会话", longBody+"mk-b-session")
	e.group("g-b", "乙群", uid(w.B.ID))
	e.chat("g-b", "wf-b1", longBody+"mk-b-chat")
	// 没有任何项目的内容
	e.doc("wf-x", 0, "无项目文档", longBody+"mk-x-doc")
	e.task("wf-x", store.WorkflowBoardKey("wf-x"), "无项目任务", longBody+"mk-x-task")
	return w
}

func TestV2OnlyConsentedScopeIsEverSent(t *testing.T) {
	e := newCtlEnv(t)
	w := buildWorld(e)

	forbidden := []string{
		"mk-a-doc-archived", "mk-a-doc-deleted", // 已归档 / 已删除
		"mk-b-doc", "mk-b-task", "mk-b-confirm", "mk-b-session", "mk-b-chat", // 未勾选的项目
		"mk-x-doc", "mk-x-task", // 不属于任何项目
		"LEAKTEST", "hunter2secret", // 凭据（V3）
	}
	assertNever := func(stage string) {
		t.Helper()
		sent := e.sent()
		for _, m := range forbidden {
			if strings.Contains(sent, m) {
				t.Fatalf("%s：不该外发的内容出现了：%s", stage, m)
			}
		}
	}

	// 阶段 1：只允许文档和任务
	e.enable([]string{"doc", "task"}, w.A.ID)
	e.waitCovered()
	sent := e.sent()
	for _, m := range []string{"mk-a-doc-live", "mk-a-task"} {
		if !strings.Contains(sent, m) {
			t.Fatalf("允许的内容应被外发：缺 %s", m)
		}
	}
	for _, m := range []string{"mk-a-confirm", "mk-a-session", "mk-a-chat"} {
		if strings.Contains(sent, m) {
			t.Fatalf("未允许的类型不该外发：%s", m)
		}
	}
	assertNever("阶段 1")
	if !strings.Contains(sent, Redacted) {
		t.Fatal("凭据应被替换为占位符后再外发")
	}

	// 阶段 2：放开全部五类（含群消息，Q145）：甲项目的确认项 / 会话 / 群消息现在应被外发，其它仍不外发
	all := store.SearchKinds
	_, err := e.ctl.SetScope(e.ctx, &all, nil)
	e.must(err)
	waitFor(t, "新放开的类型被嵌入", 20*time.Second, func() bool {
		s := e.sent()
		return strings.Contains(s, "mk-a-confirm") && strings.Contains(s, "mk-a-session") && strings.Contains(s, "mk-a-chat")
	})
	e.waitCovered()
	assertNever("阶段 2")

	// 阶段 3：库里的条目也只属于范围内
	for kind, m := range e.entries() {
		for ref, en := range m {
			if en.ProjectID != 0 && en.ProjectID != w.A.ID {
				t.Fatalf("库里出现了别的项目的条目：%s/%s project=%d", kind, ref, en.ProjectID)
			}
		}
	}
}

// V3：五类内容的每一个会外发的文字（标题与正文、群名与群消息）都要先隐去凭据，不是只有文档正文。
// 每处放一个独一无二的凭据值（令牌形态或「键 = 值」形态），外发的全部文本里一个都不许出现，占位符要出现。
func TestV3EveryKindAndFieldIsRedactedBeforeSending(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-r")
	secrets := map[string]string{
		"doc-title": "sk-DOCTITLEabcdefghijklmnop1234", "doc-body": "DocBodySecret9",
		"task-title": "sk-TASKTITLEabcdefghijklmnop12", "task-body": "TaskBodySecret9",
		"confirm-title": "sk-CONFTITLEabcdefghijklmnop1", "confirm-body": "ConfBodySecret9",
		"session-title": "sk-SESSTITLEabcdefghijklmnop1", "session-body": "SessBodySecret9",
		"chat-title": "sk-CHATTITLEabcdefghijklmnop12", "chat-body": "ChatBodySecret9",
	}
	e.doc("wf-r", p.ID, "文档 "+secrets["doc-title"], longBody+"mk-r-doc password = "+secrets["doc-body"])
	e.task("wf-r", store.ProjectBoardKey(p.ID), "任务 "+secrets["task-title"], longBody+"mk-r-task token = "+secrets["task-body"])
	e.confirm("wf-r", "确认项 "+secrets["confirm-title"], longBody+"mk-r-confirm secret = "+secrets["confirm-body"])
	e.session("wf-r", "会话 "+secrets["session-title"], longBody+"mk-r-session api_key = "+secrets["session-body"])
	e.group("g-r", "群 "+secrets["chat-title"], uid(p.ID))
	e.chat("g-r", "wf-r", longBody+"mk-r-chat password = "+secrets["chat-body"])

	e.enable(store.SearchKinds, p.ID)
	e.waitCovered()
	sent := e.sent()
	for _, m := range []string{"mk-r-doc", "mk-r-task", "mk-r-confirm", "mk-r-session", "mk-r-chat"} {
		if !strings.Contains(sent, m) {
			t.Fatalf("前置：%s 这一类应被外发（否则没有验证到它的隐去）", m)
		}
	}
	for where, secret := range secrets {
		if strings.Contains(sent, secret) {
			t.Fatalf("%s 里的凭据没有被隐去就外发了：%s", where, secret)
		}
	}
	if n := strings.Count(sent, Redacted); n < len(secrets) {
		t.Fatalf("每处凭据都应被替换成占位符：占位符只出现 %d 次，凭据有 %d 处", n, len(secrets))
	}
}

func TestV3QueryTextIsRedactedBeforeSending(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "轿车保养手册", longBody+"轿车 保养 mk-q-doc")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	e.fake.Reset()
	res := e.query("汽车维修 sk-QUERYSECRETabcdefghijklmnop123456 password = hunter2query")
	if res.State != StateOK {
		t.Fatalf("查询应成功：%s %s", res.State, res.Reason)
	}
	sent := e.sent()
	if sent == "" || strings.Contains(sent, "QUERYSECRET") || strings.Contains(sent, "hunter2query") {
		t.Fatalf("查询里的凭据必须在外发前隐去：%q", sent)
	}
	for _, a := range e.fake.Auths() {
		if a != "Bearer "+testKey {
			t.Fatalf("Authorization 头不对（密钥只该出现在这里）：%q", a)
		}
	}
}

func TestV8UntickDeletesImmediatelyAndNeverResurrects(t *testing.T) {
	e := newCtlEnv(t)
	a := e.project("alpha", "wf-a")
	b := e.project("beta", "wf-b")
	for i := 0; i < 3; i++ {
		e.doc("wf-a", a.ID, fmt.Sprintf("甲文档%d", i), longBody+fmt.Sprintf("mk-a-%d 轿车保养", i))
	}
	for i := 0; i < 30; i++ {
		e.doc("wf-b", b.ID, fmt.Sprintf("乙文档%d", i), longBody+fmt.Sprintf("mk-b-%d 数据库备份", i))
	}
	e.fake.SetDelay(100 * time.Millisecond)
	e.enable([]string{"doc"}, a.ID, b.ID)
	// 载入索引，并确认乙项目的内容确实在里面
	waitFor(t, "乙项目开始被嵌入", 20*time.Second, func() bool { return strings.Contains(e.sent(), "mk-b-") })

	// 在流水线忙着的时候取消勾选乙
	res, err := e.ctl.SetScope(e.ctx, nil, &[]uint{a.ID})
	e.must(err)
	if len(res.Removed) != 1 || res.Removed[0] != b.ID {
		t.Fatalf("应移除乙：%+v", res)
	}
	// 返回时乙的向量已经同步删光
	for kind, m := range e.entries() {
		for ref, en := range m {
			if en.ProjectID == b.ID {
				t.Fatalf("取消勾选返回之后库里仍有乙项目的条目：%s/%s", kind, ref)
			}
		}
	}
	// 让流水线继续跑一会儿：乙的条目不能被复活
	e.fake.SetDelay(0)
	e.waitCovered()
	time.Sleep(300 * time.Millisecond)
	for kind, m := range e.entries() {
		for ref, en := range m {
			if en.ProjectID == b.ID {
				t.Fatalf("取消勾选的项目被复活了：%s/%s", kind, ref)
			}
		}
	}
	if st := e.status(false); st.Chunks == 0 {
		t.Fatal("甲项目的向量应保留")
	}
	// 再取消全部：什么都不剩，索引释放前查询回 no_project
	_, err = e.ctl.SetScope(e.ctx, nil, &[]uint{})
	e.must(err)
	if e.entryCount() != 0 {
		t.Fatalf("取消全部勾选后库里应为空：%d", e.entryCount())
	}
	if st := e.status(false); st.Chunks != 0 || st.State != StateNoProject {
		t.Fatalf("取消全部勾选后：%+v", st)
	}
}

func TestBudgetStopsTheDayAndResumesWhenRaised(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 8; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), strings.Repeat(longBody, 6)+fmt.Sprintf("mk-budget-%d", i))
	}
	_, err := e.emb.UpdateConfig(e.ctx, embedding.Update{DailyTokenCap: ptr(int64(1000)), BatchSize: ptr(1)})
	e.must(err)
	e.enable([]string{"doc"}, p.ID)
	waitFor(t, "额度用完后进入 budget 状态", 20*time.Second, func() bool { return e.status(false).State == StateBudget })

	sentRunes := 0
	for _, s := range e.fake.Inputs() {
		sentRunes += len([]rune(s))
	}
	if sentRunes == 0 || sentRunes > 1000 {
		t.Fatalf("应当在额度内先嵌入一部分、且不超过每日额度 1000：%d", sentRunes)
	}
	reqs := e.fake.Requests()
	time.Sleep(200 * time.Millisecond)
	if e.fake.Requests() != reqs {
		t.Fatal("额度用完之后不该继续外发")
	}
	if st := e.status(true); st.Covered >= st.Eligible {
		t.Fatalf("额度用完时不该已经全部追平：%+v", st)
	}

	// 调高额度（不限）→ 继续并最终追平
	_, err = e.emb.UpdateConfig(e.ctx, embedding.Update{DailyTokenCap: ptr(int64(0))})
	e.must(err)
	e.ctl.Notify()
	e.waitCovered()
}

func TestRetryableErrorsBackOffAndRecover(t *testing.T) {
	e := newCtlEnv(t, func(o *Options) { o.BackoffMin, o.BackoffMax = 250*time.Millisecond, 400*time.Millisecond })
	p := e.project("alpha", "wf-a")
	for i := 0; i < 4; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-retry-%d", i))
	}
	e.fake.FailWith(503, 3)
	e.enable([]string{"doc"}, p.ID)
	waitFor(t, "遇到 503 进入重试状态", 10*time.Second, func() bool { return e.status(false).State == StateRetry })
	st := e.status(false)
	if st.RetryAt == nil || st.LastError == "" {
		t.Fatalf("重试状态应带下次重试时间与最近错误：%+v", st)
	}
	e.waitCovered() // 服务恢复后自动追平，不需要人工干预
	if e.fake.Requests() < 4 {
		t.Fatalf("应当重试过：只有 %d 次请求", e.fake.Requests())
	}
	if run, _ := e.st.GetSemanticRun(e.ctx); run.Paused {
		t.Fatal("可重试的错误不该触发自动暂停")
	}
}

func TestAuthFailureAutoPausesWithoutSecretsAndResumes(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "文档", longBody+"mk-auth")
	e.fake.FailWith(401, -1)
	e.enable([]string{"doc"}, p.ID)
	waitFor(t, "鉴权失败后自动暂停", 10*time.Second, func() bool {
		run, _ := e.st.GetSemanticRun(e.ctx)
		return run.Paused && run.PauseReason != ""
	})
	waitFor(t, "工作协程退出", 5*time.Second, func() bool { return !e.ctl.Running() })
	st := e.status(false)
	if st.State != StateAttention || st.Reason == "" {
		t.Fatalf("自动暂停应是 attention 状态并带原因：%+v", st)
	}
	if strings.Contains(st.Reason, testKey) || strings.Contains(st.LastError, testKey) {
		t.Fatalf("原因里不该含密钥：%q / %q", st.Reason, st.LastError)
	}
	reqs := e.fake.Requests()
	time.Sleep(200 * time.Millisecond)
	if e.fake.Requests() != reqs {
		t.Fatal("自动暂停之后不该继续外发")
	}
	// 修好之后点「继续」
	e.fake.FailWith(0, 0)
	e.must(e.ctl.Resume(e.ctx))
	e.waitCovered()
	if run, _ := e.st.GetSemanticRun(e.ctx); run.Paused || run.PauseReason != "" {
		t.Fatalf("继续之后应清掉暂停与原因：%+v", run)
	}
}

func TestDimensionMismatchAutoPauses(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "文档", longBody+"mk-dim")
	e.fake.OverrideDimensions(8)
	e.enable([]string{"doc"}, p.ID)
	waitFor(t, "维度不符后自动暂停", 10*time.Second, func() bool {
		run, _ := e.st.GetSemanticRun(e.ctx)
		return run.Paused && strings.Contains(run.PauseReason, "维")
	})
	if e.entryCount() != 0 {
		t.Fatal("维度不符的向量不能落库")
	}
}

func TestBadRequestIsolatesTheRejectedEntry(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	var bad model.ProjectDoc
	for i := 0; i < 6; i++ {
		body := longBody + fmt.Sprintf("mk-ok-%d 轿车保养", i)
		if i == 3 {
			body = longBody + "mk-danger DANGERWORD"
		}
		d := e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), body)
		if i == 3 {
			bad = d
		}
	}
	e.fake.RejectContaining("DANGERWORD")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	st := e.status(false)
	if st.Failed != 1 || st.Entries != 5 {
		t.Fatalf("被拒绝的那条应单独标成失败，其它 5 条正常：%+v", st)
	}
	if st.State == StateAttention || st.Paused {
		t.Fatalf("个别内容被拒绝不该暂停整条流水线：%+v", st)
	}
	en := e.entries()["doc"][uid(bad.ID)]
	if en.State != "skipped" || !strings.HasPrefix(en.Sig, "failed|") {
		t.Fatalf("失败条目的记录不对：%+v", en)
	}
	// 失败条目内容不变就不再重试
	reqs := e.fake.Requests()
	e.ctl.Rescan()
	time.Sleep(250 * time.Millisecond)
	if e.fake.Requests() != reqs {
		t.Fatalf("失败条目内容没变，不该反复重试：%d → %d", reqs, e.fake.Requests())
	}
}

func TestSystemicBadRequestAutoPauses(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 8; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-sys-%d DANGERWORD", i))
	}
	e.fake.RejectContaining("DANGERWORD")
	e.enable([]string{"doc"}, p.ID)
	waitFor(t, "连续被拒绝后自动暂停", 10*time.Second, func() bool {
		run, _ := e.st.GetSemanticRun(e.ctx)
		return run.Paused && run.PauseReason != ""
	})
}

func TestSignatureChangeNeedsExplicitRebuild(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 3; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-sig-%d 轿车保养", i))
	}
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	if res := e.query("汽车维修"); res.State != StateOK || len(res.Hits) == 0 {
		t.Fatalf("改签名之前查询应正常：%s %v", res.State, res.Hits)
	}

	// 换维度 → 签名变了
	_, err := e.emb.UpdateConfig(e.ctx, embedding.Update{Dimensions: ptr(32)})
	e.must(err)
	e.ctl.Notify()
	waitFor(t, "状态变为 needs_rebuild", 10*time.Second, func() bool { return e.status(false).State == StateNeedsRebuild })
	waitFor(t, "工作协程退出", 5*time.Second, func() bool { return !e.ctl.Running() })
	e.fake.Reset()
	if res := e.query("汽车维修"); res.State != StateNeedsRebuild || len(res.Hits) != 0 {
		t.Fatalf("签名变了之后查询应回 needs_rebuild：%s %v", res.State, res.Hits)
	}
	if e.fake.Requests() != 0 {
		t.Fatal("签名变了、没确认重建之前，不该有任何出站（包括查询）")
	}
	if st := e.status(false); st.StaleEntries != 3 {
		t.Fatalf("应有 3 个旧向量条目：%+v", st)
	}

	// 用户确认重建
	rb, err := e.ctl.Rebuild(e.ctx)
	e.must(err)
	if rb.Dropped != 3 {
		t.Fatalf("应删掉 3 个旧条目：%+v", rb)
	}
	e.waitCovered()
	for _, m := range e.entries() {
		for _, en := range m {
			if en.Sig != "fake-model|32" {
				t.Fatalf("重建后条目应是新签名：%s", en.Sig)
			}
		}
	}
	if res := e.query("汽车维修"); res.State != StateOK || len(res.Hits) == 0 {
		t.Fatalf("重建之后查询应恢复：%s %s", res.State, res.Reason)
	}
	if _, err := e.ctl.Rebuild(e.ctx); err == nil {
		t.Fatal("没有可重建的内容时应返回错误")
	}
}

// 相似度下限与单价不参与向量签名：改它们不会让状态变成 needs_rebuild，不会重算向量，也不会有任何出站（#273 / Q152）。
func TestMinScoreAndPriceChangesNeverTriggerReembedding(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 3; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-ms-%d 轿车保养", i))
	}
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	before := e.entries()
	e.fake.Reset()

	view, err := e.emb.UpdateConfig(e.ctx, embedding.Update{MinScore: ptr(0.75), PricePerMillion: ptr(2.5), PriceCurrency: ptr("$")})
	e.must(err)
	cfg := view.Config
	if cfg.MinScore != 0.75 || cfg.PricePerMillion != 2.5 || cfg.PriceCurrency != "$" {
		t.Fatalf("新字段应已保存：%+v", cfg)
	}
	for kind, m := range before {
		for ref, en := range m {
			if en.Sig != SigOf(cfg) {
				t.Fatalf("改完之后签名仍应等于已有条目的签名（只看模型与维度）：%s/%s %q vs %q", kind, ref, en.Sig, SigOf(cfg))
			}
		}
	}
	e.ctl.Notify()
	time.Sleep(300 * time.Millisecond) // 给工作协程一个反应的机会；任何重算都会在这里露出来

	if st := e.status(false); st.State == StateNeedsRebuild || st.StaleEntries != 0 || st.MinScore != 0.75 {
		t.Fatalf("改下限与单价不该让索引失效：%+v", st)
	}
	if e.fake.Requests() != 0 {
		t.Fatalf("改下限与单价不该有任何出站：%d", e.fake.Requests())
	}
	after := e.entries()
	for kind, m := range before {
		for ref, en := range m {
			if got, ok := after[kind][ref]; !ok || got.Sig != en.Sig || got.UpdatedAt != en.UpdatedAt {
				t.Fatalf("向量条目不该变：%s/%s %+v → %+v", kind, ref, en, got)
			}
		}
	}
}

func TestSignatureChangeDuringFlightDiscardsTheBatch(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 3; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("甲文档%d", i), longBody+fmt.Sprintf("mk-flight-a-%d", i))
	}
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered() // 三篇已按旧签名（64 维）落库
	for i := 0; i < 6; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("乙文档%d", i), longBody+fmt.Sprintf("mk-flight-b-%d", i))
	}
	e.fake.SetDelay(200 * time.Millisecond)
	reqs := e.fake.Requests()
	e.ctl.Rescan()
	waitFor(t, "新文档的请求已在路上", 10*time.Second, func() bool { return e.fake.Requests() > reqs })
	// 请求还没返回时改维度
	_, err := e.emb.UpdateConfig(e.ctx, embedding.Update{Dimensions: ptr(32)})
	e.must(err)
	e.ctl.Notify()
	e.fake.SetDelay(0)
	waitFor(t, "进入 needs_rebuild", 10*time.Second, func() bool { return e.status(false).State == StateNeedsRebuild })
	waitFor(t, "工作协程退出", 5*time.Second, func() bool { return !e.ctl.Running() })

	// 在路上的那批向量属于别的签名：不能按任何签名落库；已落库的块维度与签名必须一致
	if n := e.entryCount(); n != 3 {
		t.Fatalf("改签名之后不该再有新条目落库（应仍是 3 个旧条目）：%d", n)
	}
	for _, m := range e.entries() {
		for _, en := range m {
			if en.Sig != "fake-model|64" {
				t.Fatalf("不该出现别的签名：%s", en.Sig)
			}
			chunks, err := e.st.SemanticChunkVectors(e.ctx, en.Kind, en.Ref)
			e.must(err)
			for _, c := range chunks {
				if c.Dims != 64 {
					t.Fatalf("签名与向量维度错配：签名 %s，块维度 %d", en.Sig, c.Dims)
				}
			}
		}
	}
}

func TestChunkLevelReuseAfterEdit(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	var sb strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&sb, "第 %d 段讲述了一个与保养无关的独立故事，里面有编号 %d 的细节和一些用来凑字数的句子。\n", i, i*7+3)
	}
	d := e.doc("wf-a", p.ID, "长文档", sb.String())
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	first := len(e.fake.Inputs())
	if first < 4 {
		t.Fatalf("长文档应被切成多块：%d", first)
	}
	// 只改最后一行
	body := strings.TrimRight(sb.String(), "\n")
	body = body[:strings.LastIndex(body, "\n")] + "\n结尾换成了一句全新的话：mk-edit-tail 非常特别。\n"
	e.editDoc(d.ID, body)
	e.ctl.Rescan()
	waitFor(t, "改动被重新嵌入", 20*time.Second, func() bool { return strings.Contains(e.sent(), "mk-edit-tail") })
	e.waitCovered()
	extra := len(e.fake.Inputs()) - first
	if extra < 1 || extra > 2 {
		t.Fatalf("只改了最后一行，重新外发的块应只有 1～2 个（实际 %d，首次 %d 个）：块级复用失效", extra, first)
	}
}

func TestChatAppendOnlyReembedsTheOpenSegment(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	e.group("g-a", "甲群", uid(p.ID))
	for i := 1; i <= 250; i++ {
		e.chat("g-a", "wf-a", fmt.Sprintf("第 %d 条消息：我们在讨论轿车保养的第 %d 个细节，内容足够长。", i, i))
	}
	e.enable([]string{"chat"}, p.ID)
	e.waitCovered()
	e.fake.Reset()
	e.chat("g-a", "wf-a", "新来的一条消息 mk-chat-append：继续讨论轿车保养相关事宜。")
	e.ctl.Rescan()
	waitFor(t, "新消息被嵌入", 20*time.Second, func() bool { return strings.Contains(e.sent(), "mk-chat-append") })
	e.waitCovered()
	sent := e.sent()
	// 写满的第 0 段（seq 1..199）不该被重发
	for _, n := range []string{"第 1 条消息", "第 50 条消息", "第 150 条消息", "第 199 条消息"} {
		if strings.Contains(sent, n) {
			t.Fatalf("写满的段不该重新外发：出现了 %q", n)
		}
	}
	// 开放的第 1 段只有尾部变化的块被重发，不是整段
	if e.fake.Requests() > 3 {
		t.Fatalf("追加一条消息只该重发尾部的块，实际请求 %d 次", e.fake.Requests())
	}
}

func TestSourceRowChangeWithSameTextDoesNotResend(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	d := e.doc("wf-a", p.ID, "文档", longBody+"mk-touch")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	before := e.entries()["doc"][uid(d.ID)]
	reqs := e.fake.Requests()
	// 只改状态（版本戳变了，文本没变）
	e.must(e.db.Model(&model.ProjectDoc{}).Where("id = ?", d.ID).Updates(map[string]any{"status": "review", "updated_at": time.Now().Add(time.Hour)}).Error)
	e.ctl.Rescan()
	waitFor(t, "版本戳被更新", 10*time.Second, func() bool { return e.entries()["doc"][uid(d.ID)].FP != before.FP })
	time.Sleep(100 * time.Millisecond)
	if e.fake.Requests() != reqs {
		t.Fatalf("文本没变不该外发：%d → %d", reqs, e.fake.Requests())
	}
	if after := e.entries()["doc"][uid(d.ID)]; after.TextHash != before.TextHash || after.Chunks != before.Chunks {
		t.Fatalf("文本哈希与块数应保持：%+v → %+v", before, after)
	}
}

func TestMovingBetweenTickedProjectsRetagsWithoutSending(t *testing.T) {
	e := newCtlEnv(t)
	a := e.project("alpha", "wf-a")
	b := e.project("beta", "wf-b")
	d := e.doc("wf-a", a.ID, "轿车保养手册", longBody+"轿车 保养 mk-move")
	e.enable([]string{"doc"}, a.ID, b.ID)
	e.waitCovered()
	countDocSends := func() int {
		n := 0
		for _, in := range e.fake.Inputs() {
			if strings.Contains(in, "mk-move") {
				n++
			}
		}
		return n
	}
	sendsBefore := countDocSends()
	// 项目甲范围内能搜到，乙范围内搜不到
	if !hasHit(e.query("汽车维修", func(p *QueryParams) { p.ProjectID = a.ID }), "doc", uid(d.ID)) {
		t.Fatal("移动之前，甲范围内应能搜到")
	}
	e.must(e.db.Model(&model.ProjectDoc{}).Where("id = ?", d.ID).Update("project_id", b.ID).Error)
	// 回源按真实归属校验：马上就不在甲的范围里了（不必等后台对账）
	if hasHit(e.query("汽车维修", func(p *QueryParams) { p.ProjectID = a.ID }), "doc", uid(d.ID)) {
		t.Fatal("文档移走之后，甲范围里不该再搜到")
	}
	// 后台对账之后：归属快照更新，乙范围里搜得到，且没有重新外发
	e.ctl.Rescan()
	waitFor(t, "归属快照被更新", 10*time.Second, func() bool { return e.entries()["doc"][uid(d.ID)].ProjectID == b.ID })
	if !hasHit(e.query("汽车维修", func(p *QueryParams) { p.ProjectID = b.ID }), "doc", uid(d.ID)) {
		t.Fatal("对账之后，乙范围里应搜得到")
	}
	if n := countDocSends(); n != sendsBefore {
		t.Fatalf("移动文档（文本没变）不该触发重新嵌入：外发次数 %d → %d", sendsBefore, n)
	}
}

func TestCapacityLimitStopsEmbedding(t *testing.T) {
	e := newCtlEnv(t, func(o *Options) { o.MaxChunks = 6 })
	p := e.project("alpha", "wf-a")
	for i := 0; i < 10; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-cap-%d", i))
	}
	e.enable([]string{"doc"}, p.ID)
	waitFor(t, "达到块数上限后进入 full 状态", 20*time.Second, func() bool { return e.status(false).State == StateFull })
	if st := e.status(false); st.Chunks == 0 || st.Chunks > 6 {
		t.Fatalf("应先嵌入一批、且块数绝不超过上限 6：%d", st.Chunks)
	}
	reqs := e.fake.Requests()
	time.Sleep(200 * time.Millisecond)
	if e.fake.Requests() != reqs {
		t.Fatal("达到上限后不该继续外发")
	}
}

func TestClearDeletesEverythingAndPauses(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 3; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-clear-%d", i))
	}
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	e.query("汽车维修")
	res, err := e.ctl.Clear(e.ctx)
	e.must(err)
	if res.Entries != 3 || res.Chunks < 3 {
		t.Fatalf("应清掉 3 个条目：%+v", res)
	}
	if e.entryCount() != 0 {
		t.Fatal("清除之后库里应为空")
	}
	if loaded, _, _, _ := e.ctl.IndexLoaded(); loaded {
		t.Fatal("清除之后不该保留内存索引")
	}
	waitFor(t, "清除后工作协程退出", 5*time.Second, func() bool { return !e.ctl.Running() })
	if st := e.status(false); st.State != StatePaused || len(st.ProjectIDs) != 1 {
		t.Fatalf("清除后应暂停且保留勾选的项目：%+v", st)
	}
	reqs := e.fake.Requests()
	time.Sleep(150 * time.Millisecond)
	if e.fake.Requests() != reqs {
		t.Fatal("清除后暂停，不该重新嵌入")
	}
	e.must(e.ctl.Resume(e.ctx))
	e.waitCovered()
	if e.entryCount() != 3 {
		t.Fatalf("继续之后应重新嵌回 3 个条目：%d", e.entryCount())
	}
}

func TestSetEnabledRequiresUsableKeyAndDimensions(t *testing.T) {
	e := newCtlEnv(t)
	_, err := e.emb.ClearKey(e.ctx)
	e.must(err)
	_, err = e.ctl.SetEnabled(e.ctx, true)
	if nr, ok := IsNotReady(err); !ok || !strings.Contains(nr.Reason, "API Key") {
		t.Fatalf("没有密钥时不能打开：%v", err)
	}
	_, err = e.emb.SetKey(e.ctx, testKey)
	e.must(err)
	_, err = e.emb.UpdateConfig(e.ctx, embedding.Update{Dimensions: ptr(0)})
	e.must(err)
	_, err = e.ctl.SetEnabled(e.ctx, true)
	if nr, ok := IsNotReady(err); !ok || !strings.Contains(nr.Reason, "维度") {
		t.Fatalf("维度为 0 时不能打开：%v", err)
	}
	if run, _ := e.st.GetSemanticRun(e.ctx); run.Enabled {
		t.Fatal("被拒绝时不该改动开关")
	}
	_, err = e.emb.UpdateConfig(e.ctx, embedding.Update{Dimensions: ptr(64)})
	e.must(err)
	if _, err := e.ctl.SetEnabled(e.ctx, true); err != nil {
		t.Fatalf("条件满足后应能打开：%v", err)
	}
	// 打开会清除暂停
	e.must(e.ctl.Pause(e.ctx))
	if _, err := e.ctl.SetEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ctl.SetEnabled(e.ctx, true); err != nil {
		t.Fatal(err)
	}
	if run, _ := e.st.GetSemanticRun(e.ctx); run.Paused {
		t.Fatal("重新打开应清除暂停")
	}
}

func TestSetScopeValidatesAtomically(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	if _, err := e.ctl.SetScope(e.ctx, &[]string{"doc", "terminal"}, &[]uint{p.ID}); err == nil {
		t.Fatal("不认识的类型应被拒绝")
	}
	if ids, _ := e.st.SemanticProjectIDs(e.ctx); len(ids) != 0 {
		t.Fatalf("校验失败时项目勾选也不该被改动：%v", ids)
	}
	if _, err := e.ctl.SetScope(e.ctx, nil, &[]uint{p.ID, 9999}); err == nil {
		t.Fatal("不存在的项目应被拒绝")
	}
	if ids, _ := e.st.SemanticProjectIDs(e.ctx); len(ids) != 0 {
		t.Fatalf("被拒绝时不该改动勾选：%v", ids)
	}
}

func TestDeletedProjectIsPrunedAndItsVectorsRemoved(t *testing.T) {
	e := newCtlEnv(t)
	a := e.project("alpha", "wf-a")
	b := e.project("beta", "wf-b")
	e.doc("wf-a", a.ID, "甲文档", longBody+"mk-prune-a")
	e.doc("wf-b", b.ID, "乙文档", longBody+"mk-prune-b")
	e.enable([]string{"doc"}, a.ID, b.ID)
	e.waitCovered()
	e.must(e.db.Delete(&model.Project{}, b.ID).Error)
	e.ctl.Rescan()
	waitFor(t, "已删除项目的勾选与向量被清理", 10*time.Second, func() bool {
		ids, _ := e.st.SemanticProjectIDs(e.ctx)
		return len(ids) == 1 && ids[0] == a.ID && e.entryCount() == 1
	})
}

func TestEmbeddingIsOnlyReachedThroughTheService_V5(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{`"net/http"`, `"net"`, `"net/url"`} {
			if strings.Contains(string(raw), banned) {
				t.Errorf("%s 引入了 %s：语义检索的所有出站必须经过 embedding.Service.Embed（V5）", f, banned)
			}
		}
	}
}

// 计划是更早算出来的：期间用户取消了某个内容类型，外发前必须按最新设置再筛一遍（V2 的「内容类型」那一半）。
func TestV2GroupSendIsFilteredByTheLatestAllowedKinds(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	doc := e.doc("wf-a", p.ID, "允许的文档", longBody+"mk-kind-doc")
	task := e.task("wf-a", store.ProjectBoardKey(p.ID), "已取消类型的任务", longBody+"mk-kind-task")
	view, err := e.emb.Status(e.ctx)
	e.must(err)
	ev := &eval{
		run: store.SemanticRun{Enabled: true, Kinds: []string{"doc"}}, pids: []uint{p.ID},
		cfg: view.Config, key: view.Key, sig: SigOf(view.Config),
	}
	e.ctl.carry = map[string]Vec{} // 这里不起工作协程，自己充当它
	pl := &plan{entries: map[string]map[string]model.EmbedEntry{}}
	items := []todoItem{
		{Kind: "task", Ref: uid(task.ID), Info: store.SemanticSourceInfo{FP: "fp-task", WorkflowID: "wf-a", ProjectID: p.ID}},
		{Kind: "doc", Ref: uid(doc.ID), Info: store.SemanticSourceInfo{FP: "fp-doc", WorkflowID: "wf-a", ProjectID: p.ID}},
	}
	n, err := e.ctl.processGroup(e.ctx, ev, e.ctl.currentGen(), pl, items, &backoff{min: time.Millisecond, max: time.Millisecond})
	e.must(err)
	if n != 1 {
		t.Fatalf("只有允许类型里的那一个该被处理：%d", n)
	}
	if s := e.sent(); !strings.Contains(s, "mk-kind-doc") || strings.Contains(s, "mk-kind-task") {
		t.Fatalf("取消了类型的任务不该外发：%q", s)
	}
}

// 范围一变（代数前进），后面的批次一个都不再发出去。
func TestV2NoBatchIsSentAfterTheScopeGenerationMoves(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	doc := e.doc("wf-a", p.ID, "文档", longBody+"mk-gen-doc")
	view, err := e.emb.Status(e.ctx)
	e.must(err)
	ev := &eval{
		run: store.SemanticRun{Enabled: true, Kinds: []string{"doc"}}, pids: []uint{p.ID},
		cfg: view.Config, key: view.Key, sig: SigOf(view.Config),
	}
	e.ctl.carry = map[string]Vec{}
	pl := &plan{entries: map[string]map[string]model.EmbedEntry{}}
	items := []todoItem{{Kind: "doc", Ref: uid(doc.ID), Info: store.SemanticSourceInfo{FP: "fp", WorkflowID: "wf-a", ProjectID: p.ID}}}

	gen := e.ctl.currentGen()
	_, err = e.ctl.SetScope(e.ctx, nil, &[]uint{p.ID}) // 任何范围写入都会让代数前进
	e.must(err)
	_, err = e.ctl.processGroup(e.ctx, ev, gen, pl, items, &backoff{min: time.Millisecond, max: time.Millisecond})
	if !errors.Is(err, errScopeChanged) {
		t.Fatalf("代数已前进，应以 errScopeChanged 停下：%v", err)
	}
	if n := e.fake.Requests(); n != 0 {
		t.Fatalf("代数前进之后不该再外发：%d", n)
	}
}

// 关闭与暂停是「立刻生效」的：流水线正忙着（一组里有很多批）时点下去，返回的那一刻工作协程已经退出、不会再有新的请求、
// 也不会再落库——不是等这一组做完。这里把批大小调到 1、每个请求慢一点，让一组里有几十个请求，再在中途叫停。
func TestV1DisableAndPauseStopTheBusyPipelineAtOnce(t *testing.T) {
	for _, how := range []string{"disable", "pause"} {
		t.Run(how, func(t *testing.T) {
			e := newCtlEnv(t)
			_, err := e.emb.UpdateConfig(e.ctx, embedding.Update{BatchSize: ptr(1)})
			e.must(err)
			p := e.project("alpha", "wf-a")
			for i := 0; i < 4; i++ {
				e.doc("wf-a", p.ID, fmt.Sprintf("长文档%d", i), filler(100+i, 3000))
			}
			e.fake.SetDelay(40 * time.Millisecond)
			e.enable([]string{"doc"}, p.ID)
			waitFor(t, "开始外发", 10*time.Second, func() bool { return e.fake.Requests() >= 3 })

			if how == "disable" {
				_, err = e.ctl.SetEnabled(e.ctx, false)
			} else {
				err = e.ctl.Pause(e.ctx)
			}
			e.must(err)
			if e.ctl.Running() {
				t.Fatal("返回的那一刻工作协程就该已经退出")
			}
			if loaded, _, _, _ := e.ctl.IndexLoaded(); loaded {
				t.Fatal("叫停之后不该保留内存索引")
			}
			sent, stored := e.fake.Requests(), e.entryCount()
			if sent >= 20 || stored >= 4 {
				t.Fatalf("测试前提不成立：应当在中途叫停（已发 %d 个请求、落库 %d 条）", sent, stored)
			}
			time.Sleep(300 * time.Millisecond)
			if got := e.fake.Requests(); got != sent {
				t.Fatalf("叫停之后不该再有新请求：%d → %d", sent, got)
			}
			if got := e.entryCount(); got != stored {
				t.Fatalf("叫停之后不该再落库：%d → %d", stored, got)
			}

			// 恢复之后能从中断处追平，不会卡死
			e.fake.SetDelay(0)
			if how == "disable" {
				_, err = e.ctl.SetEnabled(e.ctx, true)
			} else {
				err = e.ctl.Resume(e.ctx)
			}
			e.must(err)
			e.waitCovered()
		})
	}
}

// 退避等待是可以被唤醒的：服务修好之后点「重新扫描」立刻重试，不必干等完退避；而在退避睡眠里关闭 / 暂停同样立刻生效。
func TestRetryBackoffEndsEarlyOnRescanAndStopsOnDisable(t *testing.T) {
	hour := func(o *Options) { o.BackoffMin, o.BackoffMax = time.Hour, time.Hour }
	setup := func(t *testing.T) (*ctlEnv, model.Project) {
		e := newCtlEnv(t, hour)
		p := e.project("alpha", "wf-a")
		e.doc("wf-a", p.ID, "文档", longBody+"mk-backoff")
		e.fake.FailWith(503, 1)
		e.enable([]string{"doc"}, p.ID)
		waitFor(t, "遇到 503 进入重试状态", 10*time.Second, func() bool { return e.status(false).State == StateRetry })
		return e, p
	}

	t.Run("rescan", func(t *testing.T) {
		e, _ := setup(t)
		// 退避带 ±20% 的抖动：一小时的退避实际是 48 ~ 72 分钟，所以下限取 45 分钟（取 50 分钟会有约 8% 的概率误报）
		if st := e.status(false); st.RetryAt == nil || time.Until(*st.RetryAt) < 45*time.Minute {
			t.Fatalf("退避应约为一小时：%+v", st)
		}
		e.ctl.Rescan() // 服务已恢复（只失败了一次）：唤醒之后立刻重试并追平
		e.waitCovered()
	})
	t.Run("disable", func(t *testing.T) {
		e, _ := setup(t)
		_, err := e.ctl.SetEnabled(e.ctx, false)
		e.must(err)
		if e.ctl.Running() {
			t.Fatal("在退避睡眠里关闭，工作协程应当立刻退出")
		}
		n := e.fake.Requests()
		time.Sleep(100 * time.Millisecond)
		if e.fake.Requests() != n {
			t.Fatal("关闭之后不该再有请求")
		}
	})
}

// 关闭 / 暂停紧跟着恢复（用户连点）：每一次都按最新设置对齐，最终状态与最后一次设置一致，不会卡在「停着」。
func TestRapidToggleEndsInTheLastRequestedState(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 3; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-toggle-%d", i))
	}
	e.enable([]string{"doc"}, p.ID)
	for i := 0; i < 20; i++ {
		e.must(e.ctl.Pause(e.ctx))
		e.must(e.ctl.Resume(e.ctx))
	}
	e.waitCovered()
	e.must(e.ctl.Pause(e.ctx))
	if e.ctl.Running() {
		t.Fatal("最后一次是暂停：不该有工作协程")
	}
	e.must(e.ctl.Resume(e.ctx))
	e.doc("wf-a", p.ID, "之后新增的文档", longBody+"mk-toggle-late")
	e.ctl.Rescan()
	e.waitCovered()
	if !strings.Contains(e.sent(), "mk-toggle-late") {
		t.Fatal("恢复之后新增的内容应当被嵌入")
	}
}

// V2：每个外发的请求都在「真正发出之前」核对范围代数——哪怕前面睡过限速、期间范围已经变了，也一个请求都不会发出去。
func TestV2CallEmbedRefusesAStaleGenerationBeforeSending(t *testing.T) {
	e := newCtlEnv(t)
	gen := e.ctl.currentGen()
	if _, err := e.ctl.SetScope(e.ctx, nil, &[]uint{}); err != nil { // 范围一动，代数前进
		t.Fatal(err)
	}
	_, err := e.ctl.callEmbed(e.ctx, &eval{}, gen, []string{"不该发出去的文本"})
	if !errors.Is(err, errScopeChanged) {
		t.Fatalf("旧代数应被拒绝：%v", err)
	}
	if e.fake.Requests() != 0 {
		t.Fatalf("旧代数的批次不该外发：%d", e.fake.Requests())
	}
	// 当前代数照常外发（核对不是一刀切地拒绝）
	if _, err := e.ctl.callEmbed(e.ctx, &eval{sig: SigOf(mustCfg(t, e))}, e.ctl.currentGen(), []string{"可以发出去的文本"}); err != nil {
		t.Fatalf("当前代数应能外发：%v", err)
	}
	if e.fake.Requests() != 1 {
		t.Fatalf("当前代数应外发 1 次：%d", e.fake.Requests())
	}
}

// V6：嵌入有每分钟块数的限速（令牌桶，允许一次满额突发）。额度发完之后，下一批要「欠账」，必须等到还清才发，不是立刻发出去。
func TestV6ChunkRateLimitHoldsBackTheNextBatch(t *testing.T) {
	e := newCtlEnv(t, func(o *Options) { o.ChunksPerMinute = 20 })
	p := e.project("alpha", "wf-a")
	for i := 0; i < 30; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-rate-%d", i))
	}
	e.enable([]string{"doc"}, p.ID)
	waitFor(t, "第一分钟的额度（20 块）发完", 20*time.Second, func() bool { return len(e.fake.Inputs()) >= 20 })
	time.Sleep(1200 * time.Millisecond) // 下一批 5 块要欠账约 15 秒才还清：这段时间里一块都不该再发
	if n := len(e.fake.Inputs()); n != 20 {
		t.Fatalf("每分钟 20 块的限速下，额度发完之后不该再发：已发 %d 块", n)
	}
	if st := e.status(false); st.ChunksPerMinute != 20 {
		t.Fatalf("状态里应如实给出限速：%d", st.ChunksPerMinute)
	}
}

// V8：范围一变（取消勾选 / 取消类型 / 清除 / 重建），旧代数的流水线什么都不能再写进库：新条目、只更新版本戳、改归属三条写路径都一样。
// （下一轮对账会把复活的孤儿清掉，所以端到端的结果看不出区别——但这期间库里会短暂出现已取消勾选的向量，所以写路径本身必须拒绝。）
func TestV8StaleGenerationWritesNothing(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	doc := e.doc("wf-a", p.ID, "文档", longBody+"mk-stale-gen")
	gen := e.ctl.currentGen()
	if _, err := e.ctl.SetScope(e.ctx, nil, &[]uint{p.ID}); err != nil { // 任何范围写入都会让代数前进
		t.Fatal(err)
	}
	if e.ctl.currentGen() == gen {
		t.Fatal("前置：范围写入之后代数应已前进")
	}
	cfg := mustCfg(t, e)
	entry := model.EmbedEntry{
		Kind: "doc", Ref: uid(doc.ID), FP: "fp", TextHash: "th", Sig: SigOf(cfg), State: "ok",
		WorkflowID: "wf-a", ProjectID: p.ID,
	}
	chunks := []model.EmbedChunk{{Seq: 0, Hash: "c0", Dims: 8, Scale: 1, Vec: make([]byte, 8)}}

	ok, err := e.ctl.commit(e.ctx, gen, entry, chunks, nil, 0)
	if err != nil || ok {
		t.Fatalf("旧代数的落库应被拒绝（false, nil）：ok=%v err=%v", ok, err)
	}
	if e.entryCount() != 0 {
		t.Fatalf("旧代数的落库不该写进库：条目 %d", e.entryCount())
	}
	if err := e.ctl.commitTouchOrScopeErr(e.ctx, gen, entry); !errors.Is(err, errScopeChanged) {
		t.Fatalf("旧代数「只更新版本戳」应被拒绝：%v", err)
	}
	pl := &plan{
		entries: map[string]map[string]model.EmbedEntry{"doc": {entry.Ref: entry}},
		retag:   []todoItem{{Kind: "doc", Ref: entry.Ref, Info: store.SemanticSourceInfo{WorkflowID: "wf-a", ProjectID: p.ID}}},
	}
	if err := e.ctl.applyRetag(e.ctx, gen, pl); !errors.Is(err, errScopeChanged) {
		t.Fatalf("旧代数「改归属」应被拒绝：%v", err)
	}
	if e.entryCount() != 0 {
		t.Fatalf("三条写路径都被拒绝之后库里不该有条目：%d", e.entryCount())
	}
	// 当前代数照常写入（核对不是一刀切地拒绝）
	ok, err = e.ctl.commit(e.ctx, e.ctl.currentGen(), entry, chunks, nil, 0)
	if err != nil || !ok || e.entryCount() != 1 {
		t.Fatalf("当前代数应能落库：ok=%v err=%v 条目 %d", ok, err, e.entryCount())
	}
}

func mustCfg(t *testing.T, e *ctlEnv) embedding.Config {
	t.Helper()
	cfg, err := e.st.GetEmbeddingConfig(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
