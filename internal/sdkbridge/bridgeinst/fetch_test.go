package bridgeinst

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func randomBytes(n int) []byte {
	b := make([]byte, n)
	x := uint32(2463534242)
	for i := range b {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b[i] = byte(x)
	}
	return b
}

func officialSource() source { return source{Name: officialSourceName, Kind: kindOfficial} }

func dlURL(g *fakeGH, version string) string {
	return releaseDownloadURL(g.srv.URL+"/cursor/sdk-bridge/releases", version, AssetName(mustPlat()))
}

func mustPlat() string {
	k, _ := HostPlatform().Key()
	return k
}

func TestSourcesSelection(t *testing.T) {
	c := Config{Mirrors: []Mirror{{Name: "fast", Prefix: "https://a.example.com/"}, {Name: "slow", Prefix: "https://b.example.com/"}}}.withDefaults()
	names := func(ss []source) string {
		var n []string
		for _, s := range ss {
			n = append(n, s.Name)
		}
		return strings.Join(n, ",")
	}
	for sel, want := range map[string]string{"": "github,fast,slow", "auto": "github,fast,slow", "AUTO": "github,fast,slow", "github": "github", "fast": "fast", "SLOW": "slow"} {
		ss, err := c.sources(sel)
		if err != nil || names(ss) != want {
			t.Errorf("sources(%q) = %q, %v；想要 %q", sel, names(ss), err, want)
		}
	}
	if _, err := c.sources("nope"); CodeOf(err) != CodeInvalidArgument || !strings.Contains(err.Error(), "fast") {
		t.Errorf("未知源应当 invalid_argument 并列出可选项：%v", err)
	}
	none := Config{}.withDefaults()
	if ss, _ := none.sources("auto"); len(ss) != 1 || ss[0].Kind != kindOfficial {
		t.Errorf("没有镜像时只有官方源：%v", ss)
	}
	if _, err := none.sources("fast"); err == nil || !strings.Contains(err.Error(), "还没有配置镜像") {
		t.Errorf("没有镜像时点名镜像要说明：%v", err)
	}
	if got := (source{Name: "m", Prefix: "https://m.example.com/"}).url("https://github.com/x"); got != "https://m.example.com/https://github.com/x" {
		t.Errorf("镜像地址 = 前缀 + 原始地址，得到 %q", got)
	}
}

func TestContentRangeParsing(t *testing.T) {
	for in, want := range map[string]int64{"bytes 0-0/12345": 12345, "bytes 0-0/*": 0, "": 0, "bytes 0-0/-5": 0, "garbage": 0, "bytes 100-199/300": 300} {
		if got := contentRangeTotal(in); got != want {
			t.Errorf("contentRangeTotal(%q) = %d；想要 %d", in, got, want)
		}
	}
	for in, want := range map[string]int64{"bytes 100-199/300": 100, "bytes 0-0/1": 0, "": -1, "bytes */300": -1, "bytes x-9/9": -1} {
		if got := contentRangeStart(in); got != want {
			t.Errorf("contentRangeStart(%q) = %d；想要 %d", in, got, want)
		}
	}
}

func TestProbeOne(t *testing.T) {
	arch := randomBytes(200 << 10)
	g := newFakeGH(t, "9.9.9", arch)
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	url := dlURL(g, "9.9.9")

	r := c.probeOne(ctxT(t), officialSource(), url, int64(len(arch)))
	if !r.OK || r.Size != int64(len(arch)) || r.Source != "github" {
		t.Errorf("正常探测：%+v", r)
	}
	// 大小与已知的不符。
	if r := c.probeOne(ctxT(t), officialSource(), url, int64(len(arch))+1); r.OK || !strings.Contains(r.Message, "大小不符") {
		t.Errorf("大小不符应当不可用：%+v", r)
	}
	// 超过上限。
	small := c
	small.MaxArchive = 1024
	if r := small.probeOne(ctxT(t), officialSource(), url, 0); r.OK || !strings.Contains(r.Message, "上限") {
		t.Errorf("超过上限应当不可用：%+v", r)
	}
	// 404。
	if r := c.probeOne(ctxT(t), officialSource(), dlURL(g, "1.1.1"), 0); r.OK || r.Message != "HTTP 404" {
		t.Errorf("404：%+v", r)
	}
	// 不理 Range、直接 200 的服务器：用 Content-Length 判断。
	plain := oddServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(arch) })
	if r := plain.probeOne(ctxT(t), officialSource(), plain.APIBase+"/a.tar.gz", int64(len(arch))); !r.OK {
		t.Errorf("200 + Content-Length 一致也算可用：%+v", r)
	}
	// 超时。
	hang := oddServer(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	hang.ProbeTimeout = 200 * time.Millisecond
	t0 := time.Now()
	if r := hang.probeOne(ctxT(t), officialSource(), hang.APIBase+"/a.tar.gz", 0); r.OK || r.Message != "超时" || time.Since(t0) > 3*time.Second {
		t.Errorf("超时：%+v（%v）", r, time.Since(t0))
	}
	// 不是 https 且没开 AllowHTTP。
	strict := Config{}.withDefaults()
	if r := strict.probeOne(ctxT(t), officialSource(), "http://github.com/x", 0); r.OK {
		t.Errorf("http 地址不该可用：%+v", r)
	}
	// 连接被拒绝：不能泄露路径。
	refused := Config{AllowHTTP: true}.withDefaults()
	r = refused.probeOne(ctxT(t), source{Name: "m", Prefix: "http://127.0.0.1:1/tok_SECRET/", Kind: kindMirror}, "http://127.0.0.1:2/x.tar.gz", 0)
	if r.OK || strings.Contains(r.Message, "tok_SECRET") {
		t.Errorf("连接失败的消息不该带令牌：%+v", r)
	}
}

