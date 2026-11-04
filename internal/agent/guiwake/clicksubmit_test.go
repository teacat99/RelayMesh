package guiwake

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 「点了发送之后，任何失败都不是 not_sent」是至多一次语义的核心：如果点击发出去一半又报 not_sent，
// Hub 会据此回退到别的唤醒方式，同一条消息就可能发两遍。这里用一个脚本化的假 CDP 页面，在点击的每个环节注入故障。

// scriptedOp 造一个连着脚本化页面的 op。point 是页面对「取点击坐标」的回答；mouse 决定每个鼠标事件的下场
// （n 从 1 开始：1=移动，2=按下，3=抬起），返回 true 表示断开连接。
func scriptedOp(t *testing.T, point map[string]any, dropAtFirstEvaluate bool, mouse func(n int) (drop bool, errorReply bool)) (*op, *atomic.Int32) {
	t.Helper()
	var mouseEvents atomic.Int32
	url := startWS(t, func(r *http.Request, c *websocket.Conn) {
		for {
			req, err := readReq(r.Context(), c)
			if err != nil {
				return
			}
			switch req.Method {
			case "Runtime.evaluate":
				if dropAtFirstEvaluate {
					_ = c.CloseNow()
					return
				}
				writeJSON(r.Context(), c, evalReply(req.ID, point))
			case "Input.dispatchMouseEvent":
				n := int(mouseEvents.Add(1))
				drop, errReply := mouse(n)
				if drop {
					_ = c.CloseNow()
					return
				}
				if errReply {
					writeJSON(r.Context(), c, map[string]any{"id": req.ID, "error": map[string]any{"code": -32000, "message": "Target closed"}})
					continue
				}
				writeJSON(r.Context(), c, map[string]any{"id": req.ID, "result": map[string]any{}})
			default:
				writeJSON(r.Context(), c, map[string]any{"id": req.ID, "result": map[string]any{}})
			}
		}
	})
	cfg, err := Consent{Enabled: true, Endpoint: goodEndpoint, Allow: allOps()}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	ex := New(Options{DataDir: t.TempDir(), Timing: fastTiming()})
	o := newOp(ex, cfg, termproto.GuiReq{Op: termproto.GuiOpResume, Idem: validIdem, Conv: idA, Text: "hello"})
	o.conn = dialTest(t, url, 2*time.Second)
	return o, &mouseEvents
}

var pointOK = map[string]any{"ok": true, "x": 10.0, "y": 20.0}

func TestClickSubmit_ASuccessfulClickIsMarkedSubmitted(t *testing.T) {
	o, events := scriptedOp(t, pointOK, false, func(n int) (bool, bool) { return false, false })
	res, ok := o.clickSubmit(context.Background(), map[string]any{"by": "conv", "id": idA})
	if !ok || !o.submitted || events.Load() != 3 || !hasEvidence(termproto.GuiRes{Evidence: o.evidence}, "send_clicked") {
		t.Fatalf("ok=%v submitted=%v events=%d evidence=%v res=%+v", ok, o.submitted, events.Load(), o.evidence, res)
	}
}

func TestClickSubmit_AnyFailureOnceTheClickHasStartedIsUnknownNeverNotSent(t *testing.T) {
	cases := map[string]func(n int) (drop, errorReply bool){
		"移动鼠标时连接断开":  func(n int) (bool, bool) { return n == 1, false },
		"按下时连接断开":    func(n int) (bool, bool) { return n == 2, false },
		"抬起时连接断开":    func(n int) (bool, bool) { return n == 3, false },
		"按下时浏览器返回错误": func(n int) (bool, bool) { return false, n == 2 },
		"抬起时浏览器返回错误": func(n int) (bool, bool) { return false, n == 3 },
	}
	for name, mouse := range cases {
		t.Run(name, func(t *testing.T) {
			o, _ := scriptedOp(t, pointOK, false, mouse)
			res, ok := o.clickSubmit(context.Background(), map[string]any{"by": "conv", "id": idA})
			if ok {
				t.Fatal("点击失败时不应返回成功")
			}
			if !o.submitted {
				t.Fatal("开始点击之后 submitted 必须已经置位")
			}
			if res.Outcome != termproto.GuiOutcomeUnknown {
				t.Fatalf("点击开始之后的失败必须是 unknown，得到 %s/%s %q", res.Outcome, res.Code, res.Msg)
			}
			if res.Code != termproto.GuiErrCDP {
				t.Fatalf("应当如实报告 CDP 通道出错：%q", res.Code)
			}
		})
	}
}

func TestClickSubmit_FailuresBeforeTheClickAreNotSent(t *testing.T) {
	t.Run("取坐标时连接断开", func(t *testing.T) {
		o, events := scriptedOp(t, pointOK, true, nil)
		res, ok := o.clickSubmit(context.Background(), map[string]any{"by": "conv", "id": idA})
		if ok || o.submitted || events.Load() != 0 || res.Outcome != termproto.GuiOutcomeNotSent {
			t.Fatalf("ok=%v submitted=%v events=%d res=%s/%s", ok, o.submitted, events.Load(), res.Outcome, res.Code)
		}
	})
	t.Run("页面说按钮被盖住", func(t *testing.T) {
		o, events := scriptedOp(t, map[string]any{"ok": false, "code": "covered"}, false, func(n int) (bool, bool) { return false, false })
		res, ok := o.clickSubmit(context.Background(), map[string]any{"by": "conv", "id": idA})
		if ok || o.submitted || events.Load() != 0 || res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrSendDisabled {
			t.Fatalf("ok=%v submitted=%v events=%d res=%s/%s", ok, o.submitted, events.Load(), res.Outcome, res.Code)
		}
	})
	t.Run("页面找不到按钮", func(t *testing.T) {
		o, events := scriptedOp(t, map[string]any{"ok": false, "code": termproto.GuiErrSelectorMissing, "name": "submit"}, false, func(n int) (bool, bool) { return false, false })
		res, ok := o.clickSubmit(context.Background(), map[string]any{"by": "conv", "id": idA})
		if ok || o.submitted || events.Load() != 0 || res.Outcome != termproto.GuiOutcomeNotSent || res.Code != termproto.GuiErrSelectorMissing {
			t.Fatalf("ok=%v submitted=%v events=%d res=%s/%s", ok, o.submitted, events.Load(), res.Outcome, res.Code)
		}
	})
}
