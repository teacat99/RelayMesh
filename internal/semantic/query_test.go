package semantic

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

func TestQueryFindsSynonymsThatLexicalSearchCannot(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	car := e.doc("wf-a", p.ID, "轿车保养手册", longBody+"每五千公里要做一次轿车保养，更换机油和滤芯。")
	db := e.doc("wf-a", p.ID, "数据库备份说明", longBody+"每天夜里对数据库做一次备份，并复制到异地机房。")
	cat := e.doc("wf-a", p.ID, "小猫饲养记录", longBody+"小猫每天要吃两顿，猫咪的体重在慢慢增加。")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()

	// 查询词与文档没有任何公共词：词法检索不可能命中，向量要靠近义词
	q := "汽车维修"
	for _, body := range []string{car.Body, db.Body, cat.Body} {
		if strings.Contains(body, "汽车") || strings.Contains(body, "维修") {
			t.Fatal("测试数据错误：文档里不该含有查询词")
		}
	}
	res := e.query(q)
	if res.State != StateOK {
		t.Fatalf("查询应成功：%s %s", res.State, res.Reason)
	}
	if len(res.Hits) != 1 || !hasHit(res, "doc", uid(car.ID)) {
		t.Fatalf("应只命中轿车保养手册：%v", hitRefs(res))
	}
	h := res.Hits[0]
	if h.Title != "轿车保养手册" || h.Score < DefaultMinScore || h.Score > 1.001 || h.Snippet == "" || !strings.Contains(h.Snippet, "轿车") {
		t.Fatalf("命中的字段不对：%+v", h)
	}
	if h.WorkflowID != "wf-a" || h.ProjectID != p.ID || h.Path == "" {
		t.Fatalf("命中应带归属与路径：%+v", h)
	}
	if res.Total != 3 || res.Covered != 3 {
		t.Fatalf("覆盖率应是 3/3：%d/%d", res.Covered, res.Total)
	}
	// 另外两个主题各自命中各自的
	if r := e.query("猫咪"); !hasHit(r, "doc", uid(cat.ID)) || hasHit(r, "doc", uid(car.ID)) {
		t.Fatalf("猫咪应命中小猫饲养记录：%v", hitRefs(r))
	}
	if r := e.query("存储转储"); !hasHit(r, "doc", uid(db.ID)) {
		t.Fatalf("存储转储应命中数据库备份说明：%v", hitRefs(r))
	}
	// 完全无关的查询：不展示凑数的结果
	if r := e.query("宇宙飞船登月计划"); r.State != StateOK || len(r.Hits) != 0 {
		t.Fatalf("无关查询不该有命中：%v", hitRefs(r))
	}
}

