package capsule

import "testing"

func TestSameCommit(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"57bb6d1", "57bb6d1", true},
		{"57BB6D1", "57bb6d1", true},
		{" 57bb6d1 ", "57bb6d1", true},
		{"57bb6d1", "57bb6d1a2b3c4d5e6f708192a3b4c5d6e7f80912", true}, // 短哈希是全哈希的前缀
		{"57bb6d1a2b3c4d5e6f708192a3b4c5d6e7f80912", "57bb6d1", true}, // 反过来也算
		{"57bb6d1", "57bb6d2", false},
		{"57bb6d1", "a57bb6d", false}, // 只按前缀，不按子串
		{"", "57bb6d1", false},
		{"57bb6d1", "", false},
		{"", "", false}, // 都没有锚点不能算「相同」
		{"   ", "57bb6d1", false},
	}
	for _, c := range cases {
		if got := SameCommit(c.a, c.b); got != c.want {
			t.Errorf("SameCommit(%q, %q) = %v，期望 %v", c.a, c.b, got, c.want)
		}
	}
}

func TestShortCommit(t *testing.T) {
	cases := map[string]string{
		"57bb6d1a2b3c4d5e6f708192a3b4c5d6e7f80912": "57bb6d1",
		"57bb6d1":        "57bb6d1",
		"abc":            "abc",
		"":               "",
		"  abcdef0123  ": "abcdef0",
	}
	for in, want := range cases {
		if got := ShortCommit(in); got != want {
			t.Errorf("ShortCommit(%q) = %q，期望 %q", in, got, want)
		}
	}
}
