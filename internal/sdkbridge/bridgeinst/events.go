// Package bridgeinst 是垫片（relaymesh-sdk-agent）的 `bridge` 子命令的实现（#384 二期）：核对、安装、更新与回退官方 SDK Bridge
// （cursor/sdk-bridge 的独立可执行文件）。设计见 `.cursor/planning/2026-12-07-384-p2-bridge-install.md`。
//
// 要点：
//   - 只用标准库，不新增依赖；只被垫片引用，不被 Agent 引用（不影响 agentrev 指纹）；
//   - 信任模型：压缩包的 SHA-256 只认「可信来源」（垫片内置的已核对清单、直连 api.github.com 取到的附件 digest、直连 github.com 的
//     SHA256SUMS.txt、手工钉的哈希），多个来源不一致就拒绝；下载镜像只影响速度，不影响信任；
//   - 安装只写垫片自己的状态目录（<state>/bridge/…），切换与回退都是原子的符号链接替换；
//   - 全程不碰 Cursor API Key，握手自检不需要 Key、不花额度；
//   - 所有输出（尤其是错误与进度）里只出现下载源的「名字」，镜像前缀（可能带令牌）与 URL 查询串一律脱敏。
package bridgeinst

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// 错误码（稳定：Hub 与界面按它给人话，别改名）。
const (
	CodeNoNetwork           = "no_network"
	CodeRateLimited         = "rate_limited"
	CodeNoTrustedHash       = "no_trusted_hash"
	CodeHashConflict        = "hash_conflict"
	CodeHashMismatch        = "hash_mismatch"
	CodeTooLarge            = "too_large"
	CodeDiskSpace           = "disk_space"
	CodeUnpackUnsafe        = "unpack_unsafe"
	CodeBadPackage          = "bad_package"
	CodeSelfcheckFailed     = "selfcheck_failed"
	CodeUnsupportedPlatform = "unsupported_platform"
	CodeAlreadyLatest       = "already_latest"
	CodeBusy                = "busy"
	CodeNoPrevious          = "no_previous"
	CodeInvalidArgument     = "invalid_argument"
	CodeVersionNotFound     = "version_not_found"
	CodeLocalIO             = "local_io_error"
	CodeCancelled           = "cancelled"
)

// Error 是带稳定码的错误；Message 已经是脱敏后的人话。
type Error struct {
	Code    string
	Message string
	Err     error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Err }

func errf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func wrapf(code string, err error, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Err: err}
}

// CodeOf 取错误的码；不是 *Error 的归为本地 I/O 错误。
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return CodeLocalIO
}

// Redactor 把下载源的机密从要输出的文本里抹掉：镜像前缀（可能带令牌）换成「[镜像 名字]」，URL 的查询串与片段去掉。
type Redactor struct {
	mu       sync.Mutex
	prefixes map[string]string // 前缀 → 镜像名
}

// NewRedactor 造一个空的脱敏器。
func NewRedactor() *Redactor { return &Redactor{prefixes: map[string]string{}} }

// AddMirror 登记一个镜像前缀。
func (r *Redactor) AddMirror(name, prefix string) {
	if r == nil || prefix == "" {
		return
	}
	r.mu.Lock()
	r.prefixes[prefix] = name
	r.mu.Unlock()
}

// urlRe 认出文本里的 http(s) 地址；Scrub 把其中的查询串与片段抹掉（令牌常常放在那里）。
// 镜像前缀已经被换成「[镜像 名字]/」的地址也算（前缀换掉之后它不再以 http 开头，但后面的查询串照样可能带令牌）。
var urlRe = regexp.MustCompile(`(?:https?://|\[镜像 [^\]\s]+\]/)[^\s"'<>)\]]+`)

// Scrub 脱敏一段文本：镜像前缀换成名字，地址里的查询串与片段去掉。
func (r *Redactor) Scrub(s string) string {
	if r != nil {
		r.mu.Lock()
		for p, n := range r.prefixes {
			s = strings.ReplaceAll(s, p, "[镜像 "+n+"]/")
			// 错误信息里的前缀可能被截掉了末尾的斜杠：不带斜杠的写法也抹掉
			if t := strings.TrimRight(p, "/"); t != "" && t != p {
				s = strings.ReplaceAll(s, t, "[镜像 "+n+"]")
			}
		}
		r.mu.Unlock()
	}
	return urlRe.ReplaceAllStringFunc(s, func(u string) string {
		if i := strings.IndexAny(u, "?#"); i >= 0 {
			return u[:i] + "?…"
		}
		return u
	})
}

