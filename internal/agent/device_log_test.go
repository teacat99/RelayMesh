package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 设备日志读取（#427 第二增量）：开关文件、握手声明、开关变化自己重连、relay 上的关卡与帧路径、日志文件的读取与净化。

// logRig 在 relay 上装一个设备日志能力：dir 是数据目录（放开关文件），device / agent 是两个来源的日志文件内容（空串 = 不提供该来源）。
type logRig struct {
	*relayRig
	dir, devicePath, agentPath string
}

func newLogRig(t *testing.T, device, agentLog string) *logRig {
	t.Helper()
	dir := t.TempDir()
	lr := &logRig{relayRig: newRelayRig(t, nil), dir: dir}
	opts := DeviceLogOptions{DataDir: dir}
	if device != "" {
		lr.devicePath = filepath.Join(dir, "device.log")
		writeFileT(t, lr.devicePath, device)
		opts.Device = lr.devicePath
	}
	if agentLog != "" {
		lr.agentPath = filepath.Join(dir, "agent.log")
		writeFileT(t, lr.agentPath, agentLog)
		opts.Agent = lr.agentPath
	}
	lr.r.setDeviceLog(newDeviceLog(opts))
	return lr
}

func writeFileT(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// shareLog 模拟设备所有者在 App 里打开 / 关闭「允许 Hub 读取设备日志」。
func shareLog(t *testing.T, dir string, on bool) {
	t.Helper()
	p := filepath.Join(dir, deviceLogShareName)
	if !on {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return
	}
	writeFileT(t, p, "on\n")
}

func (g *logRig) ask(m termproto.LogRead) {
	g.t.Helper()
	m.T = termproto.TLogRead
	data, err := json.Marshal(m)
	if err != nil {
		g.t.Fatal(err)
	}
	g.r.handleText(data)
}

// answer 读下一帧：要么是 log_data，要么是 log_denied（二选一返回）。
func (g *logRig) answer() (termproto.LogData, termproto.LogDenied) {
	g.t.Helper()
	typ, data := g.next()
	if typ != websocket.MessageText {
		g.t.Fatalf("期望文本帧，收到二进制帧")
	}
	var head struct {
		T string `json:"t"`
	}
	if json.Unmarshal(data, &head) != nil {
		g.t.Fatalf("不是 JSON: %s", data)
	}
	switch head.T {
	case termproto.TLogData:
		var d termproto.LogData
		if err := json.Unmarshal(data, &d); err != nil {
			g.t.Fatal(err)
		}
		return d, termproto.LogDenied{}
	case termproto.TLogDenied:
		var d termproto.LogDenied
		if err := json.Unmarshal(data, &d); err != nil {
			g.t.Fatal(err)
		}
		return termproto.LogData{}, d
	}
	g.t.Fatalf("既不是 log_data 也不是 log_denied: %s", data)
	return termproto.LogData{}, termproto.LogDenied{}
}

func (g *logRig) wantDenied(req uint32, reason string) {
	g.t.Helper()
	d, den := g.answer()
	if d.T != "" || den.Req != req || den.Reason != reason {
		g.t.Fatalf("期望 log_denied(%d, %s)，收到 data=%+v denied=%+v", req, reason, d, den)
	}
}

// 开关没开：Hub 拿不到任何内容，也不会碰「最近一次读取」记录——哪怕日志文件就在那里。
func TestRelayLogReadIsRefusedWhileTheOwnerSwitchIsOff(t *testing.T) {
	g := newLogRig(t, "07-12 10:00:00 I/Boot: 启动\n", "")
	g.ask(termproto.LogRead{Req: 1})
	g.wantDenied(1, termproto.LogDeniedOff)
	if _, err := os.Stat(filepath.Join(g.dir, deviceLogLastName)); err == nil {
		t.Fatal("开关没开的请求不该留下「最近一次读取」记录")
	}
	// 开关内容不是 on（半截文件、别的值）也算没开。
	writeFileT(t, filepath.Join(g.dir, deviceLogShareName), "yes")
	g.ask(termproto.LogRead{Req: 2})
	g.wantDenied(2, termproto.LogDeniedOff)
	writeFileT(t, filepath.Join(g.dir, deviceLogShareName), "")
	g.ask(termproto.LogRead{Req: 3})
	g.wantDenied(3, termproto.LogDeniedOff)
}

func TestRelayLogReadServesTheNewestLinesAndRecordsTheRead(t *testing.T) {
	var sb strings.Builder
	for i := 1; i <= 30; i++ {
		sb.WriteString("07-12 10:00:")
		sb.WriteString(string(rune('0' + i/10)))
		sb.WriteString(string(rune('0' + i%10)))
		sb.WriteString(" I/KeepAlive: 巡检 第")
		sb.WriteString(string(rune('0' + i/10)))
		sb.WriteString(string(rune('0' + i%10)))
		sb.WriteString(" 次\n")
	}
	g := newLogRig(t, sb.String(), "10:00:01 agent 已连接\n")
	shareLog(t, g.dir, true)

	g.ask(termproto.LogRead{Req: 5, Max: 3})
	d, _ := g.answer()
	if d.Req != 5 || d.Src != termproto.LogSrcDevice || len(d.Lines) != 3 || !d.Truncated || d.At == 0 {
		t.Fatalf("应只回最新的 3 行并标截断: %+v", d)
	}
	if !strings.HasSuffix(d.Lines[2], "第30 次") || !strings.HasSuffix(d.Lines[0], "第28 次") {
		t.Fatalf("应按时间从旧到新、以最新一行结尾: %q", d.Lines)
	}

	// 记录了这次读取的时间与来源（App 的设置页据此显示「Hub 最近一次读取」）。
	b, err := os.ReadFile(filepath.Join(g.dir, deviceLogLastName))
	if err != nil {
		t.Fatalf("应留下最近一次读取的记录: %v", err)
	}
	var last struct {
		At  int64  `json:"at"`
		Src string `json:"src"`
	}
	if json.Unmarshal(b, &last) != nil || last.At != d.At || last.Src != termproto.LogSrcDevice {
		t.Fatalf("记录内容不对: %s", b)
	}

	// 来源 agent。
	g.ask(termproto.LogRead{Req: 6, Src: termproto.LogSrcAgent})
	d, _ = g.answer()
	if d.Src != termproto.LogSrcAgent || len(d.Lines) != 1 || d.Truncated || d.Lines[0] != "10:00:01 agent 已连接" {
		t.Fatalf("agent 来源: %+v", d)
	}

	// 默认行数与不带行数的请求：30 行都在默认的 200 行以内，全部回。
	g.ask(termproto.LogRead{Req: 7})
	d, _ = g.answer()
	if len(d.Lines) != 30 || d.Truncated {
		t.Fatalf("不足默认行数时应全部返回、不标截断: %d 行 truncated=%v", len(d.Lines), d.Truncated)
	}
}

func TestRelayLogReadRejectsBadAndUnsupportedRequests(t *testing.T) {
	g := newLogRig(t, "只有设备日志\n", "") // 没有配置 agent 日志文件
	shareLog(t, g.dir, true)

	g.ask(termproto.LogRead{Req: 1, Src: "kernel"})
	g.wantDenied(1, termproto.LogDeniedBad)
	g.ask(termproto.LogRead{Req: 2, Max: termproto.MaxLogLines + 1})
	g.wantDenied(2, termproto.LogDeniedBad)
	g.ask(termproto.LogRead{Req: 3, Src: termproto.LogSrcAgent})
	g.wantDenied(3, termproto.LogDeniedUnsupported)

	// 没有这项能力的 relay（桌面主机 / 旧版本里不会有）：不管开关如何都回 unsupported。
	plain := newRelayRig(t, nil)
	data, _ := json.Marshal(termproto.LogRead{T: termproto.TLogRead, Req: 9})
	plain.r.handleText(data)
	_, raw := plain.next()
	var den termproto.LogDenied
	if json.Unmarshal(raw, &den) != nil || den.T != termproto.TLogDenied || den.Req != 9 || den.Reason != termproto.LogDeniedUnsupported {
		t.Fatalf("没有能力应回 unsupported: %s", raw)
	}
}

// 收到回复之后紧接着发的下一个请求，不能撞上上一次读取还没放掉的名额（Hub 连着读两个来源、使用者连点两下）。
// 名额以前在协程退出时才放，回复已经发出、名额还没放的那一小段里下一个请求会被误判成 busy；
// 这条用例连发很多轮「收到回复立刻再问」，每一轮都必须拿到数据而不是 busy。
func TestRelayLogReadIsNeverBusyRightAfterAReply(t *testing.T) {
	g := newLogRig(t, "07-12 10:00:00 I/Boot: 启动\n", "10:00:01 agent 已连接\n")
	shareLog(t, g.dir, true)
	for i := uint32(1); i <= 300; i++ {
		src := termproto.LogSrcDevice
		if i%2 == 0 {
			src = termproto.LogSrcAgent
		}
		g.ask(termproto.LogRead{Req: i, Src: src})
		d, den := g.answer()
		if d.T == "" || d.Req != i || d.Src != src {
			t.Fatalf("第 %d 轮：收到回复后紧接着的请求应拿到数据，却是 data=%+v denied=%+v", i, d, den)
		}
	}
}

// 同时只受理一个读取：多出来的得到 busy，不排队、不读盘。
func TestRelayLogReadIsBusyWhileAnotherReadIsRunning(t *testing.T) {
	g := newLogRig(t, "x\n", "")
	shareLog(t, g.dir, true)
	g.r.logSem <- struct{}{} // 假装上一个读取还没结束
	g.ask(termproto.LogRead{Req: 1})
	g.wantDenied(1, termproto.LogDeniedBusy)
	<-g.r.logSem
	g.ask(termproto.LogRead{Req: 2})
	if d, _ := g.answer(); d.Req != 2 || len(d.Lines) != 1 {
		t.Fatalf("上一个读取结束后应能再读: %+v", d)
	}
}

// 令牌样式的内容在 Agent 这一侧就被抹掉，控制字符被去掉；净化后变空的行被丢掉。
func TestRelayLogReadRedactsAndSanitizesLines(t *testing.T) {
	body := "ok 一行\n" +
		"connect token=eyJhbGciOiJIUzI1NiJ9abc ok\n" +
		"esc \x1b[31mred\x1b[0m end\n" +
		"\x00\x01\x02\n" +
		"dial https://admin:hunter2hunter2@hub.example.com/x\n"
	g := newLogRig(t, body, "")
	shareLog(t, g.dir, true)
	g.ask(termproto.LogRead{Req: 1})
	d, _ := g.answer()
	all := strings.Join(d.Lines, "\n")
	for _, bad := range []string{"eyJhbGciOiJIUzI1NiJ9abc", "hunter2hunter2", "\x1b", "\x00"} {
		if strings.Contains(all, bad) {
			t.Fatalf("不该出现 %q：%q", bad, d.Lines)
		}
	}
	if len(d.Lines) != 4 || d.Lines[0] != "ok 一行" {
		t.Fatalf("空行应被丢掉、其余保留: %q", d.Lines)
	}
}

// 帧的大小有上限（Hub 对超过 64 KiB 的控制帧会断开连接）：放不下就丢最早的行并标截断，整帧不超过 MaxLogDataBytes。
func TestLogReadFitsTheFrameLimit(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 400; i++ {
		sb.WriteString("L" + string(rune('A'+i%26)) + " ")
		sb.WriteString(strings.Repeat("字", 900)) // 每行约 2.7 KB，400 行远超 48 KiB
		sb.WriteString("\n")
	}
	g := newLogRig(t, sb.String(), "")
	shareLog(t, g.dir, true)
	g.ask(termproto.LogRead{Req: 1, Max: termproto.MaxLogLines})
	typ, raw := g.next()
	if typ != websocket.MessageText || len(raw) > termproto.MaxLogDataBytes {
		t.Fatalf("整帧不该超过 %d 字节，实际 %d", termproto.MaxLogDataBytes, len(raw))
	}
	var d termproto.LogData
	if err := json.Unmarshal(raw, &d); err != nil || !d.Truncated || len(d.Lines) == 0 || len(d.Lines) >= 400 {
		t.Fatalf("应丢掉最早的行并标截断: err=%v truncated=%v 行数=%d", err, d.Truncated, len(d.Lines))
	}
	if !strings.HasPrefix(d.Lines[len(d.Lines)-1], "L"+string(rune('A'+399%26))) {
		t.Fatalf("保留下来的应是最新的行: %q", d.Lines[len(d.Lines)-1][:8])
	}
}

func TestTailLines(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		writeFileT(t, p, body)
		return p
	}
	// 不存在不算错。
	if lines, more, err := tailLines(filepath.Join(dir, "nope"), 5, 1024); err != nil || len(lines) != 0 || more {
		t.Fatalf("不存在的文件应返回空且无错: %v %v %v", lines, more, err)
	}
	// 目录不是日志文件。
	if _, _, err := tailLines(dir, 5, 1024); err == nil {
		t.Fatal("目录应报错")
	}
	// 空文件、CRLF、末尾没有换行。
	if lines, more, err := tailLines(write("empty", ""), 5, 1024); err != nil || len(lines) != 0 || more {
		t.Fatalf("空文件: %v %v %v", lines, more, err)
	}
	if lines, _, _ := tailLines(write("crlf", "a\r\nb\r\nc"), 5, 1024); strings.Join(lines, "|") != "a|b|c" {
		t.Fatalf("CRLF 与无结尾换行: %q", lines)
	}
	// 行数多于要的：取最后几行并标 more。
	if lines, more, _ := tailLines(write("many", "1\n2\n3\n4\n5\n"), 2, 1024); strings.Join(lines, "|") != "4|5" || !more {
		t.Fatalf("取最后 2 行: %q more=%v", lines, more)
	}
	// 文件比读取窗口大：从中间开始读，第一行（半截）丢掉，标 more。
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		sb.WriteString("line-")
		sb.WriteString(string(rune('a' + i%26)))
		sb.WriteString("\n")
	}
	lines, more, err := tailLines(write("big", sb.String()), 1000, 50)
	if err != nil || !more || len(lines) == 0 || len(lines) > 9 {
		t.Fatalf("窗口小于文件: %q more=%v err=%v", lines, more, err)
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "line-") || len(l) != 6 {
			t.Fatalf("不该出现半截行: %q", lines)
		}
	}
	// 窗口里连一个换行都没有：什么都不返回，但标 more。
	if lines, more, _ := tailLines(write("nonl", strings.Repeat("x", 500)), 5, 50); len(lines) != 0 || !more {
		t.Fatalf("没有换行的超大文件: %q more=%v", lines, more)
	}
}