func TestPickOrder(t *testing.T) {
	arch := randomBytes(64 << 10)
	g := newFakeGH(t, "9.9.9", arch)
	good := newFakeMirror(t, arch, "")
	down := newFakeMirror(t, arch, "")
	down.Down = true
	c, _ := g.config(t, t.TempDir())
	c.Mirrors = []Mirror{mustMirror(t, good.spec("good")), mustMirror(t, down.spec("down"))}
	c = c.withDefaults()
	officialURL := dlURL(g, "9.9.9")

	srcs, _ := c.sources("auto")
	order, results := c.pickOrder(ctxT(t), srcs, officialURL, int64(len(arch)), "")
	if len(order) != 3 || len(results) != 3 {
		t.Fatalf("三个候选都该在：%v %v", order, results)
	}
	if order[0].Name == "down" {
		t.Errorf("坏掉的镜像不该排第一：%v", order)
	}
	seen := map[string]bool{}
	for _, s := range order {
		seen[s.Name] = true
	}
	if !seen["github"] || !seen["good"] || !seen["down"] {
		t.Errorf("候选一个都不能丢：%v", order)
	}
	// 上次成功的源在其余候选里排前（赢家之后）。
	order2, _ := c.pickOrder(ctxT(t), srcs, officialURL, int64(len(arch)), "down")
	if len(order2) != 3 || order2[1].Name != "down" {
		t.Errorf("preferred 应当排在赢家之后第一位：%v", order2)
	}
	// 只有一个候选：不探测。
	only, probes := c.pickOrder(ctxT(t), srcs[:1], officialURL, 0, "")
	if len(only) != 1 || probes != nil {
		t.Errorf("单候选不探测：%v %v", only, probes)
	}
	// 全都不可用：保持原顺序（探测可能是误判，让真下载去给出确切原因）。
	down2 := newFakeMirror(t, arch, "")
	down2.Down = true
	allBad := Config{Mirrors: []Mirror{mustMirror(t, down.spec("a")), mustMirror(t, down2.spec("b"))}, AllowHTTP: true, ProbeTimeout: time.Second}.withDefaults()
	bad, _ := allBad.sources("auto")
	allBad.APIBase = "http://127.0.0.1:1"
	badOrder, _ := allBad.pickOrder(ctxT(t), bad, "http://127.0.0.1:1/x.tar.gz", 0, "")
	if len(badOrder) != 3 || badOrder[0].Name != "github" || badOrder[1].Name != "a" || badOrder[2].Name != "b" {
		t.Errorf("全不可用应当保持原顺序：%v", badOrder)
	}
}

func partFile(t *testing.T) string { return filepath.Join(t.TempDir(), "a.part") }

func TestDownloadSuccessAndRedirect(t *testing.T) {
	arch := randomBytes(300 << 10)
	for _, redirect := range []bool{false, true} {
		g := newFakeGH(t, "9.9.9", arch)
		g.Redirect = redirect
		c, _ := g.config(t, t.TempDir())
		c = c.withDefaults()
		part := partFile(t)
		var lastDone, lastTotal int64
		err := c.download(ctxT(t), officialSource(), dlURL(g, "9.9.9"), part, &partState{}, int64(len(arch)), func(done, total int64) { lastDone, lastTotal = done, total })
		if err != nil {
			t.Fatalf("redirect=%v：%v", redirect, err)
		}
		got, _ := os.ReadFile(part)
		if !bytes.Equal(got, arch) || lastDone != int64(len(arch)) || lastTotal != int64(len(arch)) {
			t.Errorf("redirect=%v：内容或进度不对（%d / %d / %d）", redirect, len(got), lastDone, lastTotal)
		}
		if st, _ := os.Stat(part); st.Mode().Perm() != 0o600 {
			t.Errorf("下载临时文件应当是 0600，得到 %v", st.Mode().Perm())
		}
	}
}

