package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 瘦身分支消息流（#365 S5）：消息正文截到 BranchFeedTextSlimRunes 个字，事件行与短消息不动；全文按编号取，且只认本会话的消息流里有的行。

func TestBranchFeedItemSlim(t *testing.T) {
	long := strings.Repeat("汉", 500)
	exact := strings.Repeat("字", BranchFeedTextSlimRunes)
	over := strings.Repeat("字", BranchFeedTextSlimRunes+1)

	t.Run("超长的消息：只留前 200 个字并补省略号，记下全文字数", func(t *testing.T) {
		it := BranchFeedItem{Kind: "message", Text: long}
		it.Slim()
		if got := []rune(it.Text); len(got) != BranchFeedTextSlimRunes+1 || string(got[:BranchFeedTextSlimRunes]) != strings.Repeat("汉", BranchFeedTextSlimRunes) || got[BranchFeedTextSlimRunes] != '…' {
			t.Fatalf("应是前 %d 个字 + 省略号: %q", BranchFeedTextSlimRunes, it.Text)
		}
		if !it.Truncated || it.TextRunes != 500 {
			t.Fatalf("应标记截断并记下全文字数 500: %+v", it)
		}
	})

	t.Run("恰好 200 个字不截；多一个字就截", func(t *testing.T) {
		a := BranchFeedItem{Kind: "message", Text: exact}
		a.Slim()
		if a.Truncated || a.Text != exact || a.TextRunes != 0 {
			t.Fatalf("恰好 200 个字不该动: %+v", a)
		}
		b := BranchFeedItem{Kind: "message", Text: over}
		b.Slim()
		if !b.Truncated || b.TextRunes != BranchFeedTextSlimRunes+1 || b.Text != exact+"…" {
			t.Fatalf("201 个字应截成 200 + 省略号: %+v", b)
		}
	})

	t.Run("按字数而不是字节数；不会把一个字切成两半", func(t *testing.T) {
		emoji := strings.Repeat("😀", 300) // 每个 4 字节
		it := BranchFeedItem{Kind: "message", Text: emoji}
		it.Slim()
		if !utf8.ValidString(it.Text) || utf8.RuneCountInString(it.Text) != BranchFeedTextSlimRunes+1 || it.TextRunes != 300 {
			t.Fatalf("多字节字符应按字数截且保持合法 UTF-8: runes=%d valid=%v meta=%d", utf8.RuneCountInString(it.Text), utf8.ValidString(it.Text), it.TextRunes)
		}
		// 150 个字、但字节数远超 200：不该被当成超长
		short := BranchFeedItem{Kind: "message", Text: strings.Repeat("汉", 150)}
		short.Slim()
		if short.Truncated || utf8.RuneCountInString(short.Text) != 150 {
			t.Fatalf("150 个字（450 字节）不是超长: %+v", short.Truncated)
		}
	})

	t.Run("事件行不动：它的 Text 是一句话说明", func(t *testing.T) {
		ev := BranchFeedItem{Kind: "event", Event: "params_changed", Text: long}
		ev.Slim()
		if ev.Truncated || ev.Text != long || ev.TextRunes != 0 {
			t.Fatalf("事件行的说明不该被截: %+v", ev)
		}
	})

	t.Run("幂等：再瘦身一次不变，全文字数不被冲掉", func(t *testing.T) {
		it := BranchFeedItem{Kind: "message", Text: long}
		it.Slim()
		once := it
		it.Slim()
		if it != once || it.TextRunes != 500 {
			t.Fatalf("两次应与一次相同: %+v vs %+v", it, once)
		}
	})

	t.Run("空正文不动", func(t *testing.T) {
		it := BranchFeedItem{Kind: "message"}
		it.Slim()
		if it.Truncated || it.Text != "" {
			t.Fatalf("%+v", it)
		}
	})
}