// 刚轮转过，主文件很短：不够的行从上一份（.1）补。
func TestDeviceLogReadFallsBackToTheRotatedFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "device.log")
	writeFileT(t, p+".1", "old1\nold2\nold3\n")
	writeFileT(t, p, "new1\nnew2\n")
	d := newDeviceLog(DeviceLogOptions{DataDir: dir, Device: p})
	got, deny := d.read(termproto.LogRead{Max: 4})
	if deny != "" || strings.Join(got.Lines, "|") != "old2|old3|new1|new2" || !got.Truncated {
		t.Fatalf("应由 .1 补足并标截断: %q deny=%q truncated=%v", got.Lines, deny, got.Truncated)
	}
	got, _ = d.read(termproto.LogRead{Max: 10})
	if strings.Join(got.Lines, "|") != "old1|old2|old3|new1|new2" || got.Truncated {
		t.Fatalf("全部都在时不标截断: %q truncated=%v", got.Lines, got.Truncated)
	}
	// 日志文件读不了（路径是目录）→ error；没有文件 → 空而不是错。
	d = newDeviceLog(DeviceLogOptions{DataDir: dir, Device: dir})
	if _, deny := d.read(termproto.LogRead{}); deny != termproto.LogDeniedError {
		t.Fatalf("目录应回 error，实际 %q", deny)
	}
	d = newDeviceLog(DeviceLogOptions{DataDir: dir, Device: filepath.Join(dir, "none.log")})
	if got, deny := d.read(termproto.LogRead{}); deny != "" || len(got.Lines) != 0 {
		t.Fatalf("没有日志文件应返回空: %+v deny=%q", got, deny)
	}
}

