package sdkbridge

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Redactor 把已知的机密（API Key、桥的令牌）从任何要输出的文本里抹掉：垫片的 stdout / stderr / 日志都过它。
// 这是最后一道闸，不是唯一一道——Key 本来就不会被拼进命令行或日志，这里防的是「模型把 Key 回显在回复里」「桥的错误信息里带出 Key」。
//
// 每个机密还会登记它的 JSON 转义写法（输出行是 JSON，机密里若有 / + " \ 之类的字符，行里的写法和原文不同）。
// 登记的机密按长度从长到短替换，避免「短的是长的前缀」时抹不干净。
type Redactor struct {
	mu      sync.RWMutex // 读输出的协程在抹，握手之后才登记令牌的协程在加：要加锁
	secrets []string     // 按长度降序
}

// 形如 key_xxxxxxxx 的 Cursor Key 即使不是我们手上的那把（例如工具输出里翻到别的 Key）也一并抹掉。
var keyLikeRe = regexp.MustCompile(`\bkey_[A-Za-z0-9]{16,}\b`)

// redactMask 是替换后的文本。
const redactMask = "***"

// minSecretLen 是登记机密的最短长度：太短的串（空串、一两个字符）一登记就会把正常文本抹得面目全非。
const minSecretLen = 8

// NewRedactor 登记要抹掉的机密；太短的忽略。
func NewRedactor(secrets ...string) *Redactor {
	r := &Redactor{}
	for _, s := range secrets {
		r.Add(s)
	}
	return r
}

// Add 追加一个机密（例如握手之后才读到的桥令牌）。
func (r *Redactor) Add(secret string) {
	if r == nil {
		return
	}
	secret = strings.TrimSpace(secret)
	if len(secret) < minSecretLen {
		return
	}
	forms := secretForms(secret)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, form := range forms {
		r.addForm(form)
	}
	sort.SliceStable(r.secrets, func(i, j int) bool { return len(r.secrets[i]) > len(r.secrets[j]) })
}

func (r *Redactor) addForm(form string) {
	if len(form) < minSecretLen {
		return
	}
	for _, s := range r.secrets {
		if s == form {
			return
		}
	}
	r.secrets = append(r.secrets, form)
}

// secretForms 返回机密的原文与它的 JSON 转义写法（带 / 不带 HTML 转义两种），不重复。
func secretForms(secret string) []string {
	forms := []string{secret}
	add := func(s string) {
		for _, f := range forms {
			if f == s {
				return
			}
		}
		forms = append(forms, s)
	}
	if b, err := json.Marshal(secret); err == nil && len(b) >= 2 {
		add(string(b[1 : len(b)-1]))
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(secret) == nil {
		if b := bytes.TrimRight(buf.Bytes(), "\n"); len(b) >= 2 {
			add(string(b[1 : len(b)-1]))
		}
	}
	return forms
}

// String 返回抹掉机密之后的文本。
func (r *Redactor) String(s string) string {
	if r == nil || s == "" {
		return s
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, sec := range r.secrets {
		if strings.Contains(s, sec) {
			s = strings.ReplaceAll(s, sec, redactMask)
		}
	}
	return keyLikeRe.ReplaceAllString(s, redactMask)
}

// Bytes 是 String 的字节版；没有命中时原样返回（不复制）。
func (r *Redactor) Bytes(b []byte) []byte {
	if r == nil || len(b) == 0 {
		return b
	}
	out := r.String(string(b))
	if len(out) == len(b) && out == string(b) {
		return b
	}
	return []byte(out)
}

// Contains 判断文本里是否还有已登记的机密（任一写法），测试与自检用。
func (r *Redactor) Contains(s string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, sec := range r.secrets {
		if strings.Contains(s, sec) {
			return true
		}
	}
	return keyLikeRe.MatchString(s)
}
