package mcp

import (
	"strconv"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// search 工具限流器（#274）：滑动窗口、被挡回不占额度、令牌之间互不影响、语义的全局窗口、内存有界。

type limClock struct{ now time.Time }

func (c *limClock) Now() time.Time          { return c.now }
func (c *limClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func newTestLimiter() (*searchLimiter, *limClock) {
	c := &limClock{now: time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)}
	l := newSearchLimiter()
	l.now = c.Now
	return l, c
}

func TestSearchLimiterKeywordWindowAndPerTokenIsolation(t *testing.T) {
	l, clk := newTestLimiter()
	for i := 0; i < searchKeywordPerMinute; i++ {
		if ok, _, _ := l.take(limitKeyword, "cred:1"); !ok {
			t.Fatalf("第 %d 次应放行", i+1)
		}
		clk.Advance(100 * time.Millisecond) // 60 次花 6 秒
	}
	ok, which, wait := l.take(limitKeyword, "cred:1")
	if ok || which != throttleToken {
		t.Fatalf("第 61 次应被令牌窗口挡回: ok=%v which=%q", ok, which)
	}
	// 最早的一次是 6 秒前：还要等约 54 秒
	if wait < 50*time.Second || wait > 55*time.Second {
		t.Fatalf("重试等待应约 54 秒，得到 %v", wait)
	}
	// 另一个令牌不受影响
	if ok, _, _ := l.take(limitKeyword, "cred:2"); !ok {
		t.Fatalf("别的令牌不该被挡")
	}
	// 窗口滑动：过了 54 秒最早的一次出窗，恰好放行一次，再来一次又被挡
	clk.Advance(wait)
	if ok, _, _ := l.take(limitKeyword, "cred:1"); !ok {
		t.Fatalf("最早的一次出窗后应放行")
	}
	if ok, _, _ := l.take(limitKeyword, "cred:1"); ok {
		t.Fatalf("窗口里又满了，应继续挡")
	}
	// 整整一分钟没动静：全部恢复
	clk.Advance(61 * time.Second)
	for i := 0; i < searchKeywordPerMinute; i++ {
		if ok, _, _ := l.take(limitKeyword, "cred:1"); !ok {
			t.Fatalf("恢复后第 %d 次应放行", i+1)
		}
	}
}

// 额度可以在运行中换（#303 C）：调大立刻多出名额，调小后窗口里已有的调用照算，非法值（< 1）被忽略。
func TestSearchLimiterSetLimits(t *testing.T) {
	l, _ := newTestLimiter()
	for i := 0; i < 6; i++ {
		if ok, _, _ := l.take(limitKeyword, "k"); !ok {
			t.Fatalf("默认额度下第 %d 次应放行", i+1)
		}
	}
	l.setLimits(store.AgentSearchQuota{KeywordPerMinute: 6, SemanticPerMinute: 2, SemanticGlobalPerMinute: 3})
	if ok, which, _ := l.take(limitKeyword, "k"); ok || which != throttleToken {
		t.Fatalf("额度调到 6 后窗口里已有 6 次，应被挡: ok=%v which=%q", ok, which)
	}
	l.setLimits(store.AgentSearchQuota{KeywordPerMinute: 7, SemanticPerMinute: 2, SemanticGlobalPerMinute: 3})
	if ok, _, _ := l.take(limitKeyword, "k"); !ok {
		t.Fatalf("调大到 7 应立刻多出一次名额")
	}
	if ok, _, _ := l.take(limitKeyword, "k"); ok {
		t.Fatalf("7 次用满后应被挡")
	}

	// 小于 1 的值不可能来自设置，忽略（不能把限流变成全拒）
	l.setLimits(store.AgentSearchQuota{KeywordPerMinute: 0, SemanticPerMinute: -1, SemanticGlobalPerMinute: 0})
	if l.keywordMax != 7 || l.semanticMax != 2 || l.glMax != 3 {
		t.Fatalf("非法值应被忽略：%d %d %d", l.keywordMax, l.semanticMax, l.glMax)
	}

	// 语义：每令牌 2、合计 3
	for _, c := range []struct {
		key    string
		ok     bool
		which  string
		reason string
	}{
		{"c1", true, "", "c1 第 1 次"},
		{"c1", true, "", "c1 第 2 次"},
		{"c1", false, throttleToken, "c1 第 3 次被令牌窗口挡"},
		{"c2", true, "", "c2 第 1 次（合计第 3 次）"},
		{"c2", false, throttleGlobal, "c2 第 2 次被合计窗口挡"},
	} {
		ok, which, _ := l.take(limitSemantic, c.key)
		if ok != c.ok || which != c.which {
			t.Fatalf("%s：ok=%v which=%q，期望 ok=%v which=%q", c.reason, ok, which, c.ok, c.which)
		}
	}
}

func TestSearchLimiterBlockedCallsDoNotConsumeQuota(t *testing.T) {
	l, clk := newTestLimiter()
	for i := 0; i < searchKeywordPerMinute; i++ {
		l.take(limitKeyword, "k")
	}
	// 在窗口内疯狂重试：被挡回的调用不能把窗口越推越远
	for i := 0; i < 500; i++ {
		clk.Advance(10 * time.Millisecond)
		if ok, _, _ := l.take(limitKeyword, "k"); ok {
			t.Fatalf("窗口未过，不该放行")
		}
	}
	if got := len(l.keyword["k"]); got != searchKeywordPerMinute {
		t.Fatalf("窗口里应只有 %d 个时间戳，得到 %d（被挡回的调用不该入账）", searchKeywordPerMinute, got)
	}
	clk.Advance(searchLimiterWindow)
	if ok, _, _ := l.take(limitKeyword, "k"); !ok {
		t.Fatalf("一分钟后第一批全部出窗，应放行")
	}
}

func TestSearchLimiterSemanticTokenAndGlobalWindows(t *testing.T) {
	l, clk := newTestLimiter()
	// 单个令牌：每分钟 6 次
	for i := 0; i < searchSemanticPerMinute; i++ {
		if ok, _, _ := l.take(limitSemantic, "cred:1"); !ok {
			t.Fatalf("语义第 %d 次应放行", i+1)
		}
	}
	ok, which, _ := l.take(limitSemantic, "cred:1")
	if ok || which != throttleToken {
		t.Fatalf("语义第 7 次应被令牌窗口挡回: %v %q", ok, which)
	}
	// 被令牌窗口挡回的调用不占全局额度
	if len(l.global) != searchSemanticPerMinute {
		t.Fatalf("全局窗口应只有 %d 条，得到 %d", searchSemanticPerMinute, len(l.global))
	}
	// 全文与语义互不占额度
	if ok, _, _ := l.take(limitKeyword, "cred:1"); !ok {
		t.Fatalf("语义用满不该影响全文")
	}

	// 全局：30 次。已经有 6 次，再用 4 个令牌各 6 次 = 30，下一个令牌即使自己没用过也被全局挡回
	for tok := 2; tok <= 5; tok++ {
		for i := 0; i < searchSemanticPerMinute; i++ {
			if ok, _, _ := l.take(limitSemantic, "cred:"+strconv.Itoa(tok)); !ok {
				t.Fatalf("令牌 %d 第 %d 次应放行", tok, i+1)
			}
		}
	}
	ok, which, wait := l.take(limitSemantic, "cred:99")
	if ok || which != throttleGlobal || wait <= 0 {
		t.Fatalf("全局窗口满了应挡回新令牌: ok=%v which=%q wait=%v", ok, which, wait)
	}
	if _, present := l.semantic["cred:99"]; present {
		t.Fatalf("被全局窗口挡回的令牌不该占令牌窗口")
	}
	// 窗口滑过之后恢复
	clk.Advance(searchLimiterWindow + time.Second)
	if ok, _, _ := l.take(limitSemantic, "cred:99"); !ok {
		t.Fatalf("一分钟后应恢复")
	}
}

func TestSearchLimiterBothFullReportsLongerWait(t *testing.T) {
	l, clk := newTestLimiter()
	// 0 秒：4 个令牌各用 6 次（全局 24 条，最早在 0 秒）
	for tok := 0; tok < 4; tok++ {
		for i := 0; i < searchSemanticPerMinute; i++ {
			l.take(limitSemantic, "t"+strconv.Itoa(tok))
		}
	}
	// 20 秒：令牌 a 用 6 次（全局到 30 条满；a 的令牌窗口也满，最早在 20 秒）
	clk.Advance(20 * time.Second)
	for i := 0; i < searchSemanticPerMinute; i++ {
		if ok, _, _ := l.take(limitSemantic, "a"); !ok {
			t.Fatalf("a 第 %d 次应放行", i+1)
		}
	}
	ok, which, wait := l.take(limitSemantic, "a")
	if ok {
		t.Fatalf("令牌与全局都满，应挡回")
	}
	// 全局最早的在 0 秒（还要 40 秒），a 自己最早的在 20 秒（还要 60 秒）：两层都满时回报较长的等待，别让智能体 40 秒后白白再试一次
	if wait < 59*time.Second || wait > 61*time.Second || which != throttleToken {
		t.Fatalf("应报告较长的 60 秒（令牌层），得到 %v which=%q", wait, which)
	}
}

func TestSearchLimiterSweepAndKeyBound(t *testing.T) {
	l, clk := newTestLimiter()
	for i := 0; i < 50; i++ {
		l.take(limitKeyword, "k"+strconv.Itoa(i))
		l.take(limitSemantic, "k"+strconv.Itoa(i))
	}
	clk.Advance(2 * searchLimiterWindow)
	l.take(limitKeyword, "fresh") // 触发清理
	if len(l.keyword) != 1 || len(l.semantic) != 0 {
		t.Fatalf("两个窗口没动静的键应被清掉: keyword=%d semantic=%d", len(l.keyword), len(l.semantic))
	}

	// 键的总数有上限：超出后共用一个溢出键，内存不会随着令牌数无限增长
	l2, _ := newTestLimiter()
	for i := 0; i < searchLimiterMaxKeys+500; i++ {
		l2.take(limitKeyword, "c"+strconv.Itoa(i))
	}
	if len(l2.keyword) > searchLimiterMaxKeys+1 {
		t.Fatalf("键数应有上限 %d，得到 %d", searchLimiterMaxKeys+1, len(l2.keyword))
	}
	if _, ok := l2.keyword[searchLimiterOverflowKey]; !ok {
		t.Fatalf("超出上限的令牌应落入溢出键")
	}
}

// 设置页、工具说明与文档里写的是「全文每个令牌每分钟 60 次」：上面几个测试用的是常量本身，常量被改了它们会跟着变；
// 这里用字面值钉住对外说的那个数字（语义的 6 / 30 已在 SemanticTokenAndGlobalWindows 里用字面值钉住）。
func TestSearchLimiterKeywordQuotaIsTheDocumentedSixtyPerMinute(t *testing.T) {
	l, _ := newTestLimiter()
	for i := 1; i <= 60; i++ {
		if ok, _, _ := l.take(limitKeyword, "k"); !ok {
			t.Fatalf("全文第 %d 次应放行（每个令牌每分钟 60 次）", i)
		}
	}
	if ok, which, _ := l.take(limitKeyword, "k"); ok || which != throttleToken {
		t.Fatalf("全文第 61 次应被令牌窗口挡回: ok=%v which=%q", ok, which)
	}
}

// 清扫一个窗口最多做一次：两次清扫之间，某个键里已经出窗的时间戳必须由 take 自己剔掉，不能等清扫。
// 时间线：T+0 第一次调用就清扫一次；T+59 把 a 的额度用完；T+60 距上次清扫满一个窗口，再清扫一次（a 的时间戳还在窗口里，保留）；
// T+119.5 距上次清扫只有 59.5 秒，不会清扫，而 a 的 60 个时间戳是 60.5 秒前的，已经出窗，应该放行。
func TestSearchLimiterTakePrunesExpiredTimestampsWithoutWaitingForSweep(t *testing.T) {
	l, clk := newTestLimiter()
	l.take(limitKeyword, "other")
	clk.Advance(59 * time.Second)
	for i := 1; i <= 60; i++ {
		if ok, _, _ := l.take(limitKeyword, "a"); !ok {
			t.Fatalf("a 的第 %d 次应放行", i)
		}
	}
	clk.Advance(time.Second)
	l.take(limitKeyword, "other")
	if got := len(l.keyword["a"]); got != 60 {
		t.Fatalf("T+60 的清扫不该动 a 的时间戳（还在窗口里）: %d", got)
	}
	clk.Advance(59*time.Second + 500*time.Millisecond)
	if ok, _, _ := l.take(limitKeyword, "a"); !ok {
		t.Fatalf("a 的时间戳已出窗，没有清扫也应放行（take 要自己剔掉出窗的）")
	}
	if got := len(l.keyword["a"]); got != 1 {
		t.Fatalf("放行后 a 的窗口里应只剩这一次: %d", got)
	}
}

func TestLimiterKeyForDoesNotContainTokenSecrets(t *testing.T) {
	if got := limiterKeyFor(nil); got != "anon" {
		t.Fatalf("nil 凭据: %q", got)
	}
	if got := limiterKeyFor(&CredentialContext{CredentialID: 7, TokenString: "super-secret-token-value", Source: "db_credential"}); got != "cred:7" {
		t.Fatalf("数据库凭据应按编号: %q", got)
	}
	if got := limiterKeyFor(&CredentialContext{Source: "env_token", TokenString: "another-secret-value"}); got != "src:env_token" {
		t.Fatalf("环境变量令牌应按来源: %q", got)
	}
	if got := limiterKeyFor(&CredentialContext{}); got != "anon" {
		t.Fatalf("什么都没有: %q", got)
	}
}
