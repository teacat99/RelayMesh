package notify

import "testing"

// 「恢复胶囊该更新了」这一类（#348）：只有 ntfy 通道、受免打扰与会话策略约束、不穿透。

func capsuleDueEvent() Event {
	return Event{ID: "cap:1", Kind: KindCapsuleDue, Conversation: convWorkflowForTest, WorkflowID: "wf-a", Title: "wf-a", Preview: "要提醒智能体存一份吗？", CreatedAt: t0}
}

const convWorkflowForTest = "wf:wf-a"

func TestCapsuleDueKindAndDecision(t *testing.T) {
	if !KindCapsuleDue.Known() || KindCapsuleDue.Penetrates() || KindCapsuleDue != "capsule_due" {
		t.Fatal("capsule_due 应是已登记的、不穿透的种类，标识不能改名（它存在配置与事件里）")
	}
	ev := capsuleDueEvent()

	d := Decide(ev, Prefs{NtfyPreview: PreviewAuto}, t0)
	if !d.Ntfy || d.Browser || d.Sound || d.Badge || d.Penetrate || d.Reason != ReasonDelivered || d.Kind != KindCapsuleDue {
		t.Fatalf("应只走 ntfy（网页里的呈现是会话页的黄条，不弹桌面通知、不响、不记角标）: %+v", d)
	}
	if d := Decide(ev, Prefs{DND: true}, t0); d.Delivered() || d.Reason != ReasonDND {
		t.Fatalf("免打扰应挡下: %+v", d)
	}
	muted := Prefs{Conversations: map[string]ConvPref{convWorkflowForTest: {Policy: PolicyMuted}}}
	if d := Decide(ev, muted, t0); d.Delivered() || d.Reason != ReasonMuted {
		t.Fatalf("会话静音应挡下: %+v", d)
	}
	mentions := Prefs{Conversations: map[string]ConvPref{convWorkflowForTest: {Policy: PolicyMentions}}}
	if d := Decide(ev, mentions, t0); d.Delivered() || d.Reason != ReasonMentionsOnly {
		t.Fatalf("只在被 @ 时通知的会话不该收到它: %+v", d)
	}
	// 别的会话的静音与它无关。
	other := Prefs{Conversations: map[string]ConvPref{"wf:wf-b": {Policy: PolicyMuted}}}
	if d := Decide(ev, other, t0); !d.Ntfy || d.Reason != ReasonDelivered {
		t.Fatalf("别的会话静音不该影响它: %+v", d)
	}
}
