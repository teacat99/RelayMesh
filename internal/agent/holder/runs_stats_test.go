//go:build !windows

package holder

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/procstats"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 运行的资源采样（#407）：守护进程在 Hub 要求的 CLI 运行里往 stdout 的行边界注入 system/rm_stats 行。

const (
	testSessionID = "0dfb4622-a68a-4298-ac54-7f258b41c4cd"
	initLine      = `{"type":"system","subtype":"init","session_id":"` + testSessionID + `","cwd":"/tmp"}`
	resultLine    = `{"type":"result","subtype":"success","is_error":false}`
)

// lockedBuf 是并发安全的下游。
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newTestStatsStdout() (*statsStdout, *lockedBuf) {
	down := &lockedBuf{}
	return newStatsStdout(down), down
}

func mustWrite(t *testing.T, w interface{ Write([]byte) (int, error) }, s string) {
	t.Helper()
	if n, err := w.Write([]byte(s)); err != nil || n != len(s) {
		t.Fatalf("Write(%q) = %d, %v", s, n, err)
	}
}

const statsRow = `{"type":"system","subtype":"rm_stats","session_id":"x","t":1,"rss_mb":1,"procs":1,"cpu_pct":0,"peak_mb":1}`

func statsRowN(n int) []byte {
	return []byte(strings.Replace(statsRow, `"procs":1`, fmt.Sprintf(`"procs":%d`, n), 1))
}

// 没有注入时，下游收到的字节与写入的一模一样（包住 stdout 不能改变输出）。
func TestStatsStdoutPassesThroughUnchanged(t *testing.T) {
	s, down := newTestStatsStdout()
	in := initLine + "\n" + `{"type":"assistant","message":"héllo 你好"}` + "\n" + "par" + "tial" + "\n\n" + `{"type":"result"` + `,"x":1}` + "\n" + "tail without newline"
	for _, chunk := range []string{in[:7], in[7:20], in[20:21], in[21:]} {
		mustWrite(t, s, chunk)
	}
	if got := down.String(); got != in {
		t.Errorf("输出被改了：\n got %q\nwant %q", got, in)
	}
}

func TestStatsStdoutInjectsOnlyAfterInitAndOnLineBoundaries(t *testing.T) {
	s, down := newTestStatsStdout()
	// 第一行还没来：不知道是不是 stream-json，先挂起，什么都不写。
	if !s.inject(statsRowN(1)) {
		t.Fatal("第一行之前的注入应当被接受（挂起）")
	}
	if down.String() != "" {
		t.Fatalf("init 之前不该写任何东西：%q", down.String())
	}
	// 第一行收完整、确认是 init：挂起的那一行紧跟着写出去。
	mustWrite(t, s, initLine+"\n")
	want := initLine + "\n" + string(statsRowN(1)) + "\n"
	if got := down.String(); got != want {
		t.Fatalf("init 之后应写出挂起的行：\n got %q\nwant %q", got, want)
	}
	// 在行边界上：立即写。
	s.inject(statsRowN(2))
	want += string(statsRowN(2)) + "\n"
	if got := down.String(); got != want {
		t.Fatalf("行边界上应立即写：\n got %q\nwant %q", got, want)
	}
	// 行写到一半：只挂起，只留最新一行，下一个行边界才写。
	mustWrite(t, s, `{"type":"assistant","message":"hel`)
	s.inject(statsRowN(3))
	s.inject(statsRowN(4))
	if got := down.String(); got != want+`{"type":"assistant","message":"hel` {
		t.Fatalf("行中间不能插进去：%q", got)
	}
	// 又来了一段、仍然停在行中间：挂起的行继续等，不能因为「又有一次 Write」就写出去。
	mustWrite(t, s, `lo wor`)
	if got := down.String(); got != want+`{"type":"assistant","message":"hello wor` {
		t.Fatalf("仍在行中间时挂起的行不能写：%q", got)
	}
	mustWrite(t, s, `ld"}`+"\n")
	want += `{"type":"assistant","message":"hello world"}` + "\n" + string(statsRowN(4)) + "\n"
	if got := down.String(); got != want {
		t.Fatalf("行写完后应写出最新的一行（3 被 4 顶掉）：\n got %q\nwant %q", got, want)
	}
	if strings.Contains(down.String(), `"procs":3`) {
		t.Errorf("被顶掉的挂起行不该出现")
	}
}

