package api

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/deeplink"
	"github.com/teacat99/RelayMesh/v2/internal/notify"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 恢复胶囊提醒里「给用户看的」两个渠道的发现端（#348）：后台每分钟扫一遍最近活跃的工作流，
//   - 黄条（会话页）：到点且没被静默的工作流进入 / 离开「该显示」状态时，广播 capsule_reminder_changed，开着的页面据此重取；
//   - ntfy：到点、没被静默、渠道冷却已过的，经统一通知闸推一条 capsule_due（受免打扰与会话静音约束；闸真的放行了才记冷却，
//     被免打扰挡住的下一遍再试，免打扰结束后补一条而不是悄悄吞掉）。
//
// 给智能体的渠道不在这里：它挂在回执头与收件箱里（mcp.capsuleHeaderLine），智能体下一次调用时才看得到。
//
// 默认配置下（黄条与 ntfy 都没打开）这一遍只读一次偏好就返回，不查任何会话。

const (
	// capsuleScanTick 是后台扫描的间隔；实验与端到端测试经 RELAYMESH_CAPSULE_SCAN_MS 缩短（有下限）。
	capsuleScanTick = time.Minute
	// capsuleScanMinTick 是扫描间隔的下限：把间隔缩得很短时，也不让它每毫秒查一次库。
	capsuleScanMinTick = 20 * time.Millisecond
	// capsuleScanWindow 是后台扫描认定的「最近活跃」：只提醒这一段时间里还在动的会话，
	// 一个搁置了几天的会话不该半夜推送「胶囊该更新了」（设置页的实时清单与会话页的黄条不受这个窗口限制）。
	capsuleScanWindow = 24 * time.Hour
	// capsuleScanLimit 是一遍最多检查多少个工作流。
	capsuleScanLimit = 200
	// capsuleMaxPushPerScan 是一遍最多推多少条 ntfy：刚升级、刚关掉免打扰时可能一下子有很多到点的，分几遍发，不一次刷屏。
	capsuleMaxPushPerScan = 5
)

// capsuleReminder 是提醒的发现端。
type capsuleReminder struct {
	store    *store.Store
	notifier *gateNotifier
	broker   *SSEBroker
	tick     time.Duration
	now      func() time.Time

	// shown 是上一遍判定「黄条该显示」的工作流集合，只用来发现变化（进入 / 离开）。
	mu    sync.Mutex
	shown map[string]bool

	lifeMu sync.Mutex
	cancel context.CancelFunc
}

// newCapsuleReminder 接线；scanMs <= 0 表示用默认的 60 秒。
func newCapsuleReminder(st *store.Store, n *gateNotifier, broker *SSEBroker, scanMs int) *capsuleReminder {
	tick := capsuleScanTick
	if scanMs > 0 {
		tick = max(time.Duration(scanMs)*time.Millisecond, capsuleScanMinTick)
	}
	return &capsuleReminder{store: st, notifier: n, broker: broker, tick: tick, now: time.Now, shown: map[string]bool{}}
}

// start 启动后台扫描；重复调用无副作用。启动后先等一个间隔再扫第一遍，不和启动期的迁移、重连抢资源。
func (r *capsuleReminder) start() {
	if r == nil || r.store == nil || r.notifier == nil {
		return
	}
	r.lifeMu.Lock()
	defer r.lifeMu.Unlock()
	if r.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() {
		timer := time.NewTimer(r.tick)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			r.safeScan(ctx)
			timer.Reset(r.tick)
		}
	}()
}

func (r *capsuleReminder) stop() {
	if r == nil {
		return
	}
	r.lifeMu.Lock()
	defer r.lifeMu.Unlock()
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
}

// safeScan 保证扫描里任何意外都不会带走进程或这个协程。
func (r *capsuleReminder) safeScan(parent context.Context) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[capsule] 恢复胶囊提醒的扫描发生内部错误：%v", rec)
		}
	}()
	// 与 boardReminder 同理：stop() 只让循环不再开始新的一遍，不打断已经开始的这一遍（内存库里被取消的事务会连带丢掉连接）。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 20*time.Second)
	defer cancel()
	r.scan(ctx)
}