func TestBranchFeedMessageAccess(t *testing.T) {
	st := newBranchStore(t)
	ctx := context.Background()
	mkWF(t, st, "wf-main", "主会话")
	mkWF(t, st, "wf-b1", "分支一")
	mkWF(t, st, "wf-main2", "另一个主会话")
	mkWF(t, st, "wf-b2", "另一个分支")
	mkWF(t, st, "wf-lonely", "孤立")
	mustLink(t, st, "wf-main", "wf-b1", model.BranchCreatedByHuman)
	mustLink(t, st, "wf-main2", "wf-b2", model.BranchCreatedByHuman)

	down := strings.Repeat("主", 300) + "（主会话说的）"
	up := strings.Repeat("分", 260) + "（分支说的）"
	other := "别的会话的话"
	sayDown, err := st.BranchSay(ctx, BranchSayInput{From: "wf-main", To: "wf-b1", Text: down})
	if err != nil {
		t.Fatal(err)
	}
	sayUp, err := st.BranchSay(ctx, BranchSayInput{From: "wf-b1", Text: up})
	if err != nil {
		t.Fatal(err)
	}
	sayOther, err := st.BranchSay(ctx, BranchSayInput{From: "wf-main2", To: "wf-b2", Text: other})
	if err != nil {
		t.Fatal(err)
	}
	downID, upID, otherID := sayDown.Row.ID, sayUp.Row.ID, sayOther.Row.ID

	mustText := func(wf string, id uint, want string) {
		t.Helper()
		got, err := st.BranchFeedMessage(ctx, wf, id)
		if err != nil || got == nil || got.ID != id || got.Text != want {
			t.Fatalf("%s 取消息 %d 应拿到全文: got=%+v err=%v", wf, id, got, err)
		}
	}
	mustMiss := func(wf string, id uint, why string) {
		t.Helper()
		got, err := st.BranchFeedMessage(ctx, wf, id)
		var ae *AppError
		if got != nil || !errors.As(err, &ae) || ae.Kind != ErrNotFound {
			t.Fatalf("%s：%s 应按「不存在」处理: got=%+v err=%v", wf, why, got, err)
		}
	}

	// 双方都看得到这两条（一条是发给分支的、一条是分支发出的）
	mustText("wf-b1", downID, down)
	mustText("wf-main", downID, down)
	mustText("wf-b1", upID, up)
	mustText("wf-main", upID, up)
	mustText("wf-b2", otherID, other)

	// 不属于本会话的消息流：取不到，也不泄露存在与否
	mustMiss("wf-b2", downID, "别的分支取不到这条")
	mustMiss("wf-main2", downID, "别的主会话取不到这条")
	mustMiss("wf-lonely", upID, "没有关系的会话取不到")
	mustMiss("wf-b1", otherID, "别的会话对里的消息")
	mustMiss("", downID, "空工作流编号")
	mustMiss("wf-b1", 0, "编号 0")
	mustMiss("wf-b1", 999999, "不存在的编号")

	// 撤销过的行、路由给主会话的请示行：都不是「消息」
	if err := st.DB().Model(&model.QueuedFeedback{}).Where("id = ?", upID).Update("status", "revoked").Error; err != nil {
		t.Fatal(err)
	}
	mustMiss("wf-b1", upID, "撤销过的消息")
	mustMiss("wf-main", upID, "撤销过的消息（对方视角）")
	if err := st.DB().Model(&model.QueuedFeedback{}).Where("id = ?", downID).Update("origin_ref", "c:Q7").Error; err != nil {
		t.Fatal(err)
	}
	mustMiss("wf-b1", downID, "路由给主会话的请示行")
	// 收件箱里别的种类的行（用户的追加、请示答复等）与分支消息无关：就算编号和工作流都对，也取不到
	if err := st.DB().Model(&model.QueuedFeedback{}).Where("id = ?", otherID).Update("kind", "append").Error; err != nil {
		t.Fatal(err)
	}
	mustMiss("wf-b2", otherID, "不是分支消息的收件箱行")
}

// 瘦身的消息流与完整消息流逐条对应：只有正文被截，其余字段与顺序不变；取全文拿到的正是被截掉之前的内容。
func TestBranchFeedSlimMatchesFullFeed(t *testing.T) {
	st := newBranchStore(t)
	ctx := context.Background()
	mkWF(t, st, "wf-main", "主会话")
	mkWF(t, st, "wf-b1", "分支一")
	mustLink(t, st, "wf-main", "wf-b1", model.BranchCreatedByHuman)
	long := strings.Repeat("长", 700)
	if _, err := st.BranchSay(ctx, BranchSayInput{From: "wf-main", To: "wf-b1", Text: long}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.BranchSay(ctx, BranchSayInput{From: "wf-b1", Text: "短话"}); err != nil {
		t.Fatal(err)
	}
	full, err := st.BranchFeed(ctx, "wf-b1", 0)
	if err != nil {
		t.Fatal(err)
	}
	slim, err := st.BranchFeed(ctx, "wf-b1", 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range slim.Items {
		slim.Items[i].Slim()
	}
	if len(full.Items) != len(slim.Items) || len(full.Items) < 3 {
		t.Fatalf("条数应一致且至少有 事件 + 两条消息: %d / %d", len(full.Items), len(slim.Items))
	}
	var cut int
	for i := range full.Items {
		f, s := full.Items[i], slim.Items[i]
		if s.Truncated {
			cut++
			if s.TextRunes != utf8.RuneCountInString(f.Text) || !strings.HasPrefix(f.Text, strings.TrimSuffix(s.Text, "…")) {
				t.Fatalf("第 %d 条：截断后应是全文的前缀，TextRunes 是全文字数: %d vs %d", i, s.TextRunes, utf8.RuneCountInString(f.Text))
			}
			s.Text, s.Truncated, s.TextRunes = f.Text, false, 0
		}
		if s != f {
			t.Fatalf("第 %d 条：除正文与截断标记外应与完整流一致:\n完整: %+v\n瘦身: %+v", i, f, s)
		}
	}
	if cut != 1 {
		t.Fatalf("只有那条 700 字的话该被截，实际截了 %d 条", cut)
	}
}