// 评测校准用的单次查询下限覆盖：只改「展示哪些命中」，不改默认值，也不留在控制器里。
func TestQueryMinScoreOverrideOnlyAffectsThatQuery(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	car := e.doc("wf-a", p.ID, "轿车保养手册", longBody+"每五千公里要做一次轿车保养，更换机油和滤芯。")
	db := e.doc("wf-a", p.ID, "数据库备份说明", longBody+"每天夜里对数据库做一次备份，并复制到异地机房。")
	cat := e.doc("wf-a", p.ID, "小猫饲养记录", longBody+"小猫每天要吃两顿，猫咪的体重在慢慢增加。")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()

	const q = "汽车维修"
	base := e.query(q)
	if len(base.Hits) != 1 || !hasHit(base, "doc", uid(car.ID)) {
		t.Fatalf("默认下限应只命中轿车保养手册：%v", hitRefs(base))
	}
	top := base.Hits[0].Score

	floor := float32(-1) // 余弦相似度的最小值：等于不设下限
	all := e.query(q, func(p *QueryParams) { p.MinScore = &floor })
	if all.State != StateOK || len(all.Hits) != 3 {
		t.Fatalf("不设下限应看到范围内全部三篇：%s %v", all.State, hitRefs(all))
	}
	if all.Hits[0].Ref != uid(car.ID) {
		t.Fatalf("分数最高的仍应是轿车保养手册：%v", hitRefs(all))
	}
	for i := 1; i < len(all.Hits); i++ {
		if all.Hits[i].Score > all.Hits[i-1].Score {
			t.Fatalf("命中应按分数从高到低：%v", all.Hits)
		}
		if all.Hits[i].Score >= DefaultMinScore {
			t.Fatalf("被默认下限挡掉的命中分数应低于默认下限 %.2f：%+v", DefaultMinScore, all.Hits[i])
		}
	}
	if !hasHit(all, "doc", uid(db.ID)) || !hasHit(all, "doc", uid(cat.ID)) {
		t.Fatalf("另外两篇应在低下限下出现：%v", hitRefs(all))
	}

	// 下限比最高分还高：一条都不剩，但仍是 ok 回执（不是降级）
	above := top + 0.001
	if above > 1 {
		t.Fatalf("测试数据错误：最高分 %.4f 太接近 1", top)
	}
	none := e.query(q, func(p *QueryParams) { p.MinScore = &above })
	if none.State != StateOK || len(none.Hits) != 0 {
		t.Fatalf("下限高于最高分不该有命中：%s %v", none.State, hitRefs(none))
	}

	// 覆盖不留痕：之后不带覆盖的查询仍用默认下限
	if again := e.query(q); len(again.Hits) != 1 || !hasHit(again, "doc", uid(car.ID)) {
		t.Fatalf("覆盖只管那一次查询：%v", hitRefs(again))
	}
}

// 相似度下限取自设置里的「相似度下限」：默认 0.50，改完下一次查询立刻生效（不重启、不重新嵌入）；
// 状态里回显的是此刻生效的值；Options.MinScore 是更高优先级的强制覆盖（测试 / 运维用）。
func TestQueryMinScoreFollowsTheSettingAndStatusEchoesIt(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	car := e.doc("wf-a", p.ID, "轿车保养手册", longBody+"每五千公里要做一次轿车保养，更换机油和滤芯。")
	e.doc("wf-a", p.ID, "数据库备份说明", longBody+"每天夜里对数据库做一次备份，并复制到异地机房。")
	e.doc("wf-a", p.ID, "小猫饲养记录", longBody+"小猫每天要吃两顿，猫咪的体重在慢慢增加。")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	const q = "汽车维修"

	if DefaultMinScore != 0.50 || mustCfg(t, e).MinScore != 0.50 {
		t.Fatalf("默认相似度下限应是 0.50：常量 %v，配置 %v", DefaultMinScore, mustCfg(t, e).MinScore)
	}
	if got := e.status(false).MinScore; got != DefaultMinScore {
		t.Fatalf("状态应回显默认下限 %v：%v", DefaultMinScore, got)
	}
	if r := e.query(q); len(r.Hits) != 1 || !hasHit(r, "doc", uid(car.ID)) {
		t.Fatalf("默认下限应只命中轿车保养手册：%v", hitRefs(r))
	}

	set := func(v float64) {
		t.Helper()
		_, err := e.emb.UpdateConfig(e.ctx, embedding.Update{MinScore: &v})
		e.must(err)
	}
	// 调到最高档 0.90：测试用的假嵌入里最高分约 0.82，一条都不剩，但仍是 ok 回执（不是降级）
	set(0.90)
	if r := e.query(q); r.State != StateOK || len(r.Hits) != 0 {
		t.Fatalf("下限 0.90 应没有命中：%s %v", r.State, hitRefs(r))
	}
	if got := e.status(false).MinScore; got != 0.90 {
		t.Fatalf("状态应回显新下限 0.90：%v", got)
	}
	// 调回很低的 0.20：另外两篇的分数约 0，仍被挡掉，轿车保养手册回来
	set(0.20)
	if r := e.query(q); len(r.Hits) != 1 || !hasHit(r, "doc", uid(car.ID)) {
		t.Fatalf("下限 0.20 应命中轿车保养手册：%v", hitRefs(r))
	}
	// 调下限不触发任何重新嵌入：向量库里的条目与块数不变
	if st := e.status(false); st.Entries != 3 {
		t.Fatalf("调下限不该改动向量库：%+v", st)
	}

	// 强制覆盖优先于设置
	forced := newCtlEnv(t, func(o *Options) { o.MinScore = 0.90 })
	fp := forced.project("alpha", "wf-a")
	forced.doc("wf-a", fp.ID, "轿车保养手册", longBody+"每五千公里要做一次轿车保养，更换机油和滤芯。")
	forced.enable([]string{"doc"}, fp.ID)
	forced.waitCovered()
	if got := forced.status(false).MinScore; got != 0.90 {
		t.Fatalf("强制覆盖应体现在状态里：%v", got)
	}
	if r := forced.query(q); len(r.Hits) != 0 {
		t.Fatalf("强制覆盖 0.90 下不该有命中：%v", hitRefs(r))
	}
	v := 0.20
	_, err := forced.emb.UpdateConfig(forced.ctx, embedding.Update{MinScore: &v})
	forced.must(err)
	if r := forced.query(q); len(r.Hits) != 0 {
		t.Fatalf("设置调低也压不过强制覆盖：%v", hitRefs(r))
	}
}

