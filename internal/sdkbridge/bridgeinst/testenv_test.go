package bridgeinst

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 这组测试用「测试二进制自己」当假桥：安装的压缩包里放的就是测试二进制，TestMain 看到环境变量就改走 fakebridge.Main，
// 所以握手自检启动的是一个真进程、说真的 Connect 协议、打真的 ready 行；下载、解包、切换也全是真的，只有 GitHub 是本机的 httptest 假服务器。

const envAsFake = "BRIDGEINST_TEST_AS_FAKE"

var (
	fixOnce sync.Once
	fixErr  error
	fixDir  string
	fixExe  []byte // 测试二进制本身（当假桥）
)

func TestMain(m *testing.M) {
	if os.Getenv(envAsFake) == "1" {
		os.Exit(fakebridge.Main(os.Args[1:]))
	}
	code := m.Run()
	if fixDir != "" {
		_ = os.RemoveAll(fixDir)
	}
	os.Exit(code)
}

func loadFixtureExe(t *testing.T) []byte {
	t.Helper()
	fixOnce.Do(func() {
		self, err := os.Executable()
		if err != nil {
			fixErr = err
			return
		}
		fixExe, fixErr = os.ReadFile(self)
	})
	if fixErr != nil {
		t.Fatal(fixErr)
	}
	return fixExe
}

// 一个压缩包条目。
type tent struct {
	name string
	typ  byte // 0 = 普通文件
	data []byte
	link string
	mode int64
}