func TestDownloadResumesAfterCut(t *testing.T) {
	arch := randomBytes(400 << 10)
	g := newFakeGH(t, "9.9.9", arch)
	g.CutAfter = 100 << 10
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	part, st := partFile(t), &partState{}
	url := dlURL(g, "9.9.9")

	err := c.download(ctxT(t), officialSource(), url, part, st, int64(len(arch)), nil)
	if CodeOf(err) != CodeNoNetwork {
		t.Fatalf("被掐断应当 no_network：%v", err)
	}
	fi, _ := os.Stat(part)
	if fi == nil || fi.Size() <= 0 || fi.Size() >= int64(len(arch)) {
		t.Fatalf("断点文件应当有一部分内容：%v", fi)
	}
	partial := fi.Size()
	if st.etag == "" || st.source != "github" {
		t.Fatalf("应当记下源与 ETag：%+v", st)
	}
	// 第二次同一个源：续传，只传剩下的。
	var first int64 = -1
	err = c.download(ctxT(t), officialSource(), url, part, st, int64(len(arch)), func(done, total int64) {
		if first < 0 {
			first = done
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(part)
	if !bytes.Equal(got, arch) {
		t.Fatalf("续传后内容不对（%d 字节，应为 %d）", len(got), len(arch))
	}
	if first <= partial {
		t.Errorf("续传的进度应当从断点之后开始，第一次回调 %d，断点 %d", first, partial)
	}
}

func TestDownloadRestartsWhenETagChanged(t *testing.T) {
	arch1, arch2 := randomBytes(300<<10), randomBytes(300<<10)
	g := newFakeGH(t, "9.9.9", arch1)
	g.CutAfter = 80 << 10
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	part, st := partFile(t), &partState{}
	url := dlURL(g, "9.9.9")
	if err := c.download(ctxT(t), officialSource(), url, part, st, 0, nil); err == nil {
		t.Fatal("第一次应当被掐断")
	}
	// 服务端换了文件：If-Range 不匹配，服务器回 200 全量；不能把新旧内容拼在一起。
	g.mu.Lock()
	g.Archive = arch2
	g.mu.Unlock()
	if err := c.download(ctxT(t), officialSource(), url, part, st, 0, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(part)
	if !bytes.Equal(got, arch2) {
		t.Fatalf("文件换了之后应当从头来，内容却不是新文件（%d 字节）", len(got))
	}
}

func TestDownloadDifferentSourceStartsOver(t *testing.T) {
	arch := randomBytes(300 << 10)
	g := newFakeGH(t, "9.9.9", arch)
	g.CutAfter = 60 << 10
	m := newFakeMirror(t, arch, "")
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	part, st := partFile(t), &partState{}
	url := dlURL(g, "9.9.9")
	if err := c.download(ctxT(t), officialSource(), url, part, st, 0, nil); err == nil {
		t.Fatal("官方源第一次应当被掐断")
	}
	mir := source{Name: "m", Prefix: m.prefix(), Kind: kindMirror}
	if err := c.download(ctxT(t), mir, url, part, st, 0, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(part); !bytes.Equal(got, arch) {
		t.Fatalf("换源后内容应当完整（%d 字节）", len(got))
	}
	for _, p := range m.Paths {
		if !strings.Contains(p, "/releases/download/v9.9.9/") {
			t.Errorf("镜像收到的路径不是「前缀 + 原始地址」：%q", p)
		}
	}
}

func TestDownloadLimitsAndErrors(t *testing.T) {
	arch := randomBytes(200 << 10)
	g := newFakeGH(t, "9.9.9", arch)
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	url := dlURL(g, "9.9.9")

	// 声明的总长超过上限：不下载、不留文件。
	small := c
	small.MaxArchive = 100 << 10
	part := partFile(t)
	if err := small.download(ctxT(t), officialSource(), url, part, &partState{}, 0, nil); CodeOf(err) != CodeTooLarge {
		t.Errorf("总长超上限应当 too_large：%v", err)
	}
	if _, err := os.Stat(part); err == nil {
		t.Error("超限时不该留下临时文件")
	}
	// 大小与可信清单里的不符。
	if err := c.download(ctxT(t), officialSource(), url, partFile(t), &partState{}, int64(len(arch))+5, nil); CodeOf(err) != CodeBadPackage {
		t.Errorf("大小与已知的不符应当 bad_package：%v", err)
	}
	// 不声明长度、一直写（chunked）：流式超限也要停。
	endless := oddServer(t, func(w http.ResponseWriter, r *http.Request) {
		buf := bytes.Repeat([]byte{1}, 32<<10)
		for i := 0; i < 100; i++ {
			if _, err := w.Write(buf); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	})
	endless.MaxArchive = 256 << 10
	p2 := partFile(t)
	if err := endless.download(ctxT(t), officialSource(), endless.APIBase+"/x", p2, &partState{}, 0, nil); CodeOf(err) != CodeTooLarge {
		t.Errorf("流式超限应当 too_large：%v", err)
	}
	if fi, err := os.Stat(p2); err == nil && fi.Size() > endless.MaxArchive {
		t.Errorf("写出的内容不该超过上限（%d）", fi.Size())
	}
	// 5xx。
	bad := oddServer(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 502) })
	if err := bad.download(ctxT(t), officialSource(), bad.APIBase+"/x", partFile(t), &partState{}, 0, nil); CodeOf(err) != CodeNoNetwork || !strings.Contains(err.Error(), "502") {
		t.Errorf("5xx 应当 no_network 并带状态码：%v", err)
	}
	// 非 https 且没开 AllowHTTP。
	if err := (Config{}.withDefaults()).download(ctxT(t), officialSource(), "http://github.com/x", partFile(t), &partState{}, 0, nil); CodeOf(err) != CodeInvalidArgument {
		t.Errorf("http 应当被拒绝：%v", err)
	}
	// 被取消。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.download(ctx, officialSource(), url, partFile(t), &partState{}, 0, nil); CodeOf(err) != CodeNoNetwork || !strings.Contains(err.Error(), "取消") {
		t.Errorf("取消应当说明：%v", err)
	}
	// 官方源的下载被重定向到白名单之外。
	evil := oddServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://evil.example.com/x", http.StatusFound)
	})
	if err := evil.download(ctxT(t), officialSource(), evil.APIBase+"/x", partFile(t), &partState{}, 0, nil); err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Errorf("跳到白名单之外应当拒绝：%v", err)
	}
}

