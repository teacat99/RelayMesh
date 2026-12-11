package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// #382：撤回要幂等。网页上撤回的响应丢了（页面重连、15 秒超时），重发必须拿回同一份内容，而不是被「已经撤回」拒绝——
// 撤回的内容只存在于第一次的响应里时，响应一丢文字就再也找不回来。

func queueRichAppend(t *testing.T, st *Store, wf string) *model.QueuedFeedback {
	t.Helper()
	q, err := st.QueueWorkflowFeedback(context.Background(), QueueFeedbackInput{
		WorkflowID:   wf,
		ResponseText: "要找回的正文",
		UserMessages: []string{"快捷一", "快捷二"},
		Images:       []model.SessionImage{{Name: "shot.png", Format: "png", Hash: "h1", URL: "/img/1"}},
	})
	if err != nil {
		t.Fatalf("QueueWorkflowFeedback: %v", err)
	}
	return q
}

func TestRevokeQueuedFeedbackReplaysTheSameContentWhenRetried(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now()
	cases := []struct {
		name          string
		prepare       func(t *testing.T, st *Store, wf string)
		wantDelivered bool
		wantNotified  bool
	}{
		{"没读也没提醒过（静默撤回）", func(t *testing.T, st *Store, wf string) {}, false, false},
		{"被 hook 提醒过、还没读", func(t *testing.T, st *Store, wf string) {
			if p, err := st.InboxPeek(ctx, wf, true, t0); err != nil || !p.Remind {
				t.Fatalf("前置：hook 应已提醒: %+v %v", p, err)
			}
		}, false, true},
		{"被回执提示行带到过", func(t *testing.T, st *Store, wf string) {
			if wrote, err := st.MarkInboxReceiptHint(ctx, wf, t0); err != nil || !wrote {
				t.Fatalf("前置：提示行应已记账: %v %v", wrote, err)
			}
		}, false, true},
		{"智能体已读取全文", func(t *testing.T, st *Store, wf string) {
			if _, err := st.InboxRead(ctx, wf, InboxReadOptions{}, t0); err != nil {
				t.Fatalf("前置：读取收件箱: %v", err)
			}
		}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newInboxStore(t)
			wf := "wf-revoke-replay"
			q := queueRichAppend(t, st, wf)
			tc.prepare(t, st, wf)

			first, err := st.RevokeQueuedFeedback(ctx, q.ID)
			if err != nil {
				t.Fatalf("第一次撤回: %v", err)
			}
			if first.AlreadyRevoked {
				t.Fatalf("第一次撤回不是重放: %+v", first)
			}
			before := rowByID(t, st, q.ID)

			// 响应丢了，网页重发：拿回同一份内容，带重放标记
			again, err := st.RevokeQueuedFeedback(ctx, q.ID)
			if err != nil {
				t.Fatalf("重发撤回应当成功（幂等），却报错: %v", err)
			}
			if !again.AlreadyRevoked {
				t.Fatalf("重放要带 AlreadyRevoked: %+v", again)
			}
			if again.ResponseText != "要找回的正文" || !reflect.DeepEqual(again.UserMessages, []string{"快捷一", "快捷二"}) || len(again.Images) != 1 || again.Images[0].Hash != "h1" {
				t.Fatalf("重放要原样给出撤回的内容（正文 / 快捷标签 / 图片）: %+v", again)
			}
			if again.QueuedID != q.ID || again.WorkflowID != wf {
				t.Fatalf("重放要带回编号与工作流: %+v", again)
			}
			if again.Delivered != tc.wantDelivered || again.AgentNotified != tc.wantNotified {
				t.Fatalf("重放的 Delivered / AgentNotified 要与第一次一致（期望 %v / %v）: first=%+v again=%+v", tc.wantDelivered, tc.wantNotified, first, again)
			}
			if first.Delivered != again.Delivered || first.AgentNotified != again.AgentNotified {
				t.Fatalf("两次结果的告知口径不一致: first=%+v again=%+v", first, again)
			}

			// 重放什么都没改：状态、更新时间、撤回时间、告知记账都不动
			after := rowByID(t, st, q.ID)
			if after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) || after.State != before.State {
				t.Fatalf("重放不该改行: before=%+v after=%+v", before, after)
			}
			if (after.RetractedAt == nil) != (before.RetractedAt == nil) || (after.RetractedAt != nil && !after.RetractedAt.Equal(*before.RetractedAt)) {
				t.Fatalf("重放不该动撤回时间: before=%v after=%v", before.RetractedAt, after.RetractedAt)
			}
			if (after.RetractNoticedAt == nil) != (before.RetractNoticedAt == nil) {
				t.Fatalf("重放不该动「已告知撤回」的记账: before=%v after=%v", before.RetractNoticedAt, after.RetractNoticedAt)
			}

			// 连续重放多少次都一样
			for i := 0; i < 3; i++ {
				r, err := st.RevokeQueuedFeedback(ctx, q.ID)
				if err != nil || !r.AlreadyRevoked || r.ResponseText != "要找回的正文" {
					t.Fatalf("第 %d 次重放: %+v %v", i+3, r, err)
				}
			}
		})
	}
}