func TestQueryRespectsKindsAndScope(t *testing.T) {
	e := newCtlEnv(t)
	a := e.project("alpha", "wf-a")
	b := e.project("beta", "wf-b")
	docA := e.doc("wf-a", a.ID, "甲轿车手册", longBody+"轿车保养 mk-scope-a")
	docB := e.doc("wf-b", b.ID, "乙轿车手册", longBody+"轿车保养 mk-scope-b")
	taskA := e.task("wf-a", store.ProjectBoardKey(a.ID), "甲轿车任务", longBody+"轿车保养任务 mk-scope-ta")
	e.enable(nil, a.ID, b.ID)
	e.waitCovered()

	all := e.query("汽车维修")
	for _, want := range []struct{ kind, ref string }{{"doc", uid(docA.ID)}, {"doc", uid(docB.ID)}, {"task", uid(taskA.ID)}} {
		if !hasHit(all, want.kind, want.ref) {
			t.Fatalf("全库查询应命中 %s:%s：%v", want.kind, want.ref, hitRefs(all))
		}
	}
	inA := e.query("汽车维修", func(p *QueryParams) { p.ProjectID = a.ID })
	if hasHit(inA, "doc", uid(docB.ID)) || !hasHit(inA, "doc", uid(docA.ID)) || !hasHit(inA, "task", uid(taskA.ID)) {
		t.Fatalf("限定甲项目：%v", hitRefs(inA))
	}
	onlyTask := e.query("汽车维修", func(p *QueryParams) { p.Kinds = []string{"task"} })
	if len(onlyTask.Hits) != 1 || onlyTask.Hits[0].Kind != "task" {
		t.Fatalf("只查任务：%v", hitRefs(onlyTask))
	}
	inWf := e.query("汽车维修", func(p *QueryParams) { p.WorkflowID = "wf-b" })
	if hasHit(inWf, "doc", uid(docA.ID)) {
		t.Fatalf("限定工作流 wf-b 不该含甲的内容：%v", hitRefs(inWf))
	}
	// 允许的类型之外的请求类型：查不到，也不外发
	_, err := e.ctl.SetScope(e.ctx, &[]string{"doc"}, nil)
	e.must(err)
	e.waitCovered()
	e.fake.Reset()
	r := e.query("汽车维修 任务", func(p *QueryParams) { p.Kinds = []string{"task"} })
	if r.State != StateNoKinds || e.fake.Requests() != 0 {
		t.Fatalf("请求未允许的类型应回 no_kinds 且不外发：%s %d 外发内容：%q", r.State, e.fake.Requests(), e.fake.Inputs())
	}
	// 项目没开语义：不外发
	c := e.project("gamma", "wf-c")
	r = e.query("汽车维修", func(p *QueryParams) { p.ProjectID = c.ID })
	if r.State != StateProjectOff || e.fake.Requests() != 0 {
		t.Fatalf("没勾选的项目应回 project_off 且不外发：%s %d", r.State, e.fake.Requests())
	}
	if _, err := e.ctl.Query(e.ctx, QueryParams{Q: "汽车维修", ProjectID: a.ID, WorkflowID: "wf-a"}); err == nil {
		t.Fatal("project_id 与 workflow_id 同时给应报错")
	}
}