func makeTGZ(t *testing.T, ents []tent) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(gz)
	for _, e := range ents {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: e.name, Typeflag: typ, Mode: mode, Linkname: e.link, ModTime: time.Unix(1700000000, 0)}
		if typ == tar.TypeReg {
			hdr.Size = int64(len(e.data))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg && len(e.data) > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// manifestJSON 造与官方包同形的 manifest.json（对真实 v1.5.5 的 manifest 照写）。
func manifestJSON(plat Platform, sdkVersion string, mutate func(map[string]any)) []byte {
	osName, arch := plat.ManifestOSArch()
	m := map[string]any{
		"bridgeVersion": "1.0.0", "sdkVersion": sdkVersion, "os": osName, "arch": arch,
		"entrypoint": "bin/cursor-sdk-bridge", "protocol": "sdk.v1", "distribution": "standalone",
		"runtime": "bun-1.4.4", "sourceCommit": "81e791d78c1ea8f1e3ffd2dd8e4ff43799ac2974", "bridgeCommit": "81e791d78c1ea8f1e3ffd2dd8e4ff43799ac2974",
	}
	if mutate != nil {
		mutate(m)
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return b
}

// goodArchive 造一个结构与官方一致的压缩包：bin/cursor-sdk-bridge（测试二进制）、manifest.json、proto/sdk/v1/*.proto。
func goodArchive(t *testing.T, version string) []byte {
	t.Helper()
	exe := loadFixtureExe(t)
	return makeTGZ(t, []tent{
		{name: "bin/", typ: tar.TypeDir, mode: 0o755},
		{name: "bin/cursor-sdk-bridge", data: exe, mode: 0o755},
		// manifest 里的 bridgeVersion 与假桥握手时自报的版本一致：好包安装时不该有任何警告。
		{name: "manifest.json", data: manifestJSON(HostPlatform(), version, func(m map[string]any) { m["bridgeVersion"] = "1.0.0-fake" })},
		{name: "proto/", typ: tar.TypeDir, mode: 0o755},
		{name: "proto/sdk/v1/control.proto", data: []byte("syntax = \"proto3\";\n")},
	})
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// ---- 假 GitHub ----

type fakeGH struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	Version    string
	Archive    []byte
	APIDigest  bool          // 附件带 digest（默认 true）
	DigestSHA  string        // 非空：digest 用这个值（造冲突）
	APIStatus  int           // 非 0：API 一律回这个状态
	APILimit   bool          // API 回 403 + X-RateLimit-Remaining: 0
	SumsMode   string        // ok（默认）| 404 | <十六进制哈希>：校验文件里写这个值
	Redirect   bool          // 下载先 302 到 /cdn/…
	CutAfter   int           // >0：下载在这么多字节后掐断连接
	CutTimes   int           // 掐断几次（默认 1）
	HangAfter  int           // >0：下载在这么多字节后卡住不动
	ProbeDelay time.Duration // >0：探测请求（Range: bytes=0-0）先等这么久再答复（让别的源先赢探测）
	ResumeFail bool          // 为真：从中间续传的请求（Range 起点 > 0）回 503
	Prerelease bool
	TagName    string // 非空：API 里的 tag_name 用这个（造「不是 X.Y.Z」）
	Hits       map[string]int
}

func newFakeGH(t *testing.T, version string, archive []byte) *fakeGH {
	t.Helper()
	g := &fakeGH{t: t, Version: version, Archive: archive, APIDigest: true, Hits: map[string]int{}, CutTimes: 1}
	g.srv = httptest.NewServer(g)
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGH) hit(p string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Hits[p]++
	return g.Hits[p]
}

func (g *fakeGH) hits(p string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.Hits[p]
}

// tweak 在锁里改假服务器的设置（安装进行时也安全）。
func (g *fakeGH) tweak(f func(*fakeGH)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

// totalHits 是所有路径的请求总数。
func (g *fakeGH) totalHits() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, v := range g.Hits {
		n += v
	}
	return n
}

func (g *fakeGH) etag() string { return `"` + sha256Hex(g.Archive)[:16] + `"` }

func (g *fakeGH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	g.hit(p)
	g.mu.Lock()
	version, archive := g.Version, g.Archive
	g.mu.Unlock()
	platKey, _ := HostPlatform().Key()
	asset := AssetName(platKey)
	switch {
	case p == "/repos/cursor/sdk-bridge/releases/latest" || strings.HasPrefix(p, "/repos/cursor/sdk-bridge/releases/tags/v"):
		if g.APILimit {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(20*time.Minute).Unix()))
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			return
		}
		if g.APIStatus != 0 {
			http.Error(w, "x", g.APIStatus)
			return
		}
		want := version
		if strings.HasPrefix(p, "/repos/cursor/sdk-bridge/releases/tags/v") {
			want = strings.TrimPrefix(p, "/repos/cursor/sdk-bridge/releases/tags/v")
			if want != version {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
		}
		digest := ""
		if g.APIDigest {
			digest = "sha256:" + sha256Hex(archive)
			if g.DigestSHA != "" {
				digest = "sha256:" + g.DigestSHA
			}
		}
		assets := []map[string]any{{"name": asset, "size": len(archive), "digest": digest, "browser_download_url": g.srv.URL + "/dl/" + asset}}
		for _, other := range []string{"linux-x64", "linux-arm64", "darwin-arm64", "darwin-x64"} {
			if n := AssetName(other); n != asset {
				assets = append(assets, map[string]any{"name": n, "size": 1234, "digest": "sha256:" + strings.Repeat("ab", 32)})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		tag := "v" + want
		if g.TagName != "" {
			tag = g.TagName
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": tag, "draft": false, "prerelease": g.Prerelease, "assets": assets})
	case p == "/cursor/sdk-bridge/releases/latest":
		http.Redirect(w, r, g.srv.URL+"/cursor/sdk-bridge/releases/tag/v"+version, http.StatusFound)
	case strings.HasPrefix(p, "/cursor/sdk-bridge/releases/download/v"):
		rest := strings.TrimPrefix(p, "/cursor/sdk-bridge/releases/download/v")
		ver, name, _ := strings.Cut(rest, "/")
		if ver != version {
			http.NotFound(w, r)
			return
		}
		switch name {
		case checksumsAsset:
			switch g.SumsMode {
			case "404":
				http.NotFound(w, r)
			case "", "ok":
				fmt.Fprintf(w, "%s  %s\n%s  other-asset.tar.gz\n", sha256Hex(archive), asset, strings.Repeat("cd", 32))
			default:
				fmt.Fprintf(w, "%s  %s\n", g.SumsMode, asset)
			}
		case asset:
			if g.Redirect {
				http.Redirect(w, r, g.srv.URL+"/cdn/"+asset, http.StatusFound)
				return
			}
			g.serveArchive(w, r, archive)
		default:
			http.NotFound(w, r)
		}
	case p == "/cdn/"+asset:
		g.serveArchive(w, r, archive)
	default:
		http.NotFound(w, r)
	}
}

func (g *fakeGH) serveArchive(w http.ResponseWriter, r *http.Request, data []byte) {
	serveArchiveBytes(g, w, r, data)
}

// serveArchiveBytes 带 Range / If-Range / ETag 地送压缩包；按设定在中途掐断或卡住。
func serveArchiveBytes(g *fakeGH, w http.ResponseWriter, r *http.Request, data []byte) {
	if rng := r.Header.Get("Range"); rng != "" {
		g.mu.Lock()
		delay, resumeFail := g.ProbeDelay, g.ResumeFail
		g.mu.Unlock()
		if rng == "bytes=0-0" && delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if resumeFail && !strings.HasPrefix(rng, "bytes=0-") {
			http.Error(w, "resume not available", http.StatusServiceUnavailable)
			return
		}
	}
	w.Header().Set("ETag", `"`+sha256Hex(data)[:16]+`"`)
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Header.Get("Range") == "" {
		g.mu.Lock()
		cut, hang := g.CutAfter, g.HangAfter
		doCut := cut > 0 && g.CutTimes > 0
		if doCut {
			g.CutTimes--
		}
		g.mu.Unlock()
		if doCut || hang > 0 {
			n := cut
			if hang > 0 && !doCut {
				n = hang
			}
			if n > len(data) {
				n = len(data)
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data[:n])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if doCut {
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						_ = conn.Close()
					}
				}
				return
			}
			<-r.Context().Done() // 卡住，直到客户端放弃
			return
		}
	}
	http.ServeContent(w, r, "archive", time.Time{}, bytes.NewReader(data))
}

// config 造指向这台假 GitHub 的配置；输出写进返回的缓冲（JSON 行）。
func (g *fakeGH) config(t *testing.T, stateDir string) (Config, *syncBuf) {
	t.Helper()
	out := &syncBuf{}
	c := Config{
		StateDir:      stateDir,
		Out:           NewEmitter(out, true, NewRedactor()),
		APIBase:       g.srv.URL,
		ReleaseBase:   g.srv.URL + "/cursor/sdk-bridge/releases",
		OfficialHosts: []string{"127.0.0.1"},
		AllowHTTP:     true,
		APITimeout:    3 * time.Second, ProbeTimeout: 2 * time.Second, StallTimeout: 3 * time.Second, TotalTimeout: 60 * time.Second,
		SelfCheckTimeout: 30 * time.Second,
		RetryBackoff:     -1,
		selfCheckEnv:     fakeBridgeEnv(""),
	}
	return c, out
}

// fakeBridgeEnv 是握手自检时交给「桥」（测试二进制）的环境：让它走 fakebridge.Main；scenario 非空时按场景演。
func fakeBridgeEnv(scenario string) []string {
	env := []string{envAsFake + "=1", "GORACE=atexit_sleep_ms=0"}
	if scenario != "" {
		env = append(env, fakebridge.EnvScenario+"="+scenario)
	}
	return env
}

// syncBuf 是线程安全的缓冲（Emitter 与测试读取不在同一个协程）。
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// events 解析 JSON 行输出。
func (s *syncBuf) events(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(s.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("输出不是 JSON 行：%q（%v）", line, err)
		}
		out = append(out, m)
	}
	return out
}

func (s *syncBuf) has(event string) bool {
	for _, line := range strings.Split(s.String(), "\n") {
		if strings.Contains(line, `"event":"`+event+`"`) {
			return true
		}
	}
	return false
}

// ---- 假镜像（前缀 + 原始地址）----

type fakeMirror struct {
	srv   *httptest.Server
	mu    sync.Mutex
	Data  []byte // 镜像上的压缩包（可被篡改）
	Down  bool
	Token string // 路径里的令牌（脱敏测试）
	Hits  int
	Paths []string

	ProbeDelay time.Duration // >0：探测请求（Range: bytes=0-0）先等这么久再答复
}

func (m *fakeMirror) hitCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Hits
}