// 重放只是「把撤回的内容再给一遍」：智能体已经确认过的仍然不能撤回，不存在的仍然报找不到，
// 确认项答复 / 群聊提醒 / 分支消息这几类不属于网页上的撤回，即使行已是 revoked 也照旧报冲突（不给内容）。
func TestRevokeQueuedFeedbackReplayDoesNotWidenWhatCanBeRevoked(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now()
	st := newInboxStore(t)
	wf := "wf-revoke-replay-limits"

	acked := queueText(t, st, wf, "已确认的")
	if _, err := st.InboxRead(ctx, wf, InboxReadOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InboxAck(ctx, wf, []uint{acked.ID}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RevokeQueuedFeedback(ctx, acked.ID); err == nil {
		t.Fatal("已确认的不能撤回")
	}

	var ae *AppError
	if _, err := st.RevokeQueuedFeedback(ctx, 987654); !errors.As(err, &ae) || ae.Kind != ErrNotFound {
		t.Fatalf("不存在的编号应是 not_found: %v", err)
	}

	for _, kind := range []string{model.InboxKindAnswer, model.InboxKindChatMention, model.InboxKindBranch} {
		now := time.Now()
		row := model.QueuedFeedback{WorkflowID: wf, ResponseText: "不能在网页上撤回的：" + kind, Status: "revoked", Kind: kind, CreatedAt: now, UpdatedAt: now}
		if err := st.DB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		res, err := st.RevokeQueuedFeedback(ctx, row.ID)
		if err == nil {
			t.Fatalf("kind=%s 的已撤回行不该被重放: %+v", kind, res)
		}
		if !errors.As(err, &ae) || ae.Kind != ErrConflict || !strings.Contains(ae.Message, "cannot be revoked") {
			t.Fatalf("kind=%s 应照旧报状态冲突: %v", kind, err)
		}
	}
}

// 仍在排队、还没撤回的追加：这次才是真撤回，不带重放标记；三类不能撤回的 pending 行报各自的原因（顺序：先看状态、再看类别）。
func TestRevokeQueuedFeedbackFirstRevokeIsNotAReplayAndKindGuardsKeepTheirMessages(t *testing.T) {
	ctx := context.Background()
	st := newInboxStore(t)
	wf := "wf-revoke-first"
	q := queueRichAppend(t, st, wf)
	res, err := st.RevokeQueuedFeedback(ctx, q.ID)
	if err != nil || res.AlreadyRevoked {
		t.Fatalf("第一次撤回: %+v %v", res, err)
	}

	want := map[string]string{
		model.InboxKindAnswer:      "确认项答复提交后不能撤回",
		model.InboxKindChatMention: "群聊里的提醒不能在这里撤回",
		model.InboxKindBranch:      "分支会话之间的消息不能撤回",
	}
	for kind, msg := range want {
		now := time.Now()
		row := model.QueuedFeedback{WorkflowID: wf, ResponseText: "x", Status: "pending", Kind: kind, CreatedAt: now, UpdatedAt: now}
		if err := st.DB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := st.RevokeQueuedFeedback(ctx, row.ID); err == nil || !strings.Contains(err.Error(), msg) {
			t.Fatalf("kind=%s 的 pending 行应报「%s」: %v", kind, msg, err)
		}
	}
}

// 老版本留下的已撤回行没有 retracted_at：重放时「智能体是否知道这条」要回退到 agentKnows（读取过 / 被提醒过 / 被回执提示行带到过），
// 与读取收件箱时告知撤回的口径一致；什么痕迹都没有的行不需要告知。
func TestRevokeQueuedFeedbackReplayOfLegacyRowsFallsBackToAgentKnows(t *testing.T) {
	ctx := context.Background()
	st := newInboxStore(t)
	wf := "wf-revoke-legacy"
	now := time.Now()
	cases := []struct {
		name          string
		patch         func(r *model.QueuedFeedback)
		wantDelivered bool
		wantNotified  bool
	}{
		{"没有任何痕迹", func(r *model.QueuedFeedback) {}, false, false},
		{"被 hook 提醒过", func(r *model.QueuedFeedback) { r.NotifiedCount = 1 }, false, true},
		{"被回执提示行带到过", func(r *model.QueuedFeedback) { r.ReceiptHintAt = &now }, false, true},
		{"读取过全文", func(r *model.QueuedFeedback) { r.DeliveredAt = &now }, true, true},
	}
	for _, tc := range cases {
		row := model.QueuedFeedback{WorkflowID: wf, ResponseText: "老行：" + tc.name, Status: "revoked", CreatedAt: now, UpdatedAt: now}
		tc.patch(&row)
		if row.RetractedAt != nil {
			t.Fatalf("前置：老行没有 retracted_at")
		}
		if err := st.DB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		res, err := st.RevokeQueuedFeedback(ctx, row.ID)
		if err != nil {
			t.Fatalf("%s：老行的已撤回也应能重放: %v", tc.name, err)
		}
		if !res.AlreadyRevoked || res.ResponseText != "老行："+tc.name {
			t.Fatalf("%s：重放应带内容与标记: %+v", tc.name, res)
		}
		if res.Delivered != tc.wantDelivered || res.AgentNotified != tc.wantNotified {
			t.Fatalf("%s：Delivered / AgentNotified 期望 %v / %v，实际 %v / %v", tc.name, tc.wantDelivered, tc.wantNotified, res.Delivered, res.AgentNotified)
		}
	}
}
