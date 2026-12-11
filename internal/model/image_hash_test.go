package model

import (
	"strings"
	"testing"
)

// 图片内容哈希是不可变访问链接、ETag 与（#366 起）匿名取图凭据的共同根基，算法一旦变动，库里已存的哈希与已发出的链接都会失效，
// 所以这里用固定向量钉死：对 Base64 正文文本（去掉 data:…, 前缀与首尾空白）取 SHA-256 的前 8 字节，十六进制。
func TestImageContentHash_GoldenVectors(t *testing.T) {
	// sha256("abc") = ba7816bf 8f01cfea 414140de 5dae2223 b00361a3 96177a9c b410ff61 f20015ad
	const abc = "ba7816bf8f01cfea"
	cases := map[string]string{
		"abc":                             abc,
		"  abc \n":                        abc,
		"data:image/png;base64,abc":       abc,
		"data:image/svg+xml;base64,abc\n": abc,
		"":                                "",
		"   \n\t":                         "",
	}
	for in, want := range cases {
		if got := ImageContentHash(in); got != want {
			t.Errorf("ImageContentHash(%q) = %q，期望 %q", in, got, want)
		}
	}
	if got := ImageContentHash("abd"); got == abc {
		t.Errorf("不同正文不能得到同一个哈希")
	}
}

func TestSessionImageContentHash_PrefersStoredHash(t *testing.T) {
	if got := (SessionImage{Data: "abc"}).ContentHash(); got != "ba7816bf8f01cfea" {
		t.Errorf("没存哈希时应按正文现算，实际 %q", got)
	}
	if got := (SessionImage{Data: "abc", Hash: "  feedfacecafe0123 "}).ContentHash(); got != "feedfacecafe0123" {
		t.Errorf("存了合格的哈希就用存的（去掉首尾空白），实际 %q", got)
	}
	if got := (SessionImage{}).ContentHash(); got != "" {
		t.Errorf("既没哈希也没正文应返回空串，实际 %q", got)
	}
	// 网页端上传时自带的哈希是客户端自报的：形状不合格（太短、带怪字符）的存值被忽略，按正文现算，不留弱凭据。
	for _, weak := range []string{"a", "h-kA", "1234567", "has space 12345", "../../etc/x1"} {
		if got := (SessionImage{Data: "abc", Hash: weak}).ContentHash(); got != "ba7816bf8f01cfea" {
			t.Errorf("存值 %q 形状不合格，应忽略并按正文现算，实际 %q", weak, got)
		}
	}
	// 存值不合格、又没有正文可算：返回空串（链接因此不带凭据，匿名访问者取不到）。
	if got := (SessionImage{Hash: "a"}).ContentHash(); got != "" {
		t.Errorf("存值不合格且没有正文时应返回空串，实际 %q", got)
	}
}

func TestPlausibleImageHash(t *testing.T) {
	ok := []string{"0123456789abcdef", "ABCDEF01", "a_b-c_d-", strings.Repeat("f", 64), "4fzyo82mvyq"}
	bad := []string{"", "abc", "1234567", strings.Repeat("a", 65), "0123456 89abcdef", "../../../x", "0123456%00", "0123456789abcdef\n", "哈希哈希哈希哈希", "0123456789abcde/", " 0123456789abcdef"}
	for _, s := range ok {
		if !PlausibleImageHash(s) {
			t.Errorf("%q 形状合法，应能当取图凭据", s)
		}
	}
	for _, s := range bad {
		if PlausibleImageHash(s) {
			t.Errorf("%q 形状不合法，不能当取图凭据", s)
		}
	}
}

func TestBuildSessionImageRelativeURL(t *testing.T) {
	if got := BuildSessionImageRelativeURL("sess-1", 2, "abcd1234abcd1234"); got != "/api/v1/sessions/sess-1/images/2?hash=abcd1234abcd1234" {
		t.Errorf("带哈希的链接不对: %s", got)
	}
	if got := BuildSessionImageRelativeURL("inbox-9", 0, "  "); got != "/api/v1/sessions/inbox-9/images/0" {
		t.Errorf("哈希为空白时不应拼出 ?hash=: %s", got)
	}
}
