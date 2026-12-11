package config

import "testing"

// 模型运行记录的存储与保护开关（#329）：缺省值与解析规则。

func TestRecordProtectionDefaults(t *testing.T) {
	t.Setenv("RELAYMESH_TERMINAL_RUN_MAX", "")
	t.Setenv("RELAYMESH_RECORD_ENCRYPT", "")
	t.Setenv("RELAYMESH_RECORD_KEY", "")
	cfg := LoadWithMode("serve")
	if cfg.TerminalRunMax != DefaultTerminalRunMax || DefaultTerminalRunMax != 100000 {
		t.Errorf("条数上限缺省应是 100000，得到 %d", cfg.TerminalRunMax)
	}
	if cfg.RecordEncrypt {
		t.Error("加密开关缺省必须是关")
	}
	if cfg.RecordKey != "" {
		t.Errorf("密钥缺省为空，得到 %q", cfg.RecordKey)
	}
}

func TestTerminalRunMaxParsing(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{"", DefaultTerminalRunMax},
		{"0", 0}, // 0 = 不限
		{"5000", 5000},
		{" 250 ", 250},
		{"-1", DefaultTerminalRunMax},   // 负数当作写错，按缺省处理
		{"lots", DefaultTerminalRunMax}, // 无法解析：按缺省处理
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			t.Setenv("RELAYMESH_TERMINAL_RUN_MAX", tc.raw)
			if got := LoadWithMode("serve").TerminalRunMax; got != tc.want {
				t.Fatalf("RELAYMESH_TERMINAL_RUN_MAX=%q → %d，期望 %d", tc.raw, got, tc.want)
			}
		})
	}
}

func TestRecordEncryptSwitchParsing(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, "0": false, "no": false, "garbage": false, "on": true, "1": true, "true": true, "YES": true} {
		t.Setenv("RELAYMESH_RECORD_ENCRYPT", raw)
		if got := LoadWithMode("serve").RecordEncrypt; got != want {
			t.Errorf("RELAYMESH_RECORD_ENCRYPT=%q → %v，期望 %v", raw, got, want)
		}
	}
	t.Setenv("RELAYMESH_RECORD_KEY", "c29tZS1iYXNlNjQ=")
	if got := LoadWithMode("serve").RecordKey; got != "c29tZS1iYXNlNjQ=" {
		t.Errorf("密钥应原样带出供 recordkey 解析，得到 %q", got)
	}
}