func TestQueryVerifiesLiveContent_V4(t *testing.T) {
	// 对账间隔拉得很长：后台不会替我们追上改动，命中的取舍只能靠查询时的回源校验
	e := newCtlEnv(t, func(o *Options) { o.ReconcileEvery = time.Hour })
	a := e.project("alpha", "wf-a")
	b := e.project("beta", "wf-b")
	edited := e.doc("wf-a", a.ID, "会被改写的文档", longBody+"轿车保养 mk-v4-edited")
	archived := e.doc("wf-a", a.ID, "会被归档的文档", longBody+"轿车保养 mk-v4-archived")
	deleted := e.doc("wf-a", a.ID, "会被删除的文档", longBody+"轿车保养 mk-v4-deleted")
	moved := e.doc("wf-a", a.ID, "会被移走的文档", longBody+"轿车保养 mk-v4-moved")
	stable := e.doc("wf-a", a.ID, "不变的文档", longBody+"轿车保养 mk-v4-stable")
	e.enable([]string{"doc"}, a.ID)
	e.waitCovered()

	res := e.query("汽车维修", func(p *QueryParams) { p.ProjectID = a.ID })
	if len(res.Hits) != 5 {
		t.Fatalf("改动之前应命中 5 篇：%v", hitRefs(res))
	}

	e.editDoc(edited.ID, longBody+"现在讲的是完全不同的话题：天气晴朗，适合出门散步。")
	e.must(e.db.Model(&model.ProjectDoc{}).Where("id = ?", archived.ID).Update("status", model.DocStatusArchived).Error)
	e.must(e.db.Delete(&model.ProjectDoc{}, deleted.ID).Error)
	e.must(e.db.Model(&model.ProjectDoc{}).Where("id = ?", moved.ID).Update("project_id", b.ID).Error)

	res = e.query("汽车维修", func(p *QueryParams) { p.ProjectID = a.ID })
	if len(res.Hits) != 1 || !hasHit(res, "doc", uid(stable.ID)) {
		t.Fatalf("改写 / 归档 / 删除 / 移走的文档必须在查询时被丢弃，只剩不变的：%v", hitRefs(res))
	}
	// 已改写的文档：向量过期（文本哈希对不上）——即使它的新内容碰巧还在范围内也不能返回旧向量的命中
	if hasHit(e.query("汽车维修"), "doc", uid(edited.ID)) {
		t.Fatal("文本已变的文档不该靠旧向量被命中")
	}
}

func TestQueryIndexStaysCurrentWhileLoaded(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "轿车保养手册", longBody+"轿车保养 mk-inc-1")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	if len(e.query("汽车维修").Hits) != 1 {
		t.Fatal("应命中 1 篇")
	}
	loaded, entries, _, _ := e.ctl.IndexLoaded()
	if !loaded || entries != 1 {
		t.Fatalf("索引应已载入：%v %d", loaded, entries)
	}
	// 索引载入之后新增内容：流水线落库的同时增量更新索引，不用重新加载
	d2 := e.doc("wf-a", p.ID, "第二本轿车维修笔记", longBody+"轿车保养 mk-inc-2")
	e.ctl.Rescan()
	waitFor(t, "新文档进入索引", 10*time.Second, func() bool {
		return hasHit(e.query("汽车维修"), "doc", uid(d2.ID))
	})
	if _, n, _, _ := e.ctl.IndexLoaded(); n != 2 {
		t.Fatalf("索引应增量变成 2 个条目：%d", n)
	}
	// 删除源行：对账把条目当孤儿清掉，索引同步移除
	e.must(e.db.Delete(&model.ProjectDoc{}, d2.ID).Error)
	e.ctl.Rescan()
	waitFor(t, "孤儿条目被移出索引", 10*time.Second, func() bool {
		_, n, _, _ := e.ctl.IndexLoaded()
		return n == 1
	})
}