// 采样早于 init 行（慢机器 / CLI 启动慢）：那一拍先挂起，init 一到再写出。行在写出的那一刻才渲染，
// 所以带着 init 里的对话编号，而不是采样时还不知道的空串（公开库 CI 的慢机器上，这让「每一行都带编号」的集成用例偶发失败）。
func TestStatsStdoutPendingSampleCarriesSessionIDOnceInitArrives(t *testing.T) {
	s, down := newTestStatsStdout()
	smp := procstats.Sample{At: time.UnixMilli(1_700_000_000_000), RSSKB: 64 << 10, PeakKB: 64 << 10, Procs: 2, CPUPct: 12.5}
	if !s.injectSampleAt(smp) {
		t.Fatal("第一行之前的采样应被接受（挂起）")
	}
	if down.String() != "" {
		t.Fatalf("init 之前不该写任何东西：%q", down.String())
	}
	s.setStoreMB(7) // 写出时取「此刻已知」的存储大小
	mustWrite(t, s, initLine+"\n")
	lines := strings.Split(strings.TrimSuffix(down.String(), "\n"), "\n")
	if len(lines) != 2 || lines[0] != initLine {
		t.Fatalf("init 之后应紧跟着写出挂起的那一行：%q", down.String())
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &row); err != nil {
		t.Fatalf("rm_stats 行不是合法 JSON：%q（%v）", lines[1], err)
	}
	if row["session_id"] != testSessionID {
		t.Errorf("挂起的采样写出时应带上 init 里的对话编号：%v", row)
	}
	if row["store_mb"] != float64(7) {
		t.Errorf("挂起的采样写出时应带上此刻已知的存储大小：%v", row)
	}
	if row["t"] != float64(smp.At.UnixMilli()) || row["procs"] != float64(2) || row["rss_mb"] != float64(64) {
		t.Errorf("行里应是采样本身的数据（采样时刻、进程数、内存）：%v", row)
	}
	if got := s.lastWrote(); !got.Equal(smp.At) {
		t.Errorf("写出挂起的采样后，「最近写出的资源行」应记为采样时刻 %v，得到 %v（收尾行靠它判断最近一次采样写过没有）", smp.At, got)
	}
	// 已经在行首、init 也过了：下一拍立即写出，同样记下采样时刻、带着编号。
	smp2 := smp
	smp2.At, smp2.Procs = smp.At.Add(time.Second), 3
	s.injectSampleAt(smp2)
	lines = strings.Split(strings.TrimSuffix(down.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.Contains(lines[2], `"procs":3`) || !strings.Contains(lines[2], `"session_id":"`+testSessionID+`"`) {
		t.Fatalf("行首上的采样应立即写出并带着编号：%q", down.String())
	}
	if got := s.lastWrote(); !got.Equal(smp2.At) {
		t.Errorf("立即写出的采样也要记下采样时刻 %v，得到 %v", smp2.At, got)
	}
	// init 的编号不合格时（行里 session_id 为空串）仍然照常写：不因为没有编号而丢行。
	s2, down2 := newTestStatsStdout()
	s2.injectSampleAt(smp)
	bad, _ := json.Marshal(map[string]string{"type": "system", "subtype": "init", "session_id": "../bad"})
	mustWrite(t, s2, string(bad)+"\n")
	if got := strings.Count(down2.String(), "\n"); got != 2 || !strings.Contains(down2.String(), `"session_id":""`) {
		t.Errorf("编号不合格也要写出这一行（编号为空串）：%q", down2.String())
	}
}

func TestStatsStdoutStopsAfterResultLine(t *testing.T) {
	s, down := newTestStatsStdout()
	mustWrite(t, s, initLine+"\n")
	// result 行分两段到：整行收完才算；挂起的行不能排到它后面。
	mustWrite(t, s, `{"type":"result",`)
	s.inject(statsRowN(7)) // 行中间：挂起
	mustWrite(t, s, `"subtype":"success"}`+"\n")
	if got, want := down.String(), initLine+"\n"+`{"type":"result","subtype":"success"}`+"\n"; got != want {
		t.Fatalf("result 必须是最后一行：\n got %q\nwant %q", got, want)
	}
	if s.inject(statsRowN(8)) {
		t.Errorf("result 之后的注入应返回 false（循环据此退出）")
	}
	mustWrite(t, s, "late output\n") // 之后的输出照常交给下游
	if got := down.String(); !strings.HasSuffix(got, "late output\n") || strings.Contains(got, "rm_stats") {
		t.Errorf("result 之后不该有 rm_stats：%q", got)
	}
}

// 同一次 Write 里就带着 result：挂起的行（比 result 早采到的）也不再补写。
func TestStatsStdoutResultInSameChunkDropsPending(t *testing.T) {
	s, down := newTestStatsStdout()
	mustWrite(t, s, initLine+"\n")
	mustWrite(t, s, `{"type":"assistant"`)
	s.inject(statsRowN(1)) // 挂起
	mustWrite(t, s, `}`+"\n"+resultLine+"\n")
	if got := down.String(); strings.Contains(got, "rm_stats") || !strings.HasSuffix(got, resultLine+"\n") {
		t.Errorf("result 一到挂起的行就作废，result 仍是最后一行：%q", got)
	}
}

// ---- 收尾行：运行结束时补写最近一次采样（#407） ----

func newTestRunStats() (*runStats, *lockedBuf) {
	down := &lockedBuf{}
	return newRunStats(down), down
}

func sampleAt(base time.Time, secs, procs int) procstats.Sample {
	return procstats.Sample{At: base.Add(time.Duration(secs) * time.Second), RSSKB: 64 << 10, Procs: procs, CPUPct: 1.5, PeakKB: 128 << 10}
}

func splitOut(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }

// 收尾行是最近一次、还没写过的采样：接在 result 之后，是整份输出的最后一行；CLI 自己的行一个字节不动；收尾之后不再写。
func TestRunStatsClosingRowFollowsResult(t *testing.T) {
	rs, down := newTestRunStats()
	base := time.Unix(1_700_000_000, 0)
	mustWrite(t, rs.out, initLine+"\n")
	s1 := sampleAt(base, 5, 3)
	rs.noteSample(s1)
	rs.out.injectAt(procstats.Line(s1, testSessionID), s1.At) // 周期性的一行：写出去了
	mustWrite(t, rs.out, `{"type":"assistant"}`+"\n"+resultLine+"\n")
	s2 := sampleAt(base, 12, 4) // 比上一行新、没写过（result 之后循环已经退出了）
	s2.PeakKB = 256 << 10
	rs.noteSample(s2)
	rs.out.setStoreMB(37)
	rs.stop()

	lines := splitOut(down.String())
	var own []string
	var rows []map[string]any
	for _, l := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("输出里有不是 JSON 的行：%q", l)
		}
		if m["subtype"] == "rm_stats" {
			rows = append(rows, m)
			continue
		}
		own = append(own, l)
	}
	if want := []string{initLine, `{"type":"assistant"}`, resultLine}; strings.Join(own, "\n") != strings.Join(want, "\n") {
		t.Errorf("CLI 自己的行应原样、同序：%q", own)
	}
	if len(rows) != 2 || len(lines) < 2 || lines[len(lines)-2] != resultLine {
		t.Fatalf("应有一行周期行与一行收尾行，result 之后只有收尾行：%q", lines)
	}
	last := rows[1]
	if last["t"] != float64(s2.At.UnixMilli()) || last["procs"] != float64(4) || last["peak_mb"] != float64(256) ||
		last["store_mb"] != float64(37) || last["session_id"] != testSessionID {
		t.Errorf("收尾行应是最近一次采样（带峰值、存储大小与对话编号）：%v", last)
	}
	rs.stop() // 重复收尾、之后的输出都不会再多出行
	mustWrite(t, rs.out, "late\n")
	if got := strings.Count(down.String(), "rm_stats"); got != 2 {
		t.Errorf("收尾之后不该再有资源行：%d 行", got)
	}
}