// capsuleUserFacing 报告偏好里有没有任何一处（全局、或某个工作流叠上自己覆盖之后）打开了「给用户看的」渠道（黄条或 ntfy）：没有就不必扫。
// 判据与扫描里逐个工作流用的完全一样（CapsuleFor 的有效配置），免得「覆盖只打开总开关、渠道继承全局」这类组合在这里被漏判。
func capsuleUserFacing(p notify.Prefs) bool {
	if g := p.CapsuleSettings(); g.Enabled && (g.UserOn || g.NtfyOn) {
		return true
	}
	for wf := range p.CapsuleOverrides {
		if cfg := p.CapsuleFor(wf); cfg.Enabled && (cfg.UserOn || cfg.NtfyOn) {
			return true
		}
	}
	return false
}

// scan 扫一遍，返回这一遍推出的 ntfy 条数。
func (r *capsuleReminder) scan(ctx context.Context) int {
	prefs, err := r.store.GetNotifyPrefs(ctx)
	if err != nil {
		return 0
	}
	now := r.now()
	if !capsuleUserFacing(prefs) {
		r.reconcile(map[string]bool{}) // 之前显示着黄条的，现在都该收起来
		return 0
	}
	ids, err := r.store.ActiveWorkflowIDs(ctx, now.Add(-capsuleScanWindow), capsuleScanLimit)
	if err != nil {
		log.Printf("[capsule] 查找最近活跃的会话失败：%v", err)
		return 0
	}
	showNow := make(map[string]bool, len(ids))
	pushed := 0
	for _, id := range ids {
		cfg := prefs.CapsuleFor(id)
		if !cfg.Enabled || !(cfg.UserOn || cfg.NtfyOn) {
			continue
		}
		v, err := evaluateCapsule(ctx, r.store, prefs, id, now)
		if err != nil {
			if ctx.Err() != nil {
				return pushed
			}
			log.Printf("[capsule] 算 %s 的判定失败，这一遍跳过它：%v", id, err)
			continue
		}
		if v.User {
			showNow[id] = true
		}
		// 只数真正推出去的：被免打扰 / 会话静音挡住的不占名额，否则排在前面的几个静音会话会把后面该推的饿死。
		if v.Ntfy && pushed < capsuleMaxPushPerScan && r.publish(ctx, v, now) {
			pushed++
		}
	}
	r.reconcile(showNow)
	return pushed
}

// reconcile 把「黄条该显示」的集合与上一遍比较，有进入 / 离开就广播，让开着的页面重取。
func (r *capsuleReminder) reconcile(showNow map[string]bool) {
	r.mu.Lock()
	var changed []string
	for id := range showNow {
		if !r.shown[id] {
			changed = append(changed, id)
		}
	}
	for id := range r.shown {
		if !showNow[id] {
			changed = append(changed, id)
		}
	}
	r.shown = showNow
	r.mu.Unlock()
	if r.broker == nil {
		return
	}
	for _, id := range changed {
		r.broker.Broadcast("capsule_reminder_changed", map[string]any{"workflow_id": id, "due": showNow[id]})
	}
}

// publish 把一条提醒交给通知闸，返回闸是否放行了 ntfy 通道。闸真的要推 ntfy 时才记下渠道冷却。
func (r *capsuleReminder) publish(ctx context.Context, v capsuleReminderView, now time.Time) bool {
	lookupCtx, cancel := context.WithTimeout(ctx, notifyLookupTimeout)
	defer cancel()
	title, sender := r.notifier.names(lookupCtx, v.WorkflowID, "")
	ev := notify.Event{
		ID:           capsuleEventID(v.WorkflowID, now),
		Kind:         notify.KindCapsuleDue,
		Conversation: conversationOf(v.WorkflowID),
		WorkflowID:   v.WorkflowID,
		Sender:       sender,
		Title:        title,
		Preview:      v.UserText,
		DeepLink:     deeplink.Home(v.WorkflowID, ""),
	}
	wf := v.WorkflowID
	d := r.notifier.gate.Publish(ev, func(ev notify.Event, d notify.Decision) {
		r.store.CapsuleTracker().MarkNtfy(wf, now)
		r.notifier.pushEvent(ev, d)
	})
	if d.Ntfy {
		log.Printf("[capsule] 已推送恢复胶囊提醒：%s", wf)
	}
	return d.Ntfy
}

// capsuleEventID 是闸里的幂等键：同一个工作流、同一个时刻只会有一条。
func capsuleEventID(workflowID string, now time.Time) string {
	h := sha1.New()
	fmt.Fprintf(h, "%s|%d", workflowID, now.UnixNano())
	return "cap:" + hex.EncodeToString(h.Sum(nil))[:20]
}