func TestQueryRateLimitAndCache(t *testing.T) {
	e := newCtlEnv(t, func(o *Options) { o.QueriesPerMinute = 3 })
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "轿车保养手册", longBody+"轿车保养 mk-rl")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	e.fake.Reset()

	for i := 0; i < 5; i++ {
		if r := e.query("汽车维修"); r.State != StateOK {
			t.Fatalf("相同查询走缓存，不该被限流：%s", r.State)
		}
	}
	if n := e.fake.Requests(); n != 1 {
		t.Fatalf("相同查询只应外发 1 次（其余走缓存）：%d", n)
	}
	for i, q := range []string{"数据库备份", "登录鉴权"} {
		if r := e.query(q); r.State != StateOK {
			t.Fatalf("第 %d 个不同查询应通过：%s", i+2, r.State)
		}
	}
	reqs := e.fake.Requests()
	r := e.query("发布回滚")
	if r.State != StateThrottled || len(r.Hits) != 0 {
		t.Fatalf("超过每分钟次数应回 throttled：%s", r.State)
	}
	if e.fake.Requests() != reqs {
		t.Fatal("被限流的查询不该外发")
	}
	// 已缓存的查询不受限流影响
	if r := e.query("汽车维修"); r.State != StateOK {
		t.Fatalf("缓存命中不该被限流：%s", r.State)
	}
}

// 「查询向量外发」的每分钟上限可以在运行中改（#303 C：设置页的语义合计额度保存时调用），改了立即生效，状态里也显示新值。
func TestSetQueriesPerMinuteAppliesImmediately(t *testing.T) {
	e := newCtlEnv(t, func(o *Options) { o.QueriesPerMinute = 2 })
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "轿车保养手册", longBody+"轿车保养 mk-qpm")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	e.fake.Reset()

	if e.ctl.QueriesPerMinute() != 2 {
		t.Fatalf("初始上限应是 2：%d", e.ctl.QueriesPerMinute())
	}
	for i, q := range []string{"数据库备份", "登录鉴权"} {
		if r := e.query(q); r.State != StateOK {
			t.Fatalf("第 %d 个不同查询应通过：%s", i+1, r.State)
		}
	}
	if r := e.query("发布回滚"); r.State != StateThrottled {
		t.Fatalf("超过 2 次应被限流：%s", r.State)
	}

	e.ctl.SetQueriesPerMinute(5) // 调大：马上多出 3 个名额
	if e.ctl.QueriesPerMinute() != 5 {
		t.Fatalf("上限应变成 5：%d", e.ctl.QueriesPerMinute())
	}
	for i, q := range []string{"发布回滚", "任务看板", "审计日志"} {
		if r := e.query(q); r.State != StateOK {
			t.Fatalf("调大后第 %d 个新查询应马上通过：%s", i+1, r.State)
		}
	}
	if r := e.query("会话归档"); r.State != StateThrottled {
		t.Fatalf("用满 5 次后应被限流：%s", r.State)
	}
	if st, err := e.ctl.Status(context.Background(), false); err != nil || st.QueriesPerMinute != 5 {
		t.Fatalf("状态里的查询上限应是新值 5：%+v %v", st, err)
	}

	e.ctl.SetQueriesPerMinute(1) // 调小：不会让已经用掉的名额回来
	if r := e.query("会话归档"); r.State != StateThrottled {
		t.Fatalf("调小后仍应被限流：%s", r.State)
	}
}