// 最近一次采样已经写过（或者运行太短一次都没采到）：不再补写。
func TestRunStatsNoClosingRowWhenNothingNewToWrite(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	rs, down := newTestRunStats()
	mustWrite(t, rs.out, initLine+"\n")
	s1 := sampleAt(base, 5, 3)
	rs.noteSample(s1)
	rs.out.injectAt(procstats.Line(s1, testSessionID), s1.At)
	mustWrite(t, rs.out, resultLine+"\n")
	rs.stop()
	if want := initLine + "\n" + string(procstats.Line(s1, testSessionID)) + "\n" + resultLine + "\n"; down.String() != want {
		t.Errorf("最近一次采样已经写过，不该再写：\n got %q\nwant %q", down.String(), want)
	}

	rs2, down2 := newTestRunStats()
	mustWrite(t, rs2.out, initLine+"\n"+resultLine+"\n")
	rs2.stop()
	if want := initLine + "\n" + resultLine + "\n"; down2.String() != want {
		t.Errorf("一次都没采到：输出应与过去逐字节相同：%q", down2.String())
	}
}

// 挂起（正处在行中）而最后被 result 作废的行，并没有写进输出：收尾行要把这次采样补上。
func TestRunStatsPendingRowDroppedByResultStillGetsClosingRow(t *testing.T) {
	rs, down := newTestRunStats()
	base := time.Unix(1_700_000_000, 0)
	mustWrite(t, rs.out, initLine+"\n"+`{"type":"assistant"`)
	s1 := sampleAt(base, 5, 2)
	rs.noteSample(s1)
	rs.out.injectAt(procstats.Line(s1, testSessionID), s1.At) // 行中间：挂起
	mustWrite(t, rs.out, `}`+"\n"+resultLine+"\n")
	if strings.Contains(down.String(), "rm_stats") {
		t.Fatalf("result 一到挂起的行就作废：%q", down.String())
	}
	rs.stop()
	lines := splitOut(down.String())
	if n := len(lines); n != 4 || lines[n-2] != resultLine || !strings.Contains(lines[n-1], `"t":`+fmt.Sprint(s1.At.UnixMilli())) {
		t.Errorf("没写出去的采样应由收尾行补上：%q", lines)
	}
}

