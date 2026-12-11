package guiwake

import (
	"encoding/json"
	"os"
	"sort"
	"testing"
	"time"
)

// 真机核对用的转储（#324 / Q265 a）：只在设置了环境变量 RM_PROC_DUMP=<输出文件> 时运行，平时（含 CI）直接跳过。
//
// 它回答的是 proc_real_test.go 回答不了的问题：在一台「真实在用、开着 Cursor」的 Windows / macOS 主机上，
// 读取器能不能读到 Cursor 进程树的命令行（调试端口开关）、启动时间、累计 CPU 与内存，读不到的有多少。
// 做法：用读取器读一份本机进程快照，把「命令行里带着调试端口开关」的进程按读取器自己的口径（pickTree）分成一棵棵进程树，
// 连同读取覆盖率与耗时一起输出成 JSON，再拿去与 PowerShell 的 Get-CimInstance Win32_Process 对同一批进程逐项对照。
//
// 只输出 pid / ppid / 启动时刻 / 累计 CPU / 内存字节数 / 调试端口号 与一份覆盖率统计：没有进程名、路径与任何别的参数
// （读取器本来就只留下调试端口号这一个命令行事实，见 RawProc）。只读进程表，不连任何调试端口，不碰任何窗口。

type dumpRow struct {
	PID       int    `json:"pid"`
	PPID      int    `json:"ppid"`
	Start     string `json:"start"` // UTC，RFC 3339（读不到为空）
	CPUMs     int64  `json:"cpu_ms"`
	RSSBytes  uint64 `json:"rss_bytes"`
	DebugPort int    `json:"debug_port,omitempty"`
}

type dumpTree struct {
	Port  int       `json:"port"`
	State string    `json:"state"` // running / not_found / ambiguous（与 probe 返回的状态同一套）
	Rows  []dumpRow `json:"rows"`
}

type dumpReport struct {
	ReadMs        int64      `json:"read_ms"`         // 读一份进程快照花了多久
	Total         int        `json:"total"`           // 读到的进程数
	StartUnread   int        `json:"start_unread"`    // 启动时刻读不到的进程数
	CPUZero       int        `json:"cpu_zero"`        // 累计 CPU 为 0 的进程数（含读不到的与真为 0 的）
	RSSZero       int        `json:"rss_zero"`        // 内存为 0 的进程数（含读不到的与真为 0 的）
	WithDebugPort int        `json:"with_debug_port"` // 命令行里读到调试端口开关的进程数
	Trees         []dumpTree `json:"trees"`
}

func TestRealDumpCursorTree(t *testing.T) {
	out := os.Getenv("RM_PROC_DUMP")
	if out == "" {
		t.Skip("没有设置 RM_PROC_DUMP：这是真机核对用的转储，平时不跑")
	}
	began := time.Now()
	procs := listRealProcs(t)
	rep := dumpReport{ReadMs: time.Since(began).Milliseconds(), Total: len(procs), Trees: []dumpTree{}}

	ports := map[int]bool{}
	for _, p := range procs {
		if p.Start.IsZero() {
			rep.StartUnread++
		}
		if p.CPU == 0 {
			rep.CPUZero++
		}
		if p.RSS == 0 {
			rep.RSSZero++
		}
		if p.DebugPort > 0 {
			rep.WithDebugPort++
			ports[p.DebugPort] = true
		}
	}
	var sorted []int
	for port := range ports {
		sorted = append(sorted, port)
	}
	sort.Ints(sorted)
	for _, port := range sorted {
		tree, state := pickTree(procs, port)
		tr := dumpTree{Port: port, State: state, Rows: []dumpRow{}}
		for _, p := range tree {
			row := dumpRow{PID: p.PID, PPID: p.PPID, CPUMs: p.CPU.Milliseconds(), RSSBytes: p.RSS, DebugPort: p.DebugPort}
			if !p.Start.IsZero() {
				row.Start = p.Start.UTC().Format(time.RFC3339Nano)
			}
			tr.Rows = append(tr.Rows, row)
		}
		rep.Trees = append(rep.Trees, tr)
	}

	pretty, err := json.MarshalIndent(rep, "", " ")
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if err := os.WriteFile(out, pretty, 0o600); err != nil {
		t.Fatalf("写 %s 失败：%v", out, err)
	}
	compact, _ := json.Marshal(rep)
	t.Logf("RM-PROC-DUMP %s", compact)
	t.Logf("读到 %d 个进程（%d ms）；启动时刻读不到 %d、CPU 为 0 %d、内存为 0 %d；带调试端口开关的 %d 个，分成 %d 棵树", rep.Total, rep.ReadMs, rep.StartUnread, rep.CPUZero, rep.RSSZero, rep.WithDebugPort, len(rep.Trees))
}