// V7：查询向量是外发期间才算出来的——这期间改了模型 / 维度，旧向量就已经停用，不能再拿它去和（旧签名的）索引比出结果。
func TestV7QueryVectorComputedAcrossASignatureChangeIsDiscarded(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 3; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("mk-qsig-%d 轿车保养", i))
	}
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	if res := e.query("汽车维修"); res.State != StateOK || len(res.Hits) == 0 {
		t.Fatalf("前置：改签名之前查询应正常：%s %v", res.State, res.Hits)
	}

	e.fake.SetDelay(300 * time.Millisecond)
	reqs := e.fake.Requests()
	done := make(chan *QueryResult, 1)
	go func() {
		res, err := e.ctl.Query(e.ctx, QueryParams{Q: "汽车保养", Limit: 10}) // 换个说法，避开查询向量缓存
		if err != nil {
			res = &QueryResult{State: "error", Reason: err.Error()}
		}
		done <- res
	}()
	waitFor(t, "查询向量的请求已在路上", 10*time.Second, func() bool { return e.fake.Requests() > reqs })
	if _, err := e.emb.UpdateConfig(e.ctx, embedding.Update{Dimensions: ptr(32)}); err != nil { // 请求还没返回时改维度
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if res.State == StateOK || len(res.Hits) != 0 {
			t.Fatalf("跨签名算出的查询向量应被丢弃（回 degraded）：%s %v", res.State, hitRefs(res))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("查询没有返回")
	}
}

func TestQueryDegradesOnProviderFailure(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "轿车保养手册", longBody+"轿车保养 mk-deg")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()

	e.fake.FailWith(503, -1)
	r := e.query("汽车维修")
	if r.State != StateDegraded || r.Reason == "" || len(r.Hits) != 0 {
		t.Fatalf("服务不可用时应降级并给出原因：%s %q", r.State, r.Reason)
	}
	if strings.Contains(r.Reason, testKey) {
		t.Fatal("降级原因里不该含密钥")
	}
	e.fake.FailWith(0, 0)
	if r := e.query("汽车维修"); r.State != StateOK || len(r.Hits) != 1 {
		t.Fatalf("服务恢复后应正常：%s", r.State)
	}
	// 查询太短
	if r := e.query("车"); r.State != StateDegraded {
		t.Fatalf("太短的查询应拒绝：%s", r.State)
	}
}

func TestQueryChatHitPointsAtTheMatchedMessage(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	e.group("g-a", "项目群", uid(p.ID))
	for i := 1; i <= 30; i++ {
		e.chat("g-a", "wf-a", fmt.Sprintf("第 %d 条：%s", i, filler(i, 24)))
	}
	e.chat("g-a", "wf-a", "关于轿车保养的结论：每五千公里保养一次，记得检查机油和刹车片。")
	for i := 32; i <= 40; i++ {
		e.chat("g-a", "wf-a", fmt.Sprintf("第 %d 条：%s", i, filler(i, 24)))
	}
	e.enable([]string{"chat"}, p.ID)
	e.waitCovered()
	res := e.query("汽车维修")
	if len(res.Hits) != 1 {
		t.Fatalf("应命中一段群消息：%v", hitRefs(res))
	}
	h := res.Hits[0]
	if h.Kind != "chat" || h.Ref != "g-a/0" || h.ConversationID != "g-a" || h.Title != "项目群" {
		t.Fatalf("群消息命中的字段不对：%+v", h)
	}
	if !strings.Contains(h.Snippet, "轿车保养") || h.Seq < 1 || h.Seq > 40 {
		t.Fatalf("片段与消息序号不对：%+v", h)
	}
}

func TestIndexIdleReleaseAndReload(t *testing.T) {
	e := newCtlEnv(t, func(o *Options) { o.IdleRelease = 150 * time.Millisecond })
	p := e.project("alpha", "wf-a")
	e.doc("wf-a", p.ID, "轿车保养手册", longBody+"轿车保养 mk-idle")
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	e.query("汽车维修")
	if loaded, _, _, _ := e.ctl.IndexLoaded(); !loaded {
		t.Fatal("查询之后应已载入索引")
	}
	waitFor(t, "空闲之后索引被释放", 5*time.Second, func() bool {
		loaded, _, _, _ := e.ctl.IndexLoaded()
		return !loaded
	})
	if r := e.query("汽车维修"); len(r.Hits) != 1 {
		t.Fatalf("释放之后再查询应重新加载并命中：%v", hitRefs(r))
	}
	if loaded, _, _, _ := e.ctl.IndexLoaded(); !loaded {
		t.Fatal("再次查询后应重新载入索引")
	}
}