func (m *fakeMirror) pathList() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.Paths...)
}

func (m *fakeMirror) tweak(f func(*fakeMirror)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f(m)
}

func newFakeMirror(t *testing.T, data []byte, token string) *fakeMirror {
	t.Helper()
	m := &fakeMirror{Data: data, Token: token}
	m.srv = httptest.NewServer(m)
	t.Cleanup(m.srv.Close)
	return m
}

// prefix 是镜像的前缀写法（含令牌路径）。
func (m *fakeMirror) prefix() string {
	if m.Token != "" {
		return m.srv.URL + "/" + m.Token + "/"
	}
	return m.srv.URL + "/"
}

func (m *fakeMirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.Hits++
	m.Paths = append(m.Paths, r.URL.Path)
	down, data := m.Down, m.Data
	m.mu.Unlock()
	if down {
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	if m.Token != "" && !strings.HasPrefix(r.URL.Path, "/"+m.Token+"/") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !strings.Contains(r.URL.Path, "/releases/download/v") {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Range") == "bytes=0-0" {
		m.mu.Lock()
		delay := m.ProbeDelay
		m.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
	}
	w.Header().Set("ETag", `"m-`+sha256Hex(data)[:12]+`"`)
	http.ServeContent(w, r, "archive", time.Time{}, bytes.NewReader(data))
}

func (m *fakeMirror) spec(name string) string { return name + "=" + m.prefix() }

// mustMirror 解析镜像（测试允许 http）。
func mustMirror(t *testing.T, spec string) Mirror {
	t.Helper()
	mm, err := ParseMirror(spec, true)
	if err != nil {
		t.Fatal(err)
	}
	return mm
}

// readAll 与 io.ReadAll 一样，只是写成测试里短一点的名字。
func readAll(t *testing.T, r io.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// withBuiltin 临时往内置清单里加一条（测试结束恢复）。
func withBuiltin(t *testing.T, version, platKey, sha string, size int64) {
	t.Helper()
	old, had := builtinArchives[version]
	plats := map[string]archiveFact{}
	for k, v := range old {
		plats[k] = v
	}
	plats[platKey] = archiveFact{SHA256: sha, Size: size}
	builtinArchives[version] = plats
	t.Cleanup(func() {
		if had {
			builtinArchives[version] = old
		} else {
			delete(builtinArchives, version)
		}
	})
}

func hostPlatKey(t *testing.T) string {
	t.Helper()
	k, err := HostPlatform().Key()
	if err != nil {
		t.Skipf("本机平台不在官方包的范围内：%v", err)
	}
	return k
}
