package sdkbridge

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestKbToMB(t *testing.T) {
	for _, tc := range []struct{ kb, want int64 }{
		{-5, 0}, {0, 0}, {1, 1}, {1023, 1}, {1024, 1}, {1025, 2}, {2048, 2}, {1536 * 1024, 1536}, {1536*1024 + 1, 1537},
	} {
		if got := kbToMB(tc.kb); got != tc.want {
			t.Errorf("kbToMB(%d) = %d，想要 %d", tc.kb, got, tc.want)
		}
	}
}

func TestStatsLineShape(t *testing.T) {
	tr := NewTranslator(TranslatorConfig{SessionID: "agent-1", Redact: NewRedactor()})
	line := tr.StatsLine(StatsSample{At: time.UnixMilli(1700000000123), RSSKB: 300<<10 + 1, Procs: 4, CPUPct: 12.34, PeakKB: 512 << 10})
	if strings.HasSuffix(string(line), "\n") {
		t.Errorf("行尾不该带换行（由 writeLine 加）：%q", line)
	}
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatalf("资源行不是合法 JSON：%v\n%s", err, line)
	}
	want := map[string]any{
		"type": "system", "subtype": "rm_stats", "session_id": "agent-1",
		"t": float64(1700000000123), "rss_mb": float64(301), "procs": float64(4), "cpu_pct": 12.3, "peak_mb": float64(512),
	}
	if len(m) != len(want) {
		t.Errorf("字段数不对：%v", m)
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("字段 %s = %v（%T），想要 %v", k, m[k], m[k], v)
		}
	}
	// CPU 占用只保留一位小数。
	var m2 map[string]any
	_ = json.Unmarshal(tr.StatsLine(StatsSample{At: time.UnixMilli(1), CPUPct: 99.96}), &m2)
	if m2["cpu_pct"] != 100.0 {
		t.Errorf("99.96 应四舍五入成 100.0：%v", m2["cpu_pct"])
	}
}

// 资源行的字节是 Hub 解析器与主机日志里的契约（#407 起垫片与会话守护进程共用 procstats.Line）：字段名、顺序、取整都钉死。
func TestStatsLineGolden(t *testing.T) {
	tr := NewTranslator(TranslatorConfig{SessionID: "agent-1", Redact: NewRedactor()})
	got := string(tr.StatsLine(StatsSample{At: time.UnixMilli(1700000000123), RSSKB: 300<<10 + 1, Procs: 4, CPUPct: 12.34, PeakKB: 512 << 10}))
	const want = `{"type":"system","subtype":"rm_stats","session_id":"agent-1","t":1700000000123,"rss_mb":301,"procs":4,"cpu_pct":12.3,"peak_mb":512}`
	if got != want {
		t.Errorf("资源行变了：\n got %s\nwant %s", got, want)
	}
	// 垫片的采样没有会话存储大小：行里不该出现 store_mb。
	if strings.Contains(got, "store_mb") {
		t.Errorf("垫片的资源行不该带 store_mb：%s", got)
	}
}

// 资源行与 result 的 peak_mb 经过同一个脱敏口子，但它们不含任何运行内容；这里只确认「有数据才带」。
func TestResultLinePeak(t *testing.T) {
	for _, tc := range []struct {
		name   string
		peakKB int64
		want   float64 // 0 = 不该有这个字段
	}{
		{"没有数据不带", 0, 0},
		{"负数不带", -1, 0},
		{"不足 1 MB 记 1", 300, 1},
		{"整数 MB", 2048, 2},
		{"向上取整", 1500, 2},
	} {
		tr := NewTranslator(TranslatorConfig{SessionID: "agent-1", Redact: NewRedactor()})
		var m map[string]any
		if err := json.Unmarshal(tr.ResultLine(Outcome{Status: StatusFinished, PeakKB: tc.peakKB}), &m); err != nil {
			t.Fatal(err)
		}
		got, has := m["peak_mb"]
		if tc.want == 0 {
			if has {
				t.Errorf("%s：不该有 peak_mb：%v", tc.name, got)
			}
			continue
		}
		if got != tc.want {
			t.Errorf("%s：peak_mb = %v，想要 %v", tc.name, got, tc.want)
		}
	}
}
