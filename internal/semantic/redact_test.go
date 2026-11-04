package semantic

import (
	"strings"
	"testing"
)

// 每一项：原文、必须从结果里消失的秘密片段。
var redactPositives = []struct {
	name, in, secret string
}{
	{"私钥块", "前文\n-----BEGIN RSA PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\nabcdefghijklmnop\n-----END RSA PRIVATE KEY-----\n后文", "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC"},
	{"私钥块没有结尾", "x -----BEGIN PRIVATE KEY-----\nAAAABBBBCCCCDDDDEEEE", "AAAABBBBCCCCDDDDEEEE"},
	{"sk 令牌", "key is sk-abcdefghijklmnopqrstuvwx ok", "sk-abcdefghijklmnopqrstuvwx"},
	{"sk 令牌带横线", "sk-proj-AbCdEfGh_1234567890-xyz", "AbCdEfGh_1234567890-xyz"},
	{"AWS 访问密钥", "id AKIAIOSFODNN7EXAMPLE end", "AKIAIOSFODNN7EXAMPLE"},
	{"GitHub 令牌", "ghp_abcdefghijklmnopqrstuvwxyz0123456789 用于推送", "ghp_abcdefghijklmnopqrstuvwxyz0123456789"},
	{"GitHub 细粒度令牌", "github_pat_11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz", "11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz"},
	{"Slack 令牌", "xoxb-1234567890-abcdefghijkl", "1234567890-abcdefghijkl"},
	{"Google 密钥", "AIzaSyA-1234567890abcdefghijklmnopqrstuv", "AIzaSyA-1234567890abcdefghijklmnopqrstuv"},
	{"JWT", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk 结束", "eyJzdWIiOiIxMjM0NTY3ODkwIn0"},
	{"Bearer 头", "Authorization: Bearer abcdefghijklmnop1234567890", "abcdefghijklmnop1234567890"},
	{"Basic 头", "Authorization: Basic dXNlcjpwYXNzd29yZDEyMzQ1Ng==", "dXNlcjpwYXNzd29yZDEyMzQ1Ng=="},
	{"URL 里的口令", "连接 postgres://admin:S3cr3tPassw0rd@db.example.com:5432/app", "S3cr3tPassw0rd"},
	{"长十六进制", "key " + strings.Repeat("a1b2c3d4", 8) + " end", strings.Repeat("a1b2c3d4", 8)},
	{"password 赋值", "password: hunter22222", "hunter22222"},
	{"password 等号带引号", `PASSWORD="correct-horse-battery"`, "correct-horse-battery"},
	{"api_key 赋值", "api_key = ABCDEF123456", "ABCDEF123456"},
	{"access-token 赋值", "access-token: tok_live_123456", "tok_live_123456"},
	{"中文密码", "数据库密码：Abc12345xyz，别外传", "Abc12345xyz"},
	{"中文令牌全角冒号", "令牌：zxcvbnm1234", "zxcvbnm1234"},
}

func TestRedactRemovesCredentials(t *testing.T) {
	for _, c := range redactPositives {
		got := Redact(c.in)
		if strings.Contains(got, c.secret) {
			t.Errorf("%s：秘密还在结果里\n  原文: %q\n  结果: %q", c.name, c.in, got)
		}
		if !strings.Contains(got, Redacted) {
			t.Errorf("%s：结果里没有隐去标记：%q", c.name, got)
		}
	}
}

func TestRedactKeepsOrdinaryText(t *testing.T) {
	keep := []string{
		"这是一段普通的说明文字，没有任何凭据。",
		"提交 8db4140c1f2e3d4c5b6a79881726354433221100 修了一个问题", // 40 位 git 提交号不是密钥
		"token: 1000",
		"max_tokens: 1000000",
		"tokenizer: gpt",
		"token_budget=1000000",
		"password 是一个常见词，password policy 说明",
		"访问 https://relaymesh.example.com/docs/search 查看",
		"sk-short",
		"ghp_short",
		"AKIA 开头但不够长 AKIA123",
		"代码里的 secretary: boss",
		"版本 v2.1.0-dev-20261027-fc65c61b 已上线",
		"路径 /opt/1panel/docker/compose/relaymesh/backups/relaymesh-20261027-012328.db",
	}
	for _, in := range keep {
		if got := Redact(in); got != in {
			t.Errorf("普通文本被改动了：\n  原文: %q\n  结果: %q", in, got)
		}
	}
}

func TestRedactKeepsTheKeyName(t *testing.T) {
	got := Redact("password: hunter22222")
	if !strings.HasPrefix(got, "password: ") {
		t.Fatalf("键名与分隔符应保留，只隐去值：%q", got)
	}
	got = Redact("连接 postgres://admin:S3cr3tPassw0rd@db.example.com/app")
	if !strings.Contains(got, "postgres://admin:"+Redacted+"@db.example.com/app") {
		t.Fatalf("URL 里只该隐去口令：%q", got)
	}
}

func TestRedactIsIdempotent(t *testing.T) {
	var corpus []string
	for _, c := range redactPositives {
		corpus = append(corpus, c.in)
	}
	corpus = append(corpus, "普通文字", "", "password: "+Redacted, "token="+Redacted+"abc", strings.Repeat("sk-", 10))
	for _, in := range corpus {
		once := Redact(in)
		twice := Redact(once)
		if once != twice {
			t.Errorf("不幂等：\n  一次: %q\n  两次: %q", once, twice)
		}
	}
}

func TestCleanIsIdempotentAndStable(t *testing.T) {
	corpus := []string{
		"a\r\nb\rc\n\n\n\nd   \n  e\t\tf",
		"零宽\u200b字符\ufeff与\u2060控制\x00\x01字符",
		"sk-abcdefghijklmnopqrstuvwx\nmore\n\n\npassword: hunter22222\n",
		"  前后空白  ",
		"",
	}
	for _, in := range corpus {
		once := Clean(in)
		if twice := Clean(once); once != twice {
			t.Errorf("Clean 不幂等：%q → %q → %q", in, once, twice)
		}
	}
}

func TestCleanDoesNotCreateSecretsByRemovingZeroWidth(t *testing.T) {
	// 零宽字符把令牌隔开：去掉零宽字符之后它就成了完整令牌，必须在隐去之前先归一化。
	in := "sk-abcdefgh\u200bijklmnopqrstuvwx"
	got := Clean(in)
	if strings.Contains(got, "ijklmnopqrstuvwx") {
		t.Fatalf("零宽字符隔开的令牌没有被隐去：%q", got)
	}
}
