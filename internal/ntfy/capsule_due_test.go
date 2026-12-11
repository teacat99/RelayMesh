package ntfy

import (
	"strings"
	"testing"
	"time"
)

// 「恢复胶囊该更新了」这一类推送（#348）：表里的那一行、报文、默认就推、每个事件只推一次且不与别的消息合并。

func capsuleInfo(id string) EventInfo {
	return EventInfo{
		ID: id, Kind: "capsule_due", Title: "后端重构",
		Preview: "这个会话的恢复胶囊已经 3 小时没更新（已汇报 9 轮）。要提醒智能体存一份吗？", ShowPreview: true,
		DeepLink: "/?wf=wf-a",
	}
}

func TestCapsuleDue_KindRow(t *testing.T) {
	k, ok := kindIndex[KindCapsuleDue]
	if !ok || !KnownKind(KindCapsuleDue) || KindCapsuleDue != "capsule_due" {
		t.Fatal("capsule_due 应是已登记的类型，标识不能改名（它存在配置里）")
	}
	if k.Group != GroupNeedYou || !k.DefaultOn || k.DefaultPriority != 2 || k.Label == "" || k.Desc == "" {
		t.Fatalf("应是默认开、2 级的「需要你」类: %+v", k)
	}
	// 真正的开关是恢复胶囊设置里的 ntfy 渠道；这一行默认放行，只管优先级与能不能整体关掉。
	cfg := Config{Enabled: true, Topic: "t", Priority: 4}.Normalize()
	if p, on := cfg.PriorityFor(KindCapsuleDue); !on || p != 2 {
		t.Errorf("默认应推送，取表里的 2 级: (%d, %v)", p, on)
	}
	cfg.PriorityByKind = map[string]int{KindCapsuleDue: 4}
	if p, on := cfg.PriorityFor(KindCapsuleDue); !on || p != 4 {
		t.Errorf("覆盖成 4 级应生效: (%d, %v)", p, on)
	}
	cfg.PriorityByKind = map[string]int{KindCapsuleDue: 0}
	if _, on := cfg.PriorityFor(KindCapsuleDue); on {
		t.Error("设成 0 是整体不推送")
	}
	if got, ok := eventPushKind("capsule_due"); !ok || got != KindCapsuleDue {
		t.Errorf("eventPushKind(capsule_due) = (%q, %v)", got, ok)
	}
}

func TestCapsuleDue_EventMessage(t *testing.T) {
	cfg := Config{ClickURL: "https://rm.example.com/"}.Normalize()

	m := BuildEventMessage(cfg, capsuleInfo("cap:1"), 1, 0)
	if m.Title != "后端重构" || !strings.Contains(m.Body, "恢复胶囊已经 3 小时没更新") {
		t.Fatalf("标题 / 正文不对: %+v", m)
	}
	if m.Priority != 2 {
		t.Errorf("应取表里的默认 2 级: %d", m.Priority)
	}
	if len(m.Tags) != 1 || m.Tags[0] != "pill" {
		t.Errorf("图标不对: %v", m.Tags)
	}
	if m.Click != "https://rm.example.com/?wf=wf-a" {
		t.Errorf("点击应打开这个会话: %q", m.Click)
	}

	// 预览被关掉：只留这一类的一句话，不带会话里的数字与内容。
	hidden := capsuleInfo("cap:2")
	hidden.ShowPreview = false
	if got := BuildEventMessage(cfg, hidden, 1, 0).Body; got != "恢复胶囊该更新了" {
		t.Errorf("隐藏预览时只写一句话: %q", got)
	}
}

// 默认就推；同一个事件重复交来只推一次；多个事件各自成一条（没有会话归属就不会被聚合成「N 条新消息」）。
func TestCapsuleDue_NotifierPushesEachOnce(t *testing.T) {
	h := newEventHarness(t, 10*time.Millisecond, nil)
	h.n.NotifyEvent(capsuleInfo("cap:1"))
	h.n.NotifyEvent(capsuleInfo("cap:1")) // 重复
	h.n.NotifyEvent(capsuleInfo("cap:2"))
	waitFor(t, "两个不同的事件各推一条", func() bool { return h.rec.count() == 2 })
	settle()
	if got := h.rec.count(); got != 2 {
		t.Fatalf("同一个事件只该推一次，两个事件各一条: %d", got)
	}
	if b := h.rec.last().Body; b.Priority != 2 || strings.Contains(b.Message, "条新消息") {
		t.Errorf("报文不对: %+v", b)
	}

	// 在优先级表里把这一类设成 0：整体不推。
	off := newEventHarness(t, 10*time.Millisecond, withOverrides(map[string]int{KindCapsuleDue: 0}))
	off.n.NotifyEvent(capsuleInfo("cap:off"))
	settle()
	if got := off.rec.count(); got != 0 {
		t.Fatalf("设成 0 不该推送，却发了 %d 条", got)
	}
}
