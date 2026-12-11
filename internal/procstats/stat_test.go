package procstats

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func statLine(comm string, pgrp int, rss int64) []byte {
	fields := make([]string, 50)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = "S"
	fields[2] = strconv.Itoa(pgrp)
	fields[21] = strconv.FormatInt(rss, 10)
	return []byte(fmt.Sprintf("99 (%s) %s\n", comm, strings.Join(fields, " ")))
}

func TestParseStat(t *testing.T) {
	for _, comm := range []string{"bash", "a b", "x) S 1 (y", "", "((("} {
		st, ok := ParseStat(statLine(comm, 4321, 2048))
		if !ok || st.PGRP != 4321 || st.RSSPages != 2048 {
			t.Errorf("comm=%q：%+v ok=%v（comm 里的括号与空格不能带偏字段）", comm, st, ok)
		}
	}
	for name, data := range map[string][]byte{
		"empty":      nil,
		"no-paren":   []byte("99 bash S 1 2 3"),
		"too-short":  []byte("99 (bash) S 1 2 3 4"),
		"bad-number": []byte("99 (bash) S 1 x 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24"),
	} {
		if _, ok := ParseStat(data); ok {
			t.Errorf("%s 应该解析失败", name)
		}
	}
}

// statLineCPU 造一行带 CPU 时间的 /proc/<pid>/stat：utime / stime / cutime / cstime 是整体第 14~17 字段；
// 它们两侧的字段（第 13、18）填上一个很大的数，数错一位合计就会变。
func statLineCPU(comm string, pgrp int, rss int64, utime, stime, cutime, cstime uint64) []byte {
	fields := make([]string, 50)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = "S"
	fields[2] = strconv.Itoa(pgrp)
	fields[10] = "700000" // 整体第 13 字段 cmajflt：不是 CPU 时间
	fields[11] = strconv.FormatUint(utime, 10)
	fields[12] = strconv.FormatUint(stime, 10)
	fields[13] = strconv.FormatUint(cutime, 10)
	fields[14] = strconv.FormatUint(cstime, 10)
	fields[15] = "900000" // 整体第 18 字段 priority：不是 CPU 时间
	fields[21] = strconv.FormatInt(rss, 10)
	return []byte(fmt.Sprintf("99 (%s) %s\n", comm, strings.Join(fields, " ")))
}

func TestParseStatCPUTicks(t *testing.T) {
	for _, comm := range []string{"bash", "a b", "x) S 1 (y"} {
		// 四个量级不同：缺哪个、串到哪个都会让合计变样。
		st, ok := ParseStat(statLineCPU(comm, 7, 100, 1, 10, 100, 1000))
		if !ok || st.PGRP != 7 || st.RSSPages != 100 || st.CPUTicks != 1111 {
			t.Errorf("comm=%q：%+v ok=%v，想要 pgrp=7 rss=100 cpuTicks=1111", comm, st, ok)
		}
	}
	// CPU 字段读不出来（比如内核给了负的 cutime）：按 0 算，内存与进程组照常解析。
	data := statLineCPU("p", 8, 50, 5, 5, 40, 0)
	tokens := strings.Fields(string(data)) // [0]=pid [1]=(p) [2]=state(整体第 3 字段)，所以整体第 N 字段在下标 N-1
	if tokens[16-1] != "40" {              // 整体第 16 字段是 cutime
		t.Fatalf("测试自己的下标算错了：%v", tokens[:20])
	}
	tokens[16-1] = "-3"
	st, ok := ParseStat([]byte(strings.Join(tokens, " ") + "\n"))
	if !ok || st.PGRP != 8 || st.RSSPages != 50 || st.CPUTicks != 10 {
		t.Errorf("坏的 cutime 只该被当成 0（别的字段照常）：%+v ok=%v", st, ok)
	}
}