func TestDeviceLogSwitchFileRules(t *testing.T) {
	dir := t.TempDir()
	d := newDeviceLog(DeviceLogOptions{DataDir: dir, Device: filepath.Join(dir, "d.log")})
	if d.allowed() || d.state() != termproto.LogReadOff {
		t.Fatal("没有开关文件应是 off")
	}
	shareLog(t, dir, true)
	if !d.allowed() || d.state() != termproto.LogReadOn {
		t.Fatal("开关文件内容为 on 应是 on")
	}
	writeFileT(t, filepath.Join(dir, deviceLogShareName), "  on \n")
	if !d.allowed() {
		t.Fatal("首尾空白不影响")
	}
	writeFileT(t, filepath.Join(dir, deviceLogShareName), "off")
	if d.allowed() {
		t.Fatal("内容不是 on 就是 off")
	}
	// 开关是个目录（不是普通文件）：off。
	if err := os.Remove(filepath.Join(dir, deviceLogShareName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, deviceLogShareName), 0o700); err != nil {
		t.Fatal(err)
	}
	if d.allowed() {
		t.Fatal("目录不算开关")
	}
}

// 握手里声明设备日志读取的状态。
func TestHelloAdvertisesLogRead(t *testing.T) {
	cases := []struct {
		name      string
		options   func(dir string) *DeviceLogOptions
		share     bool
		temporary bool
		want      string
	}{
		{"没有提供（不声明）", func(string) *DeviceLogOptions { return nil }, false, false, ""},
		{"没有数据目录（不声明）", func(string) *DeviceLogOptions { return &DeviceLogOptions{Device: "/x/d.log"} }, false, false, ""},
		{"两个来源都没配置（不声明）", func(d string) *DeviceLogOptions { return &DeviceLogOptions{DataDir: d} }, false, false, ""},
		{"所有者没有打开", func(d string) *DeviceLogOptions { return &DeviceLogOptions{DataDir: d, Device: "/x/d.log"} }, false, false, termproto.LogReadOff},
		{"所有者打开了", func(d string) *DeviceLogOptions { return &DeviceLogOptions{DataDir: d, Agent: "/x/a.log"} }, true, false, termproto.LogReadOn},
		{"临时身份即使给了也不声明", func(d string) *DeviceLogOptions { return &DeviceLogOptions{DataDir: d, Device: "/x/d.log"} }, true, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			shareLog(t, dir, tc.share)
			hellos := make(chan termproto.Hello, 1)
			target := guiHub(t, func(h termproto.Hello) { hellos <- h }, func(ctx context.Context, ws *websocket.Conn) {
				_ = ws.Close(websocket.StatusNormalClosure, "done")
			})
			a := newAgentFor(t, target, func(o *Options) {
				o.DeviceLog = tc.options(dir)
				if !tc.temporary {
					o.Identity = persistentIdentity(t)
				}
			})
			connectWith(t, a)
			if got := (<-hellos).Meta.LogRead; got != tc.want {
				t.Fatalf("hello.meta.log_read = %q，期望 %q", got, tc.want)
			}
			if (a.devlog != nil) != (tc.want != "") {
				t.Fatalf("运行时是否存在应与是否声明一致：devlog=%v 声明=%q", a.devlog != nil, tc.want)
			}
		})
	}
}