// 不是干净的 stream-json（纯文本、init 之后出现非 JSON 行、第一行都没收完），或者被杀在半行里：不写收尾行，输出与过去逐字节相同。
func TestRunStatsNoClosingRowOutsideCleanStreamJSON(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	for name, chunks := range map[string][]string{
		"纯文本": {"Welcome\n", "bye\n"},
		"init 之后出现非 JSON 行（没有 result）": {initLine + "\n", "Error: boom\n"},
		"被杀在半行里":        {initLine + "\n", `{"type":"assistant","message":"par`},
		"第一行还没收完":       {`{"type":"system","subtype":"init"`},
		"result 之后又有半行": {initLine + "\n", resultLine + "\n", "trailing"},
	} {
		rs, down := newTestRunStats()
		for _, c := range chunks {
			mustWrite(t, rs.out, c)
		}
		rs.noteSample(sampleAt(base, 5, 2))
		rs.stop()
		if got, want := down.String(), strings.Join(chunks, ""); got != want {
			t.Errorf("%s：输出必须与写入的逐字节相同：\n got %q\nwant %q", name, got, want)
		}
	}
}

// 超时 / 取消把进程杀在两行之间（没有 result）：收尾行照写，接在最后一个整行之后。
func TestRunStatsClosingRowAfterKillAtLineBoundary(t *testing.T) {
	rs, down := newTestRunStats()
	base := time.Unix(1_700_000_000, 0)
	mustWrite(t, rs.out, initLine+"\n"+`{"type":"assistant"}`+"\n")
	rs.noteSample(sampleAt(base, 5, 2))
	rs.stop()
	lines := splitOut(down.String())
	if n := len(lines); n != 3 || lines[0] != initLine || lines[1] != `{"type":"assistant"}` || !strings.Contains(lines[2], `"subtype":"rm_stats"`) {
		t.Errorf("没有 result 但停在行边界上，应补一行收尾行：%q", lines)
	}
}

func TestStatsStdoutIgnoresNonStreamJSON(t *testing.T) {
	longFirst := `{"type":"system","subtype":"init","pad":"` + strings.Repeat("x", statsFirstLineMax) + `"}`
	for name, first := range map[string]string{
		"纯文本":             "Welcome to the CLI",
		"别的 JSON":         `{"type":"assistant"}`,
		"system 但不是 init": `{"type":"system","subtype":"other"}`,
		"坏 JSON":          `{"type":"system","subtype":"init"`,
		"空行":              "",
		"超长的第一行（不当 init）": longFirst,
	} {
		s, down := newTestStatsStdout()
		s.inject(statsRowN(1)) // 第一行之前挂起
		mustWrite(t, s, first+"\n")
		if s.inject(statsRowN(2)) {
			t.Errorf("%s：不是 stream-json，之后的注入应返回 false", name)
		}
		mustWrite(t, s, `{"type":"system","subtype":"init"}`+"\n")
		if got := down.String(); strings.Contains(got, "rm_stats") || got != first+"\n"+`{"type":"system","subtype":"init"}`+"\n" {
			t.Errorf("%s：输出应原样、不带 rm_stats：%.120q", name, got)
		}
		select {
		case <-s.ready:
		default:
			t.Errorf("%s：第一行有结论后 ready 应当已关闭（量存储的协程据此退出）", name)
		}
	}
}

func TestStatsStdoutTurnsOffWhenOutputStopsBeingJSONLines(t *testing.T) {
	s, down := newTestStatsStdout()
	mustWrite(t, s, initLine+"\n")
	if !s.inject(statsRowN(1)) {
		t.Fatal("init 之后应能注入")
	}
	mustWrite(t, s, "Segmentation fault (core dumped)\n")
	if s.inject(statsRowN(2)) {
		t.Errorf("出现非 JSON 的行之后不再注入")
	}
	if strings.Count(down.String(), "rm_stats") != 1 {
		t.Errorf("只该有 init 之后那一行：%q", down.String())
	}
}

func TestStatsStdoutCloseStopsInjectingButStillPassesThrough(t *testing.T) {
	s, down := newTestStatsStdout()
	mustWrite(t, s, initLine+"\n")
	s.inject(statsRowN(1))
	s.close()
	if s.inject(statsRowN(2)) {
		t.Errorf("关闭后不再注入")
	}
	mustWrite(t, s, "after close\n")
	got := down.String()
	if strings.Count(got, "rm_stats") != 1 || !strings.HasSuffix(got, "after close\n") {
		t.Errorf("关闭后输出仍原样交给下游、且不再有 rm_stats：%q", got)
	}
	s.close() // 重复关闭不 panic
	// 还没等到第一行就关闭：ready 要关掉，别让量存储的协程一直等。
	s2, _ := newTestStatsStdout()
	s2.close()
	select {
	case <-s2.ready:
	default:
		t.Errorf("提前关闭时 ready 应当关闭")
	}
}