// hostOf 只留 scheme://host（用来在错误里指代「请求了谁」，路径与查询一概不要：镜像的令牌可能在路径里）。
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(地址已隐藏)"
	}
	return u.Scheme + "://" + u.Host
}

// ---- 事件输出 ----

// Emitter 把进度与结果写成「一行一个对象」的 JSON（--json）或人类可读的文本。线程安全。
type Emitter struct {
	mu   sync.Mutex
	w    io.Writer
	json bool
	red  *Redactor
}

// NewEmitter 造输出器；red 可以为 nil（只做 URL 查询串脱敏）。
func NewEmitter(w io.Writer, jsonMode bool, red *Redactor) *Emitter {
	if w == nil {
		w = io.Discard
	}
	return &Emitter{w: w, json: jsonMode, red: red}
}

// Redactor 返回输出器用的脱敏器（可能为 nil）。
func (e *Emitter) Redactor() *Redactor { return e.red }

// emit 是所有输出的唯一出口，脱敏也只在这里做：文本模式脱敏整行文字；JSON 模式把对象里的每个字符串值都过一遍脱敏器
// （不管它是 message、result 里的哪个字段，都不会把镜像前缀或 URL 查询串带出去）。
func (e *Emitter) emit(obj map[string]any, text string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.json {
		_, _ = e.w.Write(append(e.marshalScrubbed(obj), '\n'))
		return
	}
	_, _ = io.WriteString(e.w, e.red.Scrub(text)+"\n")
}

func (e *Emitter) marshalScrubbed(obj map[string]any) []byte {
	fail := []byte(`{"event":"error","code":"local_io_error","message":"输出序列化失败"}`)
	raw, err := json.Marshal(obj)
	if err != nil {
		return fail
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // 整数原样保留
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return fail
	}
	out, err := json.Marshal(scrubWalk(e.red, generic))
	if err != nil {
		return fail
	}
	return out
}

func scrubWalk(r *Redactor, v any) any {
	switch x := v.(type) {
	case string:
		return r.Scrub(x)
	case []any:
		for i := range x {
			x[i] = scrubWalk(r, x[i])
		}
		return x
	case map[string]any:
		for k, val := range x {
			x[k] = scrubWalk(r, val)
		}
		return x
	}
	return v
}

// Phase 报告进入了某个阶段。
func (e *Emitter) Phase(phase, msg string) {
	msg = e.red.Scrub(msg)
	e.emit(map[string]any{"event": "phase", "phase": phase, "message": msg}, "["+phase+"] "+msg)
}

// Progress 报告下载进度（total 为 0 表示未知）；调用方负责节流。
func (e *Emitter) Progress(phase string, done, total int64, source string) {
	obj := map[string]any{"event": "progress", "phase": phase, "bytes": done, "source": source}
	text := fmt.Sprintf("[%s] %s 已下载 %d MB", phase, source, done>>20)
	if total > 0 {
		obj["total"] = total
		text = fmt.Sprintf("[%s] %s 已下载 %d / %d MB", phase, source, done>>20, total>>20)
	}
	e.emit(obj, text)
}

// Info 是一般性的信息事件（探测结果之类）。
func (e *Emitter) Info(kind string, fields map[string]any, text string) {
	obj := map[string]any{"event": kind}
	for k, v := range fields {
		obj[k] = v
	}
	text = e.red.Scrub(text)
	if _, has := obj["message"]; !has && text != "" {
		obj["message"] = text // JSON 消费者也要看到这句人话（文本模式本来就只有它）
	}
	e.emit(obj, text)
}

// Done 是最后一行：成功。result 放在 "result" 字段里。
func (e *Emitter) Done(action string, result any, text string) {
	obj := map[string]any{"event": "done", "action": action}
	if result != nil {
		obj["result"] = result
	}
	e.emit(obj, text)
}

// Fail 是最后一行：失败。err 不是 *Error 时按本地 I/O 错误处理（消息也过脱敏）。
func (e *Emitter) Fail(action string, err error) {
	var be *Error
	code, msg := CodeLocalIO, ""
	if errors.As(err, &be) {
		code, msg = be.Code, be.Message
	} else if err != nil {
		msg = err.Error()
	}
	msg = e.red.Scrub(msg)
	// already_latest 在 JSON 里仍是最后一行 error（Hub 按码判断），退出码是 0；给人看的文字别写成「失败」。
	label := "失败"
	if code == CodeAlreadyLatest {
		label = "无需安装"
	}
	e.emit(map[string]any{"event": "error", "action": action, "code": code, "message": msg}, label+"（"+code+"）："+msg)
}