// 所有者在 App 里打开 / 关闭开关之后，Agent 在几秒内自己重新握手，Hub 随即看到新状态；没有变化时不会无谓地重连。
func TestAgentReconnectsWhenTheDeviceLogSwitchChanges(t *testing.T) {
	old := deviceLogWatchInterval
	deviceLogWatchInterval = 20 * time.Millisecond
	t.Cleanup(func() { deviceLogWatchInterval = old })

	dir := t.TempDir()
	hellos := make(chan termproto.Hello, 16)
	target := guiHub(t, func(h termproto.Hello) { hellos <- h }, nil)
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.DeviceLog = &DeviceLogOptions{DataDir: dir, Device: filepath.Join(dir, "device.log")}
		o.MinBackoff = 10 * time.Millisecond
		o.MaxBackoff = 20 * time.Millisecond
		o.SlowRetry = time.Minute // 开关变化引起的重连若被当成故障，会落到这个慢节奏上，测试就会超时
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("Run 未在 ctx 取消后及时返回")
		}
	}()
	wait := func() termproto.Hello {
		t.Helper()
		select {
		case h := <-hellos:
			return h
		case <-time.After(10 * time.Second):
			t.Fatal("没有等到 Agent 的 hello")
			return termproto.Hello{}
		}
	}
	if h := wait(); h.Meta.LogRead != termproto.LogReadOff {
		t.Fatalf("起初应声明 off: %q", h.Meta.LogRead)
	}
	select {
	case h := <-hellos:
		t.Fatalf("开关没有变化，不该重新握手: %+v", h.Meta)
	case <-time.After(300 * time.Millisecond):
	}
	shareLog(t, dir, true)
	if h := wait(); h.Meta.LogRead != termproto.LogReadOn {
		t.Fatalf("所有者打开之后，Agent 应自己重新握手并声明 on: %q", h.Meta.LogRead)
	}
	shareLog(t, dir, false)
	if h := wait(); h.Meta.LogRead != termproto.LogReadOff {
		t.Fatalf("所有者关闭之后应声明 off: %q", h.Meta.LogRead)
	}
}

