package guiwake

import (
	"context"
	"fmt"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 在页面上做事的基本动作：快照、取点击坐标、聚焦、读输入框、清理草稿、轮询。

type pointRes struct {
	OK   bool    `json:"ok"`
	Code string  `json:"code"`
	Name string  `json:"name"`
	N    int     `json:"n"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
}

type focusRes struct {
	OK         bool   `json:"ok"`
	Code       string `json:"code"`
	Name       string `json:"name"`
	N          int    `json:"n"`
	NotVisible bool   `json:"notVisible"`
}

type textRes struct {
	N       int         `json:"n"`
	Text    string      `json:"text"`
	Draft   bool        `json:"draft"`
	Visible bool        `json:"visible"`
	Submit  *snapSubmit `json:"submit"`
}

type clearRes struct {
	N       int    `json:"n"`
	Cleaned bool   `json:"cleaned"`
	Reason  string `json:"reason"`
}

func (o *op) args(extra map[string]any) map[string]any {
	a := map[string]any{"sel": o.cfg.Selectors, "css": cssKeys, "prefix": o.prefix}
	for k, v := range extra {
		a[k] = v
	}
	return a
}

func (o *op) eval(ctx context.Context, body string, extra map[string]any, out any) error {
	expr, err := buildExpr(body, o.args(extra))
	if err != nil {
		return err
	}
	return o.conn.evaluate(ctx, expr, out)
}

// snap 取一次页面快照并记为 o.last。conv 非空时让页面顺便判断「该会话最后一条消息是否以我们的文字开头」。
func (o *op) snap(ctx context.Context, conv string) (*snapshot, error) {
	var s snapshot
	if err := o.eval(ctx, scriptSnapshot, map[string]any{"conv": conv}, &s); err != nil {
		return nil, err
	}
	if s.Error != "" {
		return nil, &selectorError{name: s.Name}
	}
	o.last = &s
	return &s, nil
}

func (o *op) point(ctx context.Context, kind string, extra map[string]any) (*pointRes, error) {
	a := map[string]any{"kind": kind}
	for k, v := range extra {
		a[k] = v
	}
	var p pointRes
	if err := o.eval(ctx, scriptPoint, a, &p); err != nil {
		return nil, err
	}
	if !p.OK && p.Code == termproto.GuiErrSelectorInvalid {
		return nil, &selectorError{name: p.Name}
	}
	return &p, nil
}

// pointFail 把「取不到点击坐标」的原因变成结果。code 来自页面脚本，只认已知的错误码；
// 元素不可见 / 被别的东西盖住时用 blocked（因场景而异：点会话行与按钮用 focus_failed，点发送用 send_disabled）。
func (o *op) pointFail(p *pointRes, what, blocked string) termproto.GuiRes {
	code := p.Code
	switch code {
	case "not_visible", "covered":
		return o.fail(blocked, fmt.Sprintf("%s当前不可点击（%s）", what, code))
	}
	if !termproto.ValidGuiErr(code) {
		code = termproto.GuiErrCDP
	}
	msg := what + "：" + code
	if p.Name != "" {
		msg += "（" + p.Name + "）"
	}
	if p.N > 0 {
		msg += fmt.Sprintf("，匹配 %d 个", p.N)
	}
	return o.fail(code, msg)
}

func (o *op) focus(ctx context.Context, find map[string]any) (*focusRes, error) {
	var f focusRes
	if err := o.eval(ctx, scriptFocus, map[string]any{"find": find}, &f); err != nil {
		return nil, err
	}
	if f.Code == termproto.GuiErrSelectorInvalid {
		return nil, &selectorError{name: f.Name}
	}
	return &f, nil
}

func (o *op) readText(ctx context.Context, find map[string]any) (*textRes, error) {
	var t textRes
	if err := o.eval(ctx, scriptText, map[string]any{"find": find}, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// cleanup 尽力清掉我们输入的文字：只有输入框内容是「我们文字的前缀」（含完整）时才清；别人的内容绝不动。
// 用独立的上下文（外面的可能已经超时）。
func (o *op) cleanup(find map[string]any) {
	if o.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var c clearRes
	if err := o.eval(ctx, scriptClear, map[string]any{"find": find, "ours": o.ours}, &c); err != nil {
		o.ev("cleanup_failed")
		return
	}
	switch {
	case c.Cleaned:
		o.ev("cleanup_ok")
	case c.Reason == "not_ours":
		o.ev("cleanup_skipped_not_ours", "draft_left")
	default:
		o.ev("cleanup_failed", "draft_left")
	}
}

// poll 每隔 Poll 调用 fn，直到它返回 true、d 到期或 ctx 结束。到期返回 (false, nil)；ctx 本身结束返回 ctx.Err()。
func (o *op) poll(ctx context.Context, d time.Duration, fn func(context.Context) (bool, error)) (bool, error) {
	dctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for {
		ok, err := fn(dctx)
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if dctx.Err() != nil {
				return false, nil
			}
			return false, err
		}
		if ok {
			return true, nil
		}
		select {
		case <-dctx.Done():
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, nil
		case <-time.After(o.e.t.Poll):
		}
	}
}