func TestStatsStdoutSessionIDIsValidated(t *testing.T) {
	for _, tc := range []struct {
		name, id, want string
	}{
		{"正常的 uuid", testSessionID, testSessionID},
		{"路径穿越", "../../etc/passwd", ""},
		{"通配符", "abcd*efgh", ""},
		{"太短", "abc", ""},
		{"太长", strings.Repeat("a", 65), ""},
		{"空", "", ""},
		{"带空格", "abcd efgh", ""},
		{"下划线（不在白名单）", "abcd_efgh", ""},
	} {
		s, _ := newTestStatsStdout()
		line, _ := json.Marshal(map[string]string{"type": "system", "subtype": "init", "session_id": tc.id})
		mustWrite(t, s, string(line)+"\n")
		id, _ := s.info()
		if id != tc.want {
			t.Errorf("%s：session_id=%q，想要 %q", tc.name, id, tc.want)
		}
		// 编号不合格也不影响注入本身（只是行里的 session_id 为空）。
		if !s.inject(statsRowN(1)) {
			t.Errorf("%s：init 行有效，注入不该被关掉", tc.name)
		}
	}
}

// 下游一边被运行输出写、一边被采样循环注入：每一行都完整、原有的行一行不少且顺序不变。
func TestStatsStdoutConcurrentWritesAndInjects(t *testing.T) {
	s, down := newTestStatsStdout()
	const nLines = 3000
	var want []string
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var injected atomic.Int64 // 采样循环成功注入过的次数
	wg.Add(2)
	go func() { // 采样循环
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if s.inject(statsRowN(i%100 + 1)) {
				injected.Add(1)
			}
		}
	}()
	go func() { // 运行输出：一行一行写，也有按任意位置切开写的
		defer wg.Done()
		defer close(stop)
		all := []string{initLine}
		for i := 0; i < nLines; i++ {
			all = append(all, fmt.Sprintf(`{"type":"assistant","n":%d,"pad":"%s"}`, i, strings.Repeat("p", i%97)))
		}
		want = append([]string(nil), all...)
		for i, l := range all {
			b := []byte(l + "\n")
			if i%7 == 0 {
				cut := len(b) / 2
				_, _ = s.Write(b[:cut])
				_, _ = s.Write(b[cut:])
			} else {
				_, _ = s.Write(b)
			}
			if i == 0 {
				// init 行写完之后，等采样循环至少注入成功一次再写后面的行：保证「写」与「注入」确实重叠过。
				// 否则在核数少或写得很快的机器上，3000 行可能在采样循环第一次被调度之前就写完了（macOS 运行器上出现过）。
				deadline := time.Now().Add(20 * time.Second)
				for injected.Load() == 0 && time.Now().Before(deadline) {
					runtime.Gosched()
				}
			}
		}
	}()
	wg.Wait()
	var got []string
	for _, l := range strings.Split(strings.TrimSuffix(down.String(), "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("出现了不完整 / 被插断的行：%.100q（%v）", l, err)
		}
		if m["subtype"] == "rm_stats" {
			continue
		}
		got = append(got, l)
	}
	if len(got) != len(want) {
		t.Fatalf("原有的行数不对：%d，想要 %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 行被改动 / 乱序：\n got %.100q\nwant %.100q", i, got[i], want[i])
		}
	}
	if strings.Count(down.String(), "rm_stats") == 0 {
		t.Errorf("并发注入应当至少写出过一行")
	}
}

// ---- lookupStoreMB ----

func writeSized(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil { // 稀疏文件：只有大小，不占磁盘
		t.Fatal(err)
	}
	_ = f.Close()
}