func TestDownloadStallDetection(t *testing.T) {
	arch := randomBytes(300 << 10)
	g := newFakeGH(t, "9.9.9", arch)
	g.HangAfter = 50 << 10
	c, _ := g.config(t, t.TempDir())
	c.StallTimeout = 300 * time.Millisecond
	c = c.withDefaults()
	t0 := time.Now()
	err := c.download(ctxT(t), officialSource(), dlURL(g, "9.9.9"), partFile(t), &partState{}, 0, nil)
	if CodeOf(err) != CodeNoNetwork || !strings.Contains(err.Error(), "没有进展") {
		t.Fatalf("卡住应当按停滞处理：%v", err)
	}
	if time.Since(t0) > 5*time.Second {
		t.Errorf("停滞检测太慢：%v", time.Since(t0))
	}
}

func TestDownloadTotalTimeoutMessage(t *testing.T) {
	arch := randomBytes(300 << 10)
	g := newFakeGH(t, "9.9.9", arch)
	g.HangAfter = 10 << 10
	c, _ := g.config(t, t.TempDir())
	c = c.withDefaults()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err := c.download(ctx, officialSource(), dlURL(g, "9.9.9"), partFile(t), &partState{}, 0, nil)
	if CodeOf(err) != CodeNoNetwork || !strings.Contains(err.Error(), "总时间") {
		t.Fatalf("总时限用完应当说明：%v", err)
	}
}

func TestDownloadNeverEchoesMirrorPrefix(t *testing.T) {
	arch := randomBytes(64 << 10)
	m := newFakeMirror(t, arch, "tok_SECRET99")
	m.Down = true
	c := Config{Mirrors: []Mirror{mustMirror(t, m.spec("fast"))}, AllowHTTP: true}.withDefaults()
	err := c.download(ctxT(t), source{Name: "fast", Prefix: m.prefix(), Kind: kindMirror}, "http://127.0.0.1:2/cursor/sdk-bridge/releases/download/v9.9.9/x.tar.gz", partFile(t), &partState{}, 0, nil)
	if err == nil {
		t.Fatal("镜像坏了应当失败")
	}
	if strings.Contains(c.Out.red.Scrub(err.Error()), "tok_SECRET99") {
		t.Errorf("错误经脱敏后仍含令牌：%v", err)
	}
	// 连接被拒绝的路径（镜像整个不可达）。
	dead := source{Name: "fast", Prefix: "http://127.0.0.1:1/tok_SECRET99/", Kind: kindMirror}
	err = c.download(ctxT(t), dead, "http://127.0.0.1:2/x.tar.gz", partFile(t), &partState{}, 0, nil)
	if err == nil || strings.Contains(err.Error(), "tok_SECRET99") {
		t.Errorf("连接失败的错误不该带令牌：%v", err)
	}
}