func TestIndexIsNotLoadedWhenOverTheChunkCap(t *testing.T) {
	e := newCtlEnv(t)
	p := e.project("alpha", "wf-a")
	for i := 0; i < 4; i++ {
		e.doc("wf-a", p.ID, fmt.Sprintf("文档%d", i), longBody+fmt.Sprintf("轿车保养 mk-cap-%d", i))
	}
	e.enable([]string{"doc"}, p.ID)
	e.waitCovered()
	// 另起一个上限很低的控制器接同一个库（比如换了配置重启之后）：块数超过上限，不加载索引
	c2 := NewController(Options{Store: e.st, Embed: e.emb, MaxChunks: 2, QueriesPerMinute: 1_000_000, Logf: func(string, ...any) {}})
	defer c2.Close()
	r, err := c2.Query(e.ctx, QueryParams{Q: "汽车维修"})
	e.must(err)
	if r.State != StateFull || len(r.Hits) != 0 {
		t.Fatalf("块数超过上限时不该加载索引：%s", r.State)
	}
	if loaded, _, _, _ := c2.IndexLoaded(); loaded {
		t.Fatal("超过上限时不该有内存索引")
	}
}

func TestEmptyStoreReportsEmpty(t *testing.T) {
	e := newCtlEnv(t, func(o *Options) { o.ReconcileEvery = time.Hour })
	p := e.project("alpha", "wf-a")
	e.enable([]string{"doc"}, p.ID) // 项目里没有任何文档
	time.Sleep(100 * time.Millisecond)
	if r := e.query("汽车维修"); r.State != StateEmpty || e.fake.Requests() != 0 {
		t.Fatalf("没有向量时应回 empty 且不外发：%s %d", r.State, e.fake.Requests())
	}
}

func TestConcurrentQueriesEditsAndScopeChanges(t *testing.T) {
	e := newCtlEnv(t, func(o *Options) { o.BatchPause = time.Millisecond })
	a := e.project("alpha", "wf-a")
	b := e.project("beta", "wf-b")
	var docs []model.ProjectDoc
	for i := 0; i < 12; i++ {
		docs = append(docs, e.doc("wf-a", a.ID, fmt.Sprintf("甲文档%d", i), longBody+fmt.Sprintf("轿车保养 mk-race-a-%d", i)))
		e.doc("wf-b", b.ID, fmt.Sprintf("乙文档%d", i), longBody+fmt.Sprintf("数据库备份 mk-race-b-%d", i))
	}
	e.enable([]string{"doc"}, a.ID, b.ID)
	e.waitCovered()

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			qs := []string{"汽车维修", "数据库备份", "猫咪"}
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := e.ctl.Query(e.ctx, QueryParams{Q: qs[(g+i)%len(qs)], Limit: 5}); err != nil {
					t.Errorf("Query: %v", err)
					return
				}
				if _, err := e.ctl.Status(e.ctx, false); err != nil {
					t.Errorf("Status: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			e.editDoc(docs[i%len(docs)].ID, longBody+fmt.Sprintf("轿车保养 第 %d 次改写 mk-race-edit-%d", i, i))
			e.ctl.Rescan()
			time.Sleep(15 * time.Millisecond)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 6; i++ {
			ids := []uint{a.ID}
			if i%2 == 0 {
				ids = []uint{a.ID, b.ID}
			}
			if _, err := e.ctl.SetScope(e.ctx, nil, &ids); err != nil {
				t.Errorf("SetScope: %v", err)
				return
			}
			time.Sleep(40 * time.Millisecond)
		}
	}()
	time.Sleep(900 * time.Millisecond)
	close(stop)
	wg.Wait()

	// 收尾：范围固定为 a，所有改写最终被追平；库里没有乙的残留
	_, err := e.ctl.SetScope(e.ctx, nil, &[]uint{a.ID})
	e.must(err)
	e.waitCovered()
	for kind, m := range e.entries() {
		for ref, en := range m {
			if en.ProjectID == b.ID {
				t.Fatalf("并发之后出现了乙项目的残留：%s/%s", kind, ref)
			}
		}
	}
}
