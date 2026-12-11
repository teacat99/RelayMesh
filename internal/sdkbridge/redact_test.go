package sdkbridge

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactorMasksRegisteredSecrets(t *testing.T) {
	r := NewRedactor("key_abcdefghijklmnop1234", "bridge-token-0123456789")
	in := "错误：key_abcdefghijklmnop1234 无效；Authorization: Bearer bridge-token-0123456789 结束"
	out := r.String(in)
	if strings.Contains(out, "abcdefghijklmnop") || strings.Contains(out, "bridge-token") {
		t.Fatalf("机密没抹干净：%s", out)
	}
	if want := "错误：*** 无效；Authorization: Bearer *** 结束"; out != want {
		t.Errorf("out = %q，期望 %q", out, want)
	}
	if r.Contains(out) {
		t.Errorf("抹过之后 Contains 应为 false")
	}
	if !r.Contains(in) {
		t.Errorf("原文应判为含机密")
	}
}

func TestRedactorIgnoresShortSecrets(t *testing.T) {
	r := NewRedactor("", "a", "abc", "1234567") // 都短于 8
	in := "a b c abc 1234567 完全正常的文本"
	if got := r.String(in); got != in {
		t.Errorf("太短的机密不应登记：%q", got)
	}
	r.Add("   ") // 空白
	if got := r.String(in); got != in {
		t.Errorf("空白不应登记：%q", got)
	}
}

func TestRedactorTrimsSurroundingWhitespaceBeforeRegistering(t *testing.T) {
	// 从文件 / 环境读来的机密常带换行或空格；登记的是去掉首尾空白之后的值，否则文本里的原值抹不掉。
	r := NewRedactor("  plain-secret-0123456789 \n")
	if got := r.String("a plain-secret-0123456789 b"); got != "a *** b" {
		t.Errorf("带首尾空白登记的机密应按去掉空白的值抹：%q", got)
	}
	r.Add("\tanother-secret-9876543210\r\n")
	if got := r.String("x another-secret-9876543210 y"); got != "x *** y" {
		t.Errorf("Add 同样要去掉首尾空白：%q", got)
	}
	short := NewRedactor("   abc   ") // 去掉空白之后太短
	if got := short.String("abc"); got != "abc" {
		t.Errorf("去掉空白后太短的不登记：%q", got)
	}
}

func TestRedactorMasksKeyLikeStringsWeNeverRegistered(t *testing.T) {
	r := NewRedactor()
	in := "tool output: key_ABCDEFGHIJKLMNOPQRSTUV and also key_short"
	got := r.String(in)
	if strings.Contains(got, "ABCDEFGH") {
		t.Errorf("形如 Key 的串应抹掉：%q", got)
	}
	if !strings.Contains(got, "key_short") {
		t.Errorf("太短的 key_ 前缀词不是 Key，不应抹：%q", got)
	}
	if !r.Contains("key_ABCDEFGHIJKLMNOPQRSTUV") {
		t.Errorf("形如 Key 的串应被 Contains 识别为泄漏")
	}
}

func TestRedactorLongestFirst(t *testing.T) {
	// 短的是长的前缀：先替换短的会留下长的尾巴。
	r := NewRedactor("secret-token", "secret-token-extension-xyz")
	got := r.String("x secret-token-extension-xyz y")
	if got != "x *** y" {
		t.Errorf("应整体抹成一个遮罩：%q", got)
	}
}

func TestRedactorCoversJSONEscapedForm(t *testing.T) {
	secret := `tok/with"quote+plus<angle>&amp`
	r := NewRedactor(secret)
	b, _ := json.Marshal(map[string]string{"k": secret})
	if r.Contains(string(b)) == false {
		t.Fatalf("Contains 应认得 JSON 转义的写法：%s", b)
	}
	out := r.String(string(b))
	if strings.Contains(out, "quote") || strings.Contains(out, "plus") {
		t.Errorf("JSON 转义写法的机密没抹干净：%s", out)
	}
	if !json.Valid([]byte(out)) {
		t.Errorf("抹过之后仍应是合法 JSON：%s", out)
	}
}

func TestRedactorBytesNoCopyWhenClean(t *testing.T) {
	r := NewRedactor("super-secret-value")
	clean := []byte("nothing to see here")
	if got := r.Bytes(clean); &got[0] != &clean[0] {
		t.Errorf("没有命中时应原样返回同一个切片")
	}
	if got := string(r.Bytes([]byte("a super-secret-value b"))); got != "a *** b" {
		t.Errorf("Bytes = %q", got)
	}
}

func TestRedactorNilSafe(t *testing.T) {
	var r *Redactor
	r.Add("whatever-secret-value")
	if r.String("abc") != "abc" || r.Contains("abc") || string(r.Bytes([]byte("abc"))) != "abc" {
		t.Errorf("nil Redactor 应是空操作")
	}
}

func TestRedactorAddAfterConstruction(t *testing.T) {
	r := NewRedactor()
	r.Add("late-bridge-token-9999")
	r.Add("late-bridge-token-9999") // 重复登记无副作用
	if got := r.String("t=late-bridge-token-9999"); got != "t=***" {
		t.Errorf("后加的机密应生效：%q", got)
	}
}