// 经真实握手的完整一趟：Hub 在守护进程就绪之后发 log_read，Agent 读开关、读日志文件，把 log_data 发回 Hub。
func TestAgentServesALogReadFromTheHub(t *testing.T) {
	dir := t.TempDir()
	devicePath := filepath.Join(dir, "device.log")
	writeFileT(t, devicePath, "07-12 10:00:00 I/Boot: 启动\n07-12 10:00:05 I/KeepAlive: 巡检\n")
	shareLog(t, dir, true)

	results := make(chan termproto.LogData, 2)
	target := guiHub(t, func(termproto.Hello) {}, func(ctx context.Context, ws *websocket.Conn) {
		sent := false
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var head struct {
				T string `json:"t"`
			}
			if json.Unmarshal(data, &head) != nil {
				continue
			}
			switch head.T {
			case termproto.THolder:
				if !sent {
					sent = true
					sendJSON(t, ctx, ws, termproto.LogRead{T: termproto.TLogRead, Req: 31, Max: 1})
				}
			case termproto.TLogData:
				var d termproto.LogData
				if json.Unmarshal(data, &d) == nil {
					results <- d
					_ = ws.Close(websocket.StatusNormalClosure, "done")
					return
				}
			}
		}
	})
	a := newAgentFor(t, target, func(o *Options) {
		o.Identity = persistentIdentity(t)
		o.DeviceLog = &DeviceLogOptions{DataDir: dir, Device: devicePath}
	})
	connectWith(t, a)
	select {
	case d := <-results:
		if d.Req != 31 || d.Src != termproto.LogSrcDevice || len(d.Lines) != 1 || d.Lines[0] != "07-12 10:00:05 I/KeepAlive: 巡检" || !d.Truncated {
			t.Fatalf("应答: %+v", d)
		}
	default:
		t.Fatal("Hub 没有收到 log_data")
	}
}