func TestLookupStoreMB(t *testing.T) {
	const mb = 1 << 20
	home := t.TempDir()
	id := testSessionID
	conv := filepath.Join(home, ".cursor", "chats", "aaaa1111", id)
	// 普通文件合计正好是 4 MiB 少 1 字节（向上取整 = 4）：任何多算进去的东西（符号链接自身的几十字节、子目录项）都会把它推到 5。
	writeSized(t, filepath.Join(conv, "store.db"), 3*mb)
	writeSized(t, filepath.Join(conv, "store.db-wal"), mb-(32<<10)-151-1)
	writeSized(t, filepath.Join(conv, "store.db-shm"), 32<<10)
	writeSized(t, filepath.Join(conv, "meta.json"), 151)
	// 同一个编号出现在别的目录哈希下（不该发生，取较大的）；另一个对话不算。
	writeSized(t, filepath.Join(home, ".cursor", "chats", "bbbb2222", id, "store.db"), mb)
	writeSized(t, filepath.Join(home, ".cursor", "chats", "aaaa1111", "11111111-2222-3333-4444-555555555555", "store.db"), 50*mb)
	// 子目录与符号链接不算（只量这个对话目录下直接的文件，且不跟随链接）。
	writeSized(t, filepath.Join(conv, "sub", "big"), 100*mb)
	outside := filepath.Join(t.TempDir(), "outside.bin")
	writeSized(t, outside, 200*mb)
	if err := os.Symlink(outside, filepath.Join(conv, "link.bin")); err != nil {
		t.Fatal(err)
	}
	got, ok := lookupStoreMB(home, id)
	if !ok || got != 4 {
		t.Errorf("lookupStoreMB = %d, %v，想要 4, true（4 MiB 少 1 字节向上取整；子目录与符号链接不算）", got, ok)
	}
	// 再多 2 字节就越过 4 MiB：5。
	writeSized(t, filepath.Join(conv, "extra"), 2)
	if got, ok := lookupStoreMB(home, id); !ok || got != 5 {
		t.Errorf("越过 4 MiB 应是 5：%d %v", got, ok)
	}

	for name, tc := range map[string]struct{ home, id string }{
		"没有这个对话":  {home, "99999999-8888-7777-6666-555555555555"},
		"编号带路径穿越": {home, "../../.cursor/chats"},
		"编号带通配符":  {home, "*"},
		"编号太短":    {home, "abc"},
		"空编号":     {home, ""},
		"空家目录":    {"", id},
		"家目录不存在":  {filepath.Join(home, "nope"), id},
	} {
		if got, ok := lookupStoreMB(tc.home, tc.id); ok || got != 0 {
			t.Errorf("%s：应该量不到，实际 %d, %v", name, got, ok)
		}
	}

	// 目录在但全是空文件：没有数据（不报 0 MB）。
	emptyHome := t.TempDir()
	writeSized(t, filepath.Join(emptyHome, ".cursor", "chats", "h", id, "store.db"), 0)
	if got, ok := lookupStoreMB(emptyHome, id); ok {
		t.Errorf("空文件应当当作没有数据：%d", got)
	}
	// 不足 1 MB 也记 1。
	smallHome := t.TempDir()
	writeSized(t, filepath.Join(smallHome, ".cursor", "chats", "h", id, "store.db"), 1)
	if got, ok := lookupStoreMB(smallHome, id); !ok || got != 1 {
		t.Errorf("1 字节应记 1 MB：%d %v", got, ok)
	}
}

// ---- statsInterval ----

func TestStatsIntervalChoice(t *testing.T) {
	m, _ := newTestExec(t, func(o *ExecOptions) {
		o.StatsSampler = func(int) (procstats.GroupStats, bool) { return procstats.GroupStats{}, true }
	})
	for _, tc := range []struct {
		name string
		sec  int
		want time.Duration
	}{
		{"没要求 = 不采样", 0, 0},
		{"负数当没要求", -3, 0},
		{"5 秒", 5, 5 * time.Second},
		{"1 秒", 1, time.Second},
		{"上限 60 秒", 60, 60 * time.Second},
		{"超过上限收进上限", 3600, 60 * time.Second},
	} {
		if got := m.statsInterval(termproto.Run{StatsSec: tc.sec}); got != tc.want {
			t.Errorf("%s：StatsSec=%d 得到 %v，想要 %v", tc.name, tc.sec, got, tc.want)
		}
	}
	// 测试用的间隔覆盖优先，但仍要 run 帧要求了才采样。
	m2, _ := newTestExec(t, func(o *ExecOptions) {
		o.StatsSampler = func(int) (procstats.GroupStats, bool) { return procstats.GroupStats{}, true }
		o.StatsEvery = 20 * time.Millisecond
	})
	if got := m2.statsInterval(termproto.Run{StatsSec: 5}); got != 20*time.Millisecond {
		t.Errorf("StatsEvery 覆盖：%v", got)
	}
	if got := m2.statsInterval(termproto.Run{}); got != 0 {
		t.Errorf("没要求时 StatsEvery 不该让它采样：%v", got)
	}
}

// ---- 端到端：真的 StartRun ----

// scriptedSampler 每次采样 Procs 加 1：每个拍子的内容都不同，所以每拍都会写一行（便于数行数）。
type scriptedSampler struct {
	mu sync.Mutex
	n  int
}

func (f *scriptedSampler) sample(int) (procstats.GroupStats, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	return procstats.GroupStats{RSSKB: 64 << 10, Procs: f.n, CPUTicks: uint64(f.n) * 10}, true
}

func (f *scriptedSampler) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

// fakeCLI 是一个假的 stream-json CLI：先打 init，间隔着打几行，最后打 result，result 之后还活一会儿（让采样循环有机会在它之后再采一拍）。
func fakeCLI(tail string) string {
	return fmt.Sprintf(`printf '%%s\n' '%s'; sleep 0.45; printf '%%s\n' '{"type":"assistant","n":1}'; sleep 0.3; printf '%%s\n' '{"type":"assistant","n":2}'; sleep 0.2; printf '%%s\n' '%s'; %s`,
		initLine, resultLine, tail)
}

type outLine struct {
	raw string
	m   map[string]any
}

