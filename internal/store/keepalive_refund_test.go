package store

import (
	"context"
	"testing"
)

// RefundKeepaliveFeedbackSession 是 KeepaliveFeedbackSession 的精确逆运算（#307：热更新排空叫醒一轮等待，这一轮不算空等）。

func newRefundSession(t *testing.T, st *Store, wf string) string {
	t.Helper()
	sess, err := st.CreateFeedbackSession(context.Background(), CreateSessionInput{
		WorkflowID:       wf,
		ProjectDirectory: "/test",
		Title:            "refund",
		Summary:          "refund test",
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return sess.ID
}

func TestRefundKeepalive_IsTheExactInverse(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	id := newRefundSession(t, st, "wf-refund-inverse")
	base, _ := st.GetFeedbackSession(ctx, id)

	if _, err := st.KeepaliveFeedbackSession(ctx, id, 120); err != nil {
		t.Fatal(err)
	}
	if _, err := st.KeepaliveFeedbackSession(ctx, id, 120); err != nil {
		t.Fatal(err)
	}
	mid, _ := st.GetFeedbackSession(ctx, id)
	if mid.NoFeedbackChecks != base.NoFeedbackChecks+2 || mid.TimeoutSeconds != base.TimeoutSeconds+240 {
		t.Fatalf("两次 keepalive 之后应是 +2 次 / +240 秒，实际 checks %d→%d timeout %d→%d", base.NoFeedbackChecks, mid.NoFeedbackChecks, base.TimeoutSeconds, mid.TimeoutSeconds)
	}

	if err := st.RefundKeepaliveFeedbackSession(ctx, id, 120); err != nil {
		t.Fatal(err)
	}
	one, _ := st.GetFeedbackSession(ctx, id)
	if one.NoFeedbackChecks != base.NoFeedbackChecks+1 || one.TimeoutSeconds != base.TimeoutSeconds+120 {
		t.Fatalf("退一次之后应是 +1 次 / +120 秒，实际 checks %d timeout %d", one.NoFeedbackChecks-base.NoFeedbackChecks, one.TimeoutSeconds-base.TimeoutSeconds)
	}
	if err := st.RefundKeepaliveFeedbackSession(ctx, id, 120); err != nil {
		t.Fatal(err)
	}
	zero, _ := st.GetFeedbackSession(ctx, id)
	if zero.NoFeedbackChecks != base.NoFeedbackChecks || zero.TimeoutSeconds != base.TimeoutSeconds {
		t.Fatalf("退两次应回到起点，实际 checks %d→%d timeout %d→%d", base.NoFeedbackChecks, zero.NoFeedbackChecks, base.TimeoutSeconds, zero.TimeoutSeconds)
	}
	if zero.Summary != base.Summary || zero.Title != base.Title || zero.Status != "pending" {
		t.Fatalf("其它内容不该被改动：%+v", zero)
	}
}

func TestRefundKeepalive_NeverGoesBelowZero(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	id := newRefundSession(t, st, "wf-refund-floor")
	for i := 0; i < 3; i++ {
		if err := st.RefundKeepaliveFeedbackSession(ctx, id, 100000); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := st.GetFeedbackSession(ctx, id)
	if got.NoFeedbackChecks != 0 || got.TimeoutSeconds != 0 {
		t.Fatalf("次数与时长都不该是负数，实际 checks=%d timeout=%d", got.NoFeedbackChecks, got.TimeoutSeconds)
	}
}

// 已经有人回复（completed）或不存在的会话：什么都不做，也不报错。
func TestRefundKeepalive_OnlyTouchesPendingSessions(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	id := newRefundSession(t, st, "wf-refund-done")
	if _, err := st.KeepaliveFeedbackSession(ctx, id, 60); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SubmitFeedback(ctx, SubmitFeedbackInput{SessionID: id, ResponseText: "好"}); err != nil {
		t.Fatal(err)
	}
	before, _ := st.GetFeedbackSession(ctx, id)
	if err := st.RefundKeepaliveFeedbackSession(ctx, id, 60); err != nil {
		t.Fatal(err)
	}
	after, _ := st.GetFeedbackSession(ctx, id)
	if after.NoFeedbackChecks != before.NoFeedbackChecks || after.TimeoutSeconds != before.TimeoutSeconds || after.ResponseText != "好" {
		t.Fatalf("已完成的会话不该被改动：checks %d→%d timeout %d→%d", before.NoFeedbackChecks, after.NoFeedbackChecks, before.TimeoutSeconds, after.TimeoutSeconds)
	}
	if err := st.RefundKeepaliveFeedbackSession(ctx, "sess-does-not-exist", 60); err != nil {
		t.Fatalf("不存在的会话不该报错：%v", err)
	}
}

// 时长缺省与 KeepaliveFeedbackSession 一致（<=0 按 300 秒）。
func TestRefundKeepalive_DefaultExtendMatchesKeepalive(t *testing.T) {
	st := setupTestStore(t)
	ctx := context.Background()
	id := newRefundSession(t, st, "wf-refund-default")
	base, _ := st.GetFeedbackSession(ctx, id)
	if _, err := st.KeepaliveFeedbackSession(ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	if err := st.RefundKeepaliveFeedbackSession(ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetFeedbackSession(ctx, id)
	if got.NoFeedbackChecks != base.NoFeedbackChecks || got.TimeoutSeconds != base.TimeoutSeconds {
		t.Fatalf("缺省时长应对得上：checks %d→%d timeout %d→%d", base.NoFeedbackChecks, got.NoFeedbackChecks, base.TimeoutSeconds, got.TimeoutSeconds)
	}
}
