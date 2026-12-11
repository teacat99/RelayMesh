package sdkshimver

import (
	"strings"
	"testing"
)

func TestVersionIsARecognisedFormat(t *testing.T) {
	if _, ok := parse(Version); !ok {
		t.Fatalf("Version %q 必须是 主.次.修订-p阶段 的写法，Hub 才能比较它", Version)
	}
}

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
		ok   bool
	}{
		{"0.3.0-p2", "0.3.0-p2", 0, true},
		{"0.2.0-p2", "0.3.0-p2", -1, true},
		{"0.3.0-p2", "0.2.0-p2", 1, true},
		{"0.1.0-p1", "0.2.0-p2", -1, true},
		{"0.3.0-p1", "0.3.0-p2", -1, true},
		{"0.3.1-p1", "0.3.0-p9", 1, true},  // 修订号先于阶段
		{"0.10.0-p1", "0.9.0-p1", 1, true}, // 数字比较，不是字符串比较
		{"1.0.0", "0.9.9-p9", 1, true},
		{"0.3.0", "0.3.0-p0", 0, true}, // 没有阶段后缀 = 阶段 0
		{"0.3.0-p2", "0.3.0", 1, true},
		{"dev", "0.3.0-p2", 0, false},
		{"0.3.0-p2", "", 0, false},
		{"0.3", "0.3.0-p2", 0, false},
		{"0.3.0-beta", "0.3.0-p2", 0, false},
		{"0.3.0-p2 ", "0.3.0-p2", 0, false},
		{"0000007.1.1", "0.3.0-p2", 0, false}, // 位数超限
	}
	for _, c := range cases {
		got, ok := Compare(c.a, c.b)
		if got != c.want || ok != c.ok {
			t.Errorf("Compare(%q, %q) = %d,%v；期望 %d,%v", c.a, c.b, got, ok, c.want, c.ok)
		}
	}
}

func TestCheckKeyShape(t *testing.T) {
	good := []string{
		"k",
		"crsr_0123456789abcdef",
		"a=b/c+d-e_f.g",
		strings.Repeat("k", MaxKeyBytes), // 恰好在上限上
		"密钥",                             // 非 ASCII 不拦：只拦空白与控制字符
	}
	for _, k := range good {
		if err := CheckKeyShape(k); err != nil {
			t.Errorf("%q 应该通过: %v", k, err)
		}
	}
	bad := map[string]string{
		"太长":   strings.Repeat("k", MaxKeyBytes+1),
		"中间空格": "SECRET-with space",
		"制表符":  "SECRET\twith-tab",
		"换行":   "SECRET\nsecond-line",
		"回车":   "SECRET\rwith-cr",
		"空字符":  "SECRET\x00with-nul",
		"删除符":  "SECRET\x7fwith-del",
		"前导空格": " SECRET-leading",
		"尾随换行": "SECRET-trailing\n",
	}
	for name, k := range bad {
		err := CheckKeyShape(k)
		if err == nil {
			t.Errorf("%s：应该被拒绝", name)
			continue
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s：错误文字不能带出 Key 的内容: %v", name, err)
		}
	}
}
