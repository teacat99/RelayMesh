package procstats

import (
	"bytes"
	"strconv"
)

// Stat 是 /proc/<pid>/stat 里采样关心的几个字段。
type Stat struct {
	PGRP     int
	RSSPages int64
	CPUTicks uint64 // utime + stime + cutime + cstime
}

// ParseStat 从 /proc/<pid>/stat 取 pgrp（第 5 字段）、CPU 时间（第 14~17 字段）与 rss（第 24 字段，单位页）。
// comm 字段可以含空格与括号，所以从最后一个 ')' 之后开始数。CPU 字段读不出来按 0（只是参考数据，不能让内存统计跟着失效）。
// 纯解析、不读文件，所以在所有平台上都能编译与测试。
func ParseStat(data []byte) (Stat, bool) {
	i := bytes.LastIndexByte(data, ')')
	if i < 0 || i+2 > len(data) {
		return Stat{}, false
	}
	fields := bytes.Fields(data[i+2:]) // 第 1 个是 state（整体的第 3 字段）
	if len(fields) < 22 {
		return Stat{}, false
	}
	pg, err1 := strconv.Atoi(string(fields[2]))               // 整体第 5 字段 pgrp
	rss, err2 := strconv.ParseInt(string(fields[21]), 10, 64) // 整体第 24 字段 rss
	if err1 != nil || err2 != nil {
		return Stat{}, false
	}
	var ticks uint64
	for _, idx := range []int{11, 12, 13, 14} { // 整体第 14~17 字段：utime stime cutime cstime
		if v, err := strconv.ParseUint(string(fields[idx]), 10, 64); err == nil {
			ticks += v
		}
	}
	return Stat{PGRP: pg, RSSPages: rss, CPUTicks: ticks}, true
}