func parseOut(t *testing.T, out []byte) []outLine {
	t.Helper()
	var res []outLine
	for _, l := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("输出里有不是 JSON 的行（被插断了？）：%.120q（%v）", l, err)
		}
		res = append(res, outLine{raw: l, m: m})
	}
	return res
}

func isStats(l outLine) bool { return l.m["type"] == "system" && l.m["subtype"] == "rm_stats" }

func TestExecStatsInjectsRowsIntoStreamJSON(t *testing.T) {
	smp := &scriptedSampler{}
	m, sink := newTestExec(t, func(o *ExecOptions) {
		o.StatsSampler = smp.sample
		o.StatsEvery = 100 * time.Millisecond
		o.StatsHeartbeat = -1
	})
	id := testRunID(401)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: fakeCLI("sleep 0.5"), StatsSec: 5}); f != nil {
		t.Fatalf("启动失败: %+v", f)
	}
	end := sink.waitEnd(t, id)
	if end.State != termproto.RunExited || end.Code == nil || *end.Code != 0 {
		t.Fatalf("结局不对: %+v", end)
	}
	lines := parseOut(t, end.Out)
	if lines[0].raw != initLine {
		t.Errorf("第一行必须仍是 init（rm_stats 只能插在它之后）：%.120q", lines[0].raw)
	}
	// result 仍是 CLI 自己的最后一行；它之后只有运行收尾时补写的一行收尾行（最近一次采样，也是整份输出的最后一行）。
	if n := len(lines); n < 3 || lines[n-2].raw != resultLine || !isStats(lines[n-1]) {
		t.Errorf("result 之后应只有一行收尾行：%.120q", lines[len(lines)-1].raw)
	}
	var orig []string
	rows := 0
	for _, l := range lines {
		if isStats(l) {
			rows++
			if l.m["session_id"] != testSessionID {
				t.Errorf("rm_stats 行应带上 init 里的对话编号：%v", l.m)
			}
			if l.m["rss_mb"] != float64(64) || l.m["procs"].(float64) < 1 {
				t.Errorf("rm_stats 行内容不对：%v", l.m)
			}
			continue
		}
		orig = append(orig, l.raw)
	}
	wantOrig := []string{initLine, `{"type":"assistant","n":1}`, `{"type":"assistant","n":2}`, resultLine}
	if strings.Join(orig, "\n") != strings.Join(wantOrig, "\n") {
		t.Errorf("CLI 自己的行应原样、同序：\n got %q\nwant %q", orig, wantOrig)
	}
	if rows < 3 {
		t.Errorf("运行约 1 秒、每 100ms 一拍，至少该有 3 行 rm_stats，实际 %d", rows)
	}
	// 结束之后采样循环要退出：不再采样、也不再写。
	n := smp.calls()
	time.Sleep(350 * time.Millisecond)
	if after := smp.calls(); after != n {
		t.Errorf("运行结束后采样循环还在跑：%d → %d", n, after)
	}
}

func TestExecStatsOffByDefaultLeavesOutputUntouched(t *testing.T) {
	smp := &scriptedSampler{}
	m, sink := newTestExec(t, func(o *ExecOptions) {
		o.StatsSampler = smp.sample
		o.StatsEvery = 20 * time.Millisecond
	})
	id := testRunID(402)
	cmd := fakeCLI("true")
	if f := m.StartRun(termproto.Run{ID: id, Cmd: cmd}); f != nil { // StatsSec = 0
		t.Fatalf("启动失败: %+v", f)
	}
	end := sink.waitEnd(t, id)
	want := initLine + "\n" + `{"type":"assistant","n":1}` + "\n" + `{"type":"assistant","n":2}` + "\n" + resultLine + "\n"
	if string(end.Out) != want {
		t.Errorf("没要求采样时输出必须与过去逐字节相同：\n got %q\nwant %q", end.Out, want)
	}
	if smp.calls() != 0 {
		t.Errorf("没要求采样时不该采样：%d 次", smp.calls())
	}
}

func TestExecStatsLeavesNonStreamJSONOutputAlone(t *testing.T) {
	smp := &scriptedSampler{}
	m, sink := newTestExec(t, func(o *ExecOptions) {
		o.StatsSampler = smp.sample
		o.StatsEvery = 50 * time.Millisecond
	})
	id := testRunID(403)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: "echo plain; sleep 0.4; echo text; sleep 0.2", StatsSec: 5}); f != nil {
		t.Fatalf("启动失败: %+v", f)
	}
	end := sink.waitEnd(t, id)
	if string(end.Out) != "plain\ntext\n" {
		t.Errorf("不是 stream-json 的输出不能被改：%q", end.Out)
	}
}

func TestExecStatsRunsStatsStopOnCancel(t *testing.T) {
	smp := &scriptedSampler{}
	m, sink := newTestExec(t, func(o *ExecOptions) {
		o.StatsSampler = smp.sample
		o.StatsEvery = 50 * time.Millisecond
		o.StatsHeartbeat = -1
	})
	id := testRunID(404)
	marker := filepath.Join(t.TempDir(), "ready")
	cmd := fmt.Sprintf(`printf '%%s\n' '%s'; touch %q; while :; do sleep 0.05; done`, initLine, marker)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: cmd, StatsSec: 5}); f != nil {
		t.Fatalf("启动失败: %+v", f)
	}
	waitMarker(t, marker)
	time.Sleep(250 * time.Millisecond) // 让采样循环写上几行
	m.Cancel(id, "user")
	end := sink.waitEnd(t, id)
	if end.State != termproto.RunCancelled {
		t.Fatalf("应判为取消: %+v", end)
	}
	rows := 0
	for _, l := range parseOut(t, end.Out) {
		if isStats(l) {
			rows++
		}
	}
	if rows == 0 {
		t.Errorf("取消之前应当写过 rm_stats")
	}
	n := smp.calls()
	time.Sleep(250 * time.Millisecond)
	if after := smp.calls(); after != n {
		t.Errorf("取消之后采样循环还在跑：%d → %d", n, after)
	}
}

func TestExecStatsAddsConversationStoreSize(t *testing.T) {
	home := t.TempDir()
	writeSized(t, filepath.Join(home, ".cursor", "chats", "h1", testSessionID, "store.db"), 3<<20)
	writeSized(t, filepath.Join(home, ".cursor", "chats", "h1", testSessionID, "store.db-wal"), 3<<19)
	smp := &scriptedSampler{}
	m, sink := newTestExec(t, func(o *ExecOptions) {
		o.StatsSampler = smp.sample
		o.StatsEvery = 100 * time.Millisecond
		o.StatsHeartbeat = -1
		o.Resolve = func(name string) (execSpec, error) {
			sp, err := resolveExecShell(name)
			sp.Home = home
			return sp, err
		}
	})
	id := testRunID(405)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: fakeCLI("sleep 0.3"), StatsSec: 5}); f != nil {
		t.Fatalf("启动失败: %+v", f)
	}
	end := sink.waitEnd(t, id)
	var got []float64
	for _, l := range parseOut(t, end.Out) {
		if isStats(l) {
			v, _ := l.m["store_mb"].(float64)
			got = append(got, v)
		}
	}
	if len(got) < 3 {
		t.Fatalf("rm_stats 行太少：%v", got)
	}
	// 起点的存储大小（3 MiB + 1.5 MiB = 4.5 → 5）：量好之后每一行都带同一个数；最前面的一两行可能赶在量好之前。
	for i, v := range got[1:] {
		if v != 5 {
			t.Errorf("第 %d 行的 store_mb = %v，想要 5：%v", i+2, v, got)
		}
	}
}

// 真的读 /proc：运行里有子进程，采到的进程组至少有这个 shell 和它的 sleep。
func TestExecStatsSamplesRealProcessGroup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("只有 Linux 读得了 /proc")
	}
	m, sink := newTestExec(t, func(o *ExecOptions) {
		o.StatsEvery = 100 * time.Millisecond
		o.StatsHeartbeat = -1
	})
	id := testRunID(406)
	cmd := fmt.Sprintf(`printf '%%s\n' '%s'; sleep 1; printf '%%s\n' '%s'`, initLine, resultLine)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: cmd, StatsSec: 5}); f != nil {
		t.Fatalf("启动失败: %+v", f)
	}
	end := sink.waitEnd(t, id)
	var procs, rss float64
	rows := 0
	for _, l := range parseOut(t, end.Out) {
		if isStats(l) {
			rows++
			procs = max(procs, l.m["procs"].(float64))
			rss = max(rss, l.m["rss_mb"].(float64))
		}
	}
	if rows == 0 || procs < 2 || rss < 1 {
		t.Errorf("应采到 shell + sleep 两个进程、内存 ≥ 1 MB：rows=%d procs=%v rss=%v", rows, procs, rss)
	}
}

// 采样一开始就读不了（比如本机没有 /proc）：循环直接退出，运行与输出照常。
func TestExecStatsSamplerFailureLeavesRunAlone(t *testing.T) {
	m, sink := newTestExec(t, func(o *ExecOptions) {
		o.StatsSampler = func(int) (procstats.GroupStats, bool) { return procstats.GroupStats{}, false }
		o.StatsEvery = 20 * time.Millisecond
	})
	id := testRunID(407)
	if f := m.StartRun(termproto.Run{ID: id, Cmd: fakeCLI("true"), StatsSec: 5}); f != nil {
		t.Fatalf("启动失败: %+v", f)
	}
	end := sink.waitEnd(t, id)
	if end.State != termproto.RunExited || strings.Contains(string(end.Out), "rm_stats") {
		t.Errorf("采样失败不该影响运行：%+v %q", end, end.Out)
	}
}
