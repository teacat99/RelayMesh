package bridgeinst

import (
	"archive/tar"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// instEnv 是一次安装实验：假 GitHub（可换版本与压缩包）、状态目录、配置与输出缓冲。
type instEnv struct {
	t     *testing.T
	g     *fakeGH
	c     Config
	out   *syncBuf
	state string
	l     Layout
}

func newInstEnv(t *testing.T, version string) *instEnv {
	t.Helper()
	hostPlatKey(t)
	g := newFakeGH(t, version, goodArchive(t, version))
	state := t.TempDir()
	c, out := g.config(t, state)
	return &instEnv{t: t, g: g, c: c, out: out, state: state, l: NewLayout(state)}
}

func (e *instEnv) install(opt InstallOptions) (InstallResult, error) {
	e.t.Helper()
	return e.c.Install(ctxT(e.t), opt)
}

// publish 让假 GitHub 换成另一个版本（压缩包里的 manifest 按版本写）。
func (e *instEnv) publish(version string) []byte {
	e.t.Helper()
	arch := goodArchive(e.t, version)
	e.publishRaw(version, arch)
	return arch
}

func (e *instEnv) publishRaw(version string, arch []byte) {
	e.g.tweak(func(g *fakeGH) { g.Version, g.Archive = version, arch })
}

func (e *instEnv) archive() []byte {
	e.g.mu.Lock()
	defer e.g.mu.Unlock()
	return e.g.Archive
}

func (e *instEnv) downloadPath(version string) string {
	return "/cursor/sdk-bridge/releases/download/v" + version + "/" + AssetName(hostPlatKey(e.t))
}

func (e *instEnv) downloadHits(version string) int { return e.g.hits(e.downloadPath(version)) }

func (e *instEnv) phases() []string {
	var ps []string
	for _, ev := range e.out.events(e.t) {
		if ev["event"] == "phase" {
			ps = append(ps, ev["phase"].(string))
		}
	}
	return ps
}

func (e *instEnv) warnings() []map[string]any {
	var ws []map[string]any
	for _, ev := range e.out.events(e.t) {
		if ev["event"] == "warning" {
			ws = append(ws, ev)
		}
	}
	return ws
}

func (e *instEnv) hasWarning(code, source string) bool {
	for _, w := range e.warnings() {
		if w["code"] == code && (source == "" || w["source"] == source) {
			return true
		}
	}
	return false
}

func (e *instEnv) current() string { return linkTarget(e.t, e.l, linkCurrent) }

func (e *instEnv) previous() string { return linkTarget(e.t, e.l, linkPrevious) }

// assertNoLeftovers：安装结束后不能留下临时目录、残余下载与临时链接。
func (e *instEnv) assertNoLeftovers() {
	e.t.Helper()
	ents, err := os.ReadDir(e.l.Root)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		e.t.Fatal(err)
	}
	for _, en := range ents {
		n := en.Name()
		if strings.HasSuffix(n, ".tmp") || strings.HasPrefix(n, ".check-") || strings.HasPrefix(n, ".old-") || strings.HasPrefix(n, ".link-") {
			e.t.Errorf("残留了 %s", n)
		}
	}
	if sub, _ := os.ReadDir(filepath.Join(e.l.Root, downloadDir)); len(sub) != 0 {
		e.t.Errorf(".dl 里残留了 %d 个文件", len(sub))
	}
}

func indexOf(ss []string, want string) int {
	for i, s := range ss {
		if s == want {
			return i
		}
	}
	return -1
}

func TestInstallHappyPath(t *testing.T) {
	e := newInstEnv(t, "9.9.9")
	res, err := e.install(InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "9.9.9" || res.Source != "github" || res.Previous != "" || res.Verified {
		t.Errorf("结果不对：%+v", res)
	}
	if strings.Join(res.HashSources, ",") != "api,sums" || res.ArchiveSHA256 != sha256Hex(e.archive()) {
		t.Errorf("哈希来源不对：%+v", res)
	}
	exe := loadFixtureExe(t)
	if res.ExeSHA256 != sha256Hex(exe) || res.ExeSize != int64(len(exe)) || res.Downloaded != int64(len(e.archive())) {
		t.Errorf("可执行文件哈希 / 大小 / 下载量不对：%+v", res)
	}
	if res.SelfCheck.Protocol != "sdk.v1" || len(res.SelfCheck.Capabilities) != 12 || res.SelfCheck.BridgeVersion == "" {
		t.Errorf("自检结果不对：%+v", res.SelfCheck)
	}
	if e.current() != "9.9.9" {
		t.Errorf("current = %q", e.current())
	}
	if st, err := os.Stat(e.l.ExePath("9.9.9")); err != nil || st.Mode().Perm() != 0o755 || st.Size() != res.ExeSize {
		t.Errorf("可执行文件不对：%v %v", st, err)
	}
	rec, err := e.l.readRecord("9.9.9")
	if err != nil || rec.ArchiveSHA256 != res.ArchiveSHA256 || rec.ExeSHA256 != res.ExeSHA256 || rec.Source != "github" || rec.Platform != hostPlatKey(t) ||
		rec.InstalledAt == "" || rec.ShimVersion == "" || strings.Join(rec.HashSources, ",") != "api,sums" || rec.ArchiveSize != int64(len(e.archive())) ||
		rec.SDKVersion != "9.9.9" || rec.BridgeVersion == "" || rec.ManifestSHA256 == "" {
		t.Errorf("安装记录不对：%+v %v", rec, err)
	}
	if got := e.l.readLastSource(); got != "github" {
		t.Errorf("last-source = %q", got)
	}
	// 阶段顺序。
	ps := e.phases()
	last := -1
	for _, want := range []string{"resolve", "trust", "download", "verify", "unpack", "selfcheck", "activate"} {
		i := indexOf(ps, want)
		if i < 0 || i < last {
			t.Errorf("阶段 %q 缺失或顺序不对：%v", want, ps)
		}
		last = i
	}
	if !e.out.has("progress") {
		t.Error("下载应当有进度事件")
	}
	if ws := e.warnings(); len(ws) != 0 {
		t.Errorf("好包安装不该有警告：%v", ws)
	}
	e.assertNoLeftovers()
	if st, err := os.Stat(e.l.Root); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("桥的安装目录应当是 0700：%v %v", st, err)
	}
	// 装好之后 status 能认出来、完整性一致。
	st := Inspect(e.l, HostPlatform(), "", "", lookNone, true)
	if st.Source != SourceInstalled || st.Integrity != "ok" || !st.ManifestOK || st.Version != "9.9.9" {
		t.Errorf("装好之后的状态不对：%+v", st)
	}
}

func TestInstallSpecificVersionAndNotFound(t *testing.T) {
	e := newInstEnv(t, "9.9.9")
	for _, v := range []string{"v9.9.9", "9.9.9"} {
		if _, err := e.install(InstallOptions{Version: v, Force: true}); err != nil {
			t.Fatalf("version=%q：%v", v, err)
		}
	}
	// 官方没有的版本：不动任何东西。
	before := e.current()
	if _, err := e.install(InstallOptions{Version: "1.2.3"}); CodeOf(err) != CodeVersionNotFound {
		t.Errorf("应当 version_not_found：%v", err)
	}
	if e.current() != before {
		t.Error("失败的安装不该动 current")
	}
	for _, bad := range []string{"../../etc", "9.9", "latest;rm", "9.9.9/../x"} {
		if _, err := e.install(InstallOptions{Version: bad}); CodeOf(err) != CodeInvalidArgument {
			t.Errorf("版本 %q 应当 invalid_argument：%v", bad, err)
		}
	}
	// 全新的状态目录上：参数写错既不发请求也不建目录。
	fresh := newInstEnv(t, "9.9.9")
	for _, opt := range []InstallOptions{{Version: "../../etc"}, {Source: "no-such-mirror"}} {
		if _, err := fresh.install(opt); CodeOf(err) != CodeInvalidArgument {
			t.Errorf("%+v 应当 invalid_argument：%v", opt, err)
		}
	}
	if fresh.g.totalHits() != 0 {
		t.Error("参数错误不该发网络请求")
	}
	if _, statErr := os.Stat(fresh.l.Root); statErr == nil {
		t.Error("参数错误不该建安装目录")
	}
	// 参数错误先于网络：未知的下载源名不发任何请求。
	hitsBefore := e.g.totalHits()
	if _, err := e.install(InstallOptions{Source: "no-such-mirror"}); CodeOf(err) != CodeInvalidArgument {
		t.Errorf("未知下载源应当 invalid_argument：%v", err)
	}
	if e.g.totalHits() != hitsBefore {
		t.Error("参数错误不该先发网络请求")
	}
}

func TestInstallAlreadyLatestAndForce(t *testing.T) {
	e := newInstEnv(t, "9.9.9")
	if _, err := e.install(InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	dl := e.downloadHits("9.9.9")
	res, err := e.install(InstallOptions{})
	if CodeOf(err) != CodeAlreadyLatest || res.Version != "9.9.9" {
		t.Fatalf("再装一次应当 already_latest：%+v %v", res, err)
	}
	if e.downloadHits("9.9.9") != dl {
		t.Error("已经是最新，不该再下载")
	}
	// --force：重装，previous 不能被自己顶掉。
	res, err = e.install(InstallOptions{Force: true})
	if err != nil || res.Previous != "" {
		t.Fatalf("--force：%+v %v", res, err)
	}
	if e.downloadHits("9.9.9") != dl+1 {
		t.Error("--force 应当重新下载")
	}
	if got := e.previous(); got != "" {
		t.Errorf("重装同一个版本不该产生 previous：%q", got)
	}
	e.assertNoLeftovers()
	// current 指向的文件没了：不算「已经是最新」，照常重装。
	_ = os.Remove(e.l.ExePath("9.9.9"))
	if _, err := e.install(InstallOptions{}); err != nil {
		t.Fatalf("文件没了应当能重装：%v", err)
	}
	if st := Inspect(e.l, HostPlatform(), "", "", lookNone, true); st.Integrity != "ok" {
		t.Errorf("重装后完整性：%+v", st)
	}
}

func TestInstallUpdateKeepsOnlyCurrentAndPrevious(t *testing.T) {
	e := newInstEnv(t, "9.9.1")
	if _, err := e.install(InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	e.publish("9.9.2")
	res, err := e.install(InstallOptions{})
	if err != nil || res.Previous != "9.9.1" || len(res.Pruned) != 0 {
		t.Fatalf("第二次安装：%+v %v", res, err)
	}
	if e.current() != "9.9.2" || e.previous() != "9.9.1" {
		t.Fatalf("链接不对：current=%q previous=%q", e.current(), e.previous())
	}
	e.publish("9.9.3")
	res, err = e.install(InstallOptions{})
	if err != nil || res.Previous != "9.9.2" || strings.Join(res.Pruned, ",") != "9.9.1" {
		t.Fatalf("第三次安装：%+v %v", res, err)
	}
	if vs := e.l.versions(); strings.Join(vs, ",") != "9.9.3,9.9.2" {
		t.Errorf("只该留 current 与 previous：%v", vs)
	}
	// 回退：对调。
	rb, err := e.c.Rollback(ctxT(t))
	if err != nil || rb.From != "9.9.3" || rb.To != "9.9.2" || rb.SelfCheck.Protocol != "sdk.v1" {
		t.Fatalf("回退：%+v %v", rb, err)
	}
	if e.current() != "9.9.2" || e.previous() != "9.9.3" {
		t.Errorf("回退后链接不对：current=%q previous=%q", e.current(), e.previous())
	}
	// 回退之后再装最新的 9.9.3（它正是 previous）：重装它，previous 变成刚离开的 9.9.2。
	res, err = e.install(InstallOptions{})
	if err != nil || e.current() != "9.9.3" || e.previous() != "9.9.2" || res.Previous != "9.9.2" {
		t.Fatalf("回退后再安装：%+v %v current=%q previous=%q", res, err, e.current(), e.previous())
	}
	e.assertNoLeftovers()
}

func TestRollbackErrors(t *testing.T) {
	e := newInstEnv(t, "9.9.9")
	// 什么都没装过。
	if _, err := e.c.Rollback(ctxT(t)); CodeOf(err) != CodeNoPrevious {
		t.Errorf("没装过应当 no_previous：%v", err)
	}
	if _, err := e.install(InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.Rollback(ctxT(t)); CodeOf(err) != CodeNoPrevious {
		t.Errorf("只有一个版本应当 no_previous：%v", err)
	}
	// previous 起不来：不切换。
	e.publish("9.9.10")
	if _, err := e.install(InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	e.c.selfCheckEnv = fakeBridgeEnv(`{"earlyExit":{"code":3,"stderr":"boom: previous is broken"}}`)
	_, err := e.c.Rollback(ctxT(t))
	if CodeOf(err) != CodeSelfcheckFailed || !strings.Contains(err.Error(), "没有切换") || !strings.Contains(err.Error(), "boom") {
		t.Errorf("previous 起不来应当 selfcheck_failed 且说明没切换：%v", err)
	}
	if e.current() != "9.9.10" || e.previous() != "9.9.9" {
		t.Errorf("失败的回退不该改链接：current=%q previous=%q", e.current(), e.previous())
	}
	// previous 的文件没了：no_previous。
	e.c.selfCheckEnv = fakeBridgeEnv("")
	_ = os.RemoveAll(e.l.VersionDir("9.9.9"))
	if _, err := e.c.Rollback(ctxT(t)); CodeOf(err) != CodeNoPrevious {
		t.Errorf("previous 的文件没了应当 no_previous：%v", err)
	}
	e.assertNoLeftovers()
}

func TestInstallFailedSelfCheckNeverSwitches(t *testing.T) {
	scenarios := map[string]string{
		"启动就退出":    `{"earlyExit":{"code":3,"stderr":"boom: error while loading shared libraries: libfoo.so"}}`,
		"协议不对":     `{"protocol":"sdk.v9"}`,
		"缺必需的能力":   `{"capabilities":["agent.create"]}`,
		"没有 ready": `{"noReady":true}`,
	}
	for name, sc := range scenarios {
		t.Run(name, func(t *testing.T) {
			e := newInstEnv(t, "9.9.9")
			e.c.selfCheckEnv = fakeBridgeEnv(sc)
			e.c.SelfCheckTimeout = 3 * time.Second
			_, err := e.install(InstallOptions{})
			if CodeOf(err) != CodeSelfcheckFailed {
				t.Fatalf("应当 selfcheck_failed：%v", err)
			}
			if e.current() != "" {
				t.Errorf("自检失败不该切换 current：%q", e.current())
			}
			if _, statErr := os.Stat(e.l.VersionDir("9.9.9")); statErr == nil {
				t.Error("自检失败不该留下版本目录")
			}
			e.assertNoLeftovers()
			if name == "启动就退出" && !strings.Contains(err.Error(), "libfoo.so") {
				t.Errorf("应当附上桥输出的末尾几行：%v", err)
			}
		})
	}
	// 更新时自检失败：旧版本原封不动。
	e := newInstEnv(t, "9.9.1")
	if _, err := e.install(InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	e.publish("9.9.2")
	e.c.selfCheckEnv = fakeBridgeEnv(`{"earlyExit":{"code":3,"stderr":"boom"}}`)
	if _, err := e.install(InstallOptions{}); CodeOf(err) != CodeSelfcheckFailed {
		t.Fatalf("更新自检失败：%v", err)
	}
	if e.current() != "9.9.1" || e.previous() != "" {
		t.Errorf("更新失败不该动旧版本：current=%q previous=%q", e.current(), e.previous())
	}
	if st := Inspect(e.l, HostPlatform(), "", "", lookNone, true); st.Integrity != "ok" || st.Version != "9.9.1" {
		t.Errorf("旧版本应当完好：%+v", st)
	}
	e.assertNoLeftovers()
}

// readFakeLog 读假桥的请求日志（每行一个 JSON）。
func readFakeLog(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var recs []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("假桥日志不是 JSON 行：%q", line)
		}
		recs = append(recs, m)
	}
	return recs
}

func TestInstallSelfCheckNeedsNoKey(t *testing.T) {
	// 自检不需要 Cursor Key，也不该把本机环境里的 Key 交给被检查的桥；桥拿到的是私有的 HOME / TMPDIR / 工作目录。
	t.Setenv("CURSOR_API_KEY", "sk-test-should-never-reach-the-bridge")
	e := newInstEnv(t, "9.9.9")
	logPath := filepath.Join(t.TempDir(), "fake.log")
	e.c.selfCheckEnv = append(fakeBridgeEnv(""), fakebridge.EnvLog+"="+logPath)
	if _, err := e.install(InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	var starts int
	for _, rec := range readFakeLog(t, logPath) {
		if rec["kind"] != "start" {
			continue
		}
		starts++
		if rec["keyInEnv"] != false {
			t.Errorf("Key 泄漏到了自检环境里：%v", rec["keyInEnv"])
		}
		names, _ := rec["envNames"].([]any)
		for _, n := range names {
			if strings.EqualFold(n.(string), "CURSOR_API_KEY") {
				t.Error("自检环境里不该有 CURSOR_API_KEY 这个变量")
			}
		}
		tmp, _ := rec["tmpdir"].(string)
		ws, _ := rec["workspace"].(string)
		if !strings.Contains(tmp, string(filepath.Separator)+".check-") || !strings.Contains(ws, string(filepath.Separator)+".check-") {
			t.Errorf("自检的 TMPDIR / 工作目录应当是私有的临时目录：tmp=%q ws=%q", tmp, ws)
		}
		if entries, _ := rec["tmpEntries"].([]any); len(entries) != 0 {
			t.Errorf("私有 TMPDIR 启动时应当是空的：%v", entries)
		}
	}
	if starts != 1 {
		t.Errorf("假桥应当恰好被启动一次，实际 %d 次", starts)
	}
}

func TestInstallMirrors(t *testing.T) {
	t.Run("官方不通，镜像顶上", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		m := newFakeMirror(t, e.archive(), "")
		e.c.Mirrors = []Mirror{mustMirror(t, m.spec("fast"))}
		e.c.ReleaseBase = "http://127.0.0.1:1/cursor/sdk-bridge/releases" // 官方下载地址不可达；API 仍可用
		res, err := e.install(InstallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Source != "fast" || e.current() != "9.9.9" || e.l.readLastSource() != "fast" {
			t.Errorf("应当用镜像装好：%+v current=%q last=%q", res, e.current(), e.l.readLastSource())
		}
		if !e.out.has("probe") {
			t.Error("多个候选应当有探测事件")
		}
		e.assertNoLeftovers()
	})

	t.Run("镜像先答复却是坏的：哈希不符，丢弃并回到官方", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		tampered := append([]byte{}, e.archive()...)
		tampered[len(tampered)/2] ^= 0xff // 大小不变，探测发现不了，只有哈希能发现
		m := newFakeMirror(t, tampered, "")
		e.c.Mirrors = []Mirror{mustMirror(t, m.spec("evil"))}
		e.g.tweak(func(g *fakeGH) { g.ProbeDelay = 600 * time.Millisecond }) // 让镜像赢得探测
		res, err := e.install(InstallOptions{})
		if err != nil {
			t.Fatalf("官方源是好的，应当最终成功：%v", err)
		}
		if res.Source != "github" {
			t.Errorf("被篡改的镜像不能当来源：%+v", res)
		}
		if !e.hasWarning(CodeHashMismatch, "evil") {
			t.Errorf("镜像给了坏文件就应当有 hash_mismatch 警告：%v", e.warnings())
		}
		if got, _ := os.ReadFile(e.l.ExePath("9.9.9")); sha256Hex(got) != sha256Hex(loadFixtureExe(t)) {
			t.Error("装进去的不是官方的可执行文件")
		}
		if e.l.readLastSource() != "github" {
			t.Errorf("last-source 应当记成功的官方源：%q", e.l.readLastSource())
		}
		e.assertNoLeftovers()
	})

	t.Run("只选了被篡改的镜像：拒绝，不动 current", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		tampered := append([]byte{}, e.archive()...)
		tampered[100] ^= 0xff
		m := newFakeMirror(t, tampered, "")
		e.c.Mirrors = []Mirror{mustMirror(t, m.spec("evil"))}
		_, err := e.install(InstallOptions{Source: "evil"})
		if CodeOf(err) != CodeHashMismatch {
			t.Fatalf("应当 hash_mismatch：%v", err)
		}
		if e.current() != "" {
			t.Error("哈希不符不该切换")
		}
		if e.downloadHits("9.9.9") != 0 {
			t.Error("点名只用镜像时不该碰官方下载地址")
		}
		if n := m.hitCount(); n != 1 {
			t.Errorf("被标坏的镜像不该再试：下载了 %d 次", n)
		}
		e.assertNoLeftovers()
	})

	t.Run("点名 github 时不碰镜像", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		m := newFakeMirror(t, e.archive(), "")
		e.c.Mirrors = []Mirror{mustMirror(t, m.spec("fast"))}
		if _, err := e.install(InstallOptions{Source: "github"}); err != nil {
			t.Fatal(err)
		}
		if n := m.hitCount(); n != 0 {
			t.Errorf("点名 github 不该访问镜像（%d 次）", n)
		}
	})

	t.Run("点名镜像时只用那个镜像", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		m := newFakeMirror(t, e.archive(), "")
		e.c.Mirrors = []Mirror{mustMirror(t, m.spec("fast"))}
		res, err := e.install(InstallOptions{Source: "fast"})
		if err != nil || res.Source != "fast" {
			t.Fatalf("%+v %v", res, err)
		}
		if e.downloadHits("9.9.9") != 0 {
			t.Error("点名镜像时不该访问官方下载地址")
		}
		if e.out.has("probe") {
			t.Error("点名了就不探测")
		}
	})

	t.Run("校验文件只经官方，镜像不能代拿", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.g.tweak(func(g *fakeGH) { g.APIDigest = false }) // 逼它去取校验文件
		m := newFakeMirror(t, e.archive(), "")
		e.c.Mirrors = []Mirror{mustMirror(t, m.spec("fast"))}
		res, err := e.install(InstallOptions{Source: "fast"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(res.HashSources, ",") != "sums" {
			t.Errorf("哈希来源应当只有校验文件：%v", res.HashSources)
		}
		if e.g.hits("/cursor/sdk-bridge/releases/download/v9.9.9/"+checksumsAsset) == 0 {
			t.Error("没有别的依据时应当向官方取校验文件")
		}
		for _, p := range m.pathList() {
			if strings.Contains(p, checksumsAsset) {
				t.Errorf("校验文件不该经镜像取：%s", p)
			}
		}
	})

	t.Run("官方先连续失败两次，第三次换镜像", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		m := newFakeMirror(t, e.archive(), "")
		m.tweak(func(m *fakeMirror) { m.ProbeDelay = 600 * time.Millisecond }) // 让官方赢得探测、排第一
		e.c.Mirrors = []Mirror{mustMirror(t, m.spec("fast"))}
		e.g.tweak(func(g *fakeGH) {
			g.CutAfter, g.CutTimes = len(g.Archive)/3, 1 // 第一次下载传到三分之一断开
			g.ResumeFail = true                          // 续传请求回 503
		})
		res, err := e.install(InstallOptions{})
		if err != nil {
			t.Fatalf("官方连断两次、镜像是好的，应当最终成功：%v", err)
		}
		if res.Source != "fast" || res.ArchiveSHA256 != sha256Hex(e.archive()) || e.current() != "9.9.9" {
			t.Errorf("应当第三次换成镜像并装好：%+v", res)
		}
		if n := len(e.warnings()); n != 2 {
			t.Errorf("前两次失败各留一条警告，实际 %d 条：%v", n, e.warnings())
		}
		if !e.hasWarning(CodeNoNetwork, "github") {
			t.Errorf("警告应当点名失败的源：%v", e.warnings())
		}
		if e.downloadHits("9.9.9") != 3 { // 探测 1 次 + 下载 1 次 + 续传 1 次
			t.Errorf("官方应当被访问 3 次（探测、下载、续传），实际 %d", e.downloadHits("9.9.9"))
		}
		e.assertNoLeftovers()
	})

	t.Run("镜像与官方都不通：no_network，最多试 3 次", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		m := newFakeMirror(t, e.archive(), "")
		m.tweak(func(m *fakeMirror) { m.Down = true })
		e.c.Mirrors = []Mirror{mustMirror(t, m.spec("fast"))}
		e.c.ReleaseBase = "http://127.0.0.1:1/cursor/sdk-bridge/releases"
		_, err := e.install(InstallOptions{})
		if CodeOf(err) != CodeNoNetwork {
			t.Fatalf("应当 no_network：%v", err)
		}
		if e.current() != "" {
			t.Error("下载失败不该切换")
		}
		if n := len(e.warnings()); n != 2 { // 3 次尝试，前两次失败各一条「换个机会再试」，第三次的失败就是最终错误
			t.Errorf("应当恰好试 3 次（2 条重试警告），实际警告 %d 条：%v", n, e.warnings())
		}
		e.assertNoLeftovers()
	})
}

func TestInstallResumesAfterInterruption(t *testing.T) {
	e := newInstEnv(t, "9.9.9")
	e.g.tweak(func(g *fakeGH) { g.CutAfter, g.CutTimes = len(g.Archive)/2, 1 }) // 第一次传到一半断开
	res, err := e.install(InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Source != "github" || e.downloadHits("9.9.9") != 2 {
		t.Errorf("应当断点续传、下载两次：%+v hits=%d", res, e.downloadHits("9.9.9"))
	}
	ws := e.warnings()
	if len(ws) != 1 || ws[0]["code"] != CodeNoNetwork || ws[0]["source"] != "github" {
		t.Fatalf("中断应当留一条警告：%v", ws)
	}
	if msg, _ := ws[0]["message"].(string); !strings.Contains(msg, "下载中断") && !strings.Contains(msg, "unexpected EOF") && msg == "" {
		t.Errorf("警告应当带一句人话：%v", ws[0])
	}
	if res.ArchiveSHA256 != sha256Hex(e.archive()) || res.Downloaded != int64(len(e.archive())) {
		t.Errorf("续传后的文件应当与官方完全一致：%+v", res)
	}
	e.assertNoLeftovers()
}

func TestInstallDiskSpaceAndBusyAndCleanup(t *testing.T) {
	t.Run("磁盘空间不足", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.c.MinFreeBytes = 1 << 60
		_, err := e.install(InstallOptions{})
		if CodeOf(err) != CodeDiskSpace {
			t.Fatalf("应当 disk_space：%v", err)
		}
		if e.downloadHits("9.9.9") != 0 {
			t.Error("空间不够不该下载")
		}
		e.assertNoLeftovers()
	})
	t.Run("同时只有一个安装", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		if err := e.l.ensureRoot(); err != nil {
			t.Fatal(err)
		}
		unlock, err := lockLayout(e.l)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.install(InstallOptions{}); CodeOf(err) != CodeBusy {
			t.Errorf("安装应当 busy：%v", err)
		}
		if _, err := e.c.Rollback(ctxT(t)); CodeOf(err) != CodeBusy {
			t.Errorf("回退应当 busy：%v", err)
		}
		if e.g.totalHits() != 0 {
			t.Error("busy 时不该发网络请求")
		}
		unlock()
		if _, err := e.install(InstallOptions{}); err != nil {
			t.Errorf("锁放开之后应当能装：%v", err)
		}
	})
	t.Run("清掉过期的残留", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		if err := e.l.ensureRoot(); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-3 * time.Hour)
		for _, n := range []string{"9.9.9.tmp", ".check-zzz", ".old-1.0.0-1"} {
			p := filepath.Join(e.l.Root, n)
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(p, old, old)
		}
		if err := os.MkdirAll(filepath.Join(e.l.Root, downloadDir), 0o700); err != nil {
			t.Fatal(err)
		}
		part := filepath.Join(e.l.Root, downloadDir, "left-over.part")
		_ = os.WriteFile(part, []byte("x"), 0o600)
		_ = os.Chtimes(part, old, old)
		if _, err := e.install(InstallOptions{}); err != nil {
			t.Fatal(err)
		}
		e.assertNoLeftovers()
		if _, err := os.Stat(part); err == nil {
			t.Error("过期的下载残留应当被清掉")
		}
	})
}

func TestInstallRejectsBadPackages(t *testing.T) {
	plat := HostPlatform()
	okManifest := manifestJSON(plat, "9.9.9", nil)
	cases := map[string]struct {
		arch []byte
		code string
	}{
		"路径穿越": {makeTGZ(t, []tent{
			{name: "../evil", data: []byte("x")},
			{name: "bin/cursor-sdk-bridge", data: []byte("x"), mode: 0o755},
			{name: "manifest.json", data: okManifest},
		}), CodeUnpackUnsafe},
		"符号链接": {makeTGZ(t, []tent{
			{name: "bin/cursor-sdk-bridge", typ: tar.TypeSymlink, link: "/bin/sh"},
			{name: "manifest.json", data: okManifest},
		}), CodeUnpackUnsafe},
		"下错平台": {makeTGZ(t, []tent{
			{name: "bin/cursor-sdk-bridge", data: []byte("x"), mode: 0o755},
			{name: "manifest.json", data: manifestJSON(plat, "9.9.9", func(m map[string]any) { m["os"] = "windows" })},
		}), CodeBadPackage},
		"缺入口":   {makeTGZ(t, []tent{{name: "manifest.json", data: okManifest}}), CodeBadPackage},
		"不是压缩包": {[]byte("<html>404</html>"), CodeBadPackage},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := newInstEnv(t, "9.9.9")
			e.publishRaw("9.9.9", tc.arch) // 哈希来自这个包自己（接口 digest + 校验文件），所以哈希核对通过，要靠解包把关
			_, err := e.install(InstallOptions{})
			if CodeOf(err) != tc.code {
				t.Fatalf("应当 %s：%v", tc.code, err)
			}
			if e.current() != "" {
				t.Error("坏包不该切换")
			}
			for _, escaped := range []string{filepath.Join(e.l.Root, "evil"), filepath.Join(e.state, "evil")} {
				if _, statErr := os.Stat(escaped); statErr == nil {
					t.Errorf("包里的文件逃出了解包目录：%s", escaped)
				}
			}
			e.assertNoLeftovers()
		})
	}
}

func TestInstallWarnsWhenManifestVersionDiffers(t *testing.T) {
	e := newInstEnv(t, "9.9.9")
	e.publishRaw("9.9.9", goodArchive(t, "9.9.8")) // manifest 里写的是 9.9.8
	if _, err := e.install(InstallOptions{}); err != nil {
		t.Fatalf("哈希核对过的包，manifest 版本不同只警告：%v", err)
	}
	if !e.hasWarning("manifest_version_differs", "") {
		t.Errorf("应当有 manifest_version_differs 警告：%v", e.warnings())
	}
}

func TestInstallWarnsWhenBridgeVersionDiffers(t *testing.T) {
	e := newInstEnv(t, "9.9.9")
	e.c.selfCheckEnv = fakeBridgeEnv(`{"bridgeVersion":"2.5.0"}`) // 桥自报 2.5.0，manifest 写的是 1.0.0-fake
	res, err := e.install(InstallOptions{})
	if err != nil {
		t.Fatalf("版本说法不一致只警告，不拒绝：%v", err)
	}
	if res.SelfCheck.BridgeVersion != "2.5.0" || !e.hasWarning("bridge_version_differs", "") {
		t.Errorf("应当有 bridge_version_differs 警告：%+v %v", res.SelfCheck, e.warnings())
	}
}

func TestInstallHashEvidenceFlows(t *testing.T) {
	plat := hostPlatKey(t)
	t.Run("接口限额时靠校验文件装", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.g.tweak(func(g *fakeGH) { g.APILimit = true })
		res, err := e.install(InstallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(res.HashSources, ",") != "sums" || res.Verified {
			t.Errorf("只有校验文件一条依据：%+v", res)
		}
	})
	t.Run("接口不通但内置清单认识这个版本", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		withBuiltin(t, "9.9.9", plat, sha256Hex(e.archive()), int64(len(e.archive())))
		e.g.tweak(func(g *fakeGH) { g.APIStatus = 500 })
		res, err := e.install(InstallOptions{Version: "9.9.9"})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Verified || strings.Join(res.HashSources, ",") != "builtin,sums" {
			t.Errorf("应当内置 + 校验文件：%+v", res)
		}
	})
	t.Run("内置清单与官方不一致：拒绝", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		withBuiltin(t, "9.9.9", plat, strings.Repeat("ab", 32), int64(len(e.archive())))
		_, err := e.install(InstallOptions{})
		if CodeOf(err) != CodeHashConflict {
			t.Fatalf("应当 hash_conflict：%v", err)
		}
		if e.downloadHits("9.9.9") != 0 || e.current() != "" {
			t.Error("依据冲突不该下载或切换")
		}
	})
	t.Run("没有任何可信依据：拒绝并指路，手工钉之后可装", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.g.tweak(func(g *fakeGH) { g.APIDigest, g.SumsMode = false, "404" })
		_, err := e.install(InstallOptions{})
		if CodeOf(err) != CodeNoTrustedHash || !strings.Contains(err.Error(), "--archive-sha256") {
			t.Fatalf("应当 no_trusted_hash 并指路：%v", err)
		}
		if e.downloadHits("9.9.9") != 0 {
			t.Error("没有可信哈希就不该下载")
		}
		e.c.ArchiveSHA256 = sha256Hex(e.archive())
		if res, err := e.install(InstallOptions{}); err != nil || strings.Join(res.HashSources, ",") != "pin" {
			t.Fatalf("手工钉之后应当能装：%+v %v", res, err)
		}
	})
	t.Run("手工钉错了：拒绝", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.c.ArchiveSHA256 = strings.Repeat("cd", 32)
		if _, err := e.install(InstallOptions{}); CodeOf(err) != CodeHashConflict {
			t.Fatalf("钉的值与官方不一致应当 hash_conflict：%v", err)
		}
	})
	t.Run("官方说是 X，下载下来的却不是 X：拒绝", func(t *testing.T) {
		// 接口与校验文件都说是 good 的哈希，但下载到的内容被换过（比如 CDN 被污染）。
		e := newInstEnv(t, "9.9.9")
		good := e.archive()
		poisoned := append([]byte{}, good...)
		poisoned[len(poisoned)/3] ^= 0x55
		e.publishRaw("9.9.9", poisoned)
		e.g.tweak(func(g *fakeGH) { g.DigestSHA, g.SumsMode = sha256Hex(good), sha256Hex(good) })
		_, err := e.install(InstallOptions{})
		if CodeOf(err) != CodeHashMismatch {
			t.Fatalf("应当 hash_mismatch：%v", err)
		}
		if e.current() != "" {
			t.Error("哈希不符不该切换")
		}
		e.assertNoLeftovers()
	})
}

func TestInstallOutputNeverLeaksMirrorPrefix(t *testing.T) {
	e := newInstEnv(t, "9.9.9")
	good := newFakeMirror(t, e.archive(), "tok_SECRET99")
	bad := newFakeMirror(t, []byte("not an archive"), "tok_OTHER77")
	down := newFakeMirror(t, nil, "tok_DOWN55")
	down.tweak(func(m *fakeMirror) { m.Down = true })
	e.c.Mirrors = []Mirror{mustMirror(t, good.spec("good")), mustMirror(t, bad.spec("bad")), mustMirror(t, down.spec("down"))}
	for _, opt := range []InstallOptions{{}, {Source: "bad"}, {Source: "down"}, {Source: "good", Force: true}} {
		_, _ = e.install(opt)
	}
	_, _ = e.c.Check(ctxT(t), true)
	all := e.out.String()
	for _, secret := range []string{"tok_SECRET99", "tok_OTHER77", "tok_DOWN55", good.srv.URL + "/tok_", bad.srv.URL + "/tok_", down.srv.URL + "/tok_"} {
		if strings.Contains(all, secret) {
			t.Errorf("输出里出现了镜像的秘密 %q", secret)
		}
	}
	if !strings.Contains(all, `"good"`) || !strings.Contains(all, `"bad"`) {
		t.Error("输出里应当出现镜像的名字")
	}
}

func TestInstallTotalTimeoutAndCancel(t *testing.T) {
	t.Run("总时限用完", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.g.tweak(func(g *fakeGH) { g.HangAfter = 4096 })
		e.c.TotalTimeout = 600 * time.Millisecond
		e.c.StallTimeout = 30 * time.Second
		t0 := time.Now()
		_, err := e.install(InstallOptions{})
		if CodeOf(err) != CodeNoNetwork || !strings.Contains(err.Error(), "总时间") {
			t.Fatalf("总时限用完应当 no_network 并说明：%v", err)
		}
		if time.Since(t0) > 10*time.Second {
			t.Errorf("总时限没生效：%v", time.Since(t0))
		}
		if e.current() != "" {
			t.Error("超时不该切换")
		}
		e.assertNoLeftovers()
	})
	t.Run("停滞超时", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.g.tweak(func(g *fakeGH) { g.HangAfter = 4096 })
		e.c.StallTimeout = 500 * time.Millisecond
		e.c.MaxAttempts = 1
		t0 := time.Now()
		_, err := e.install(InstallOptions{})
		if CodeOf(err) != CodeNoNetwork || !strings.Contains(err.Error(), "没有进展") {
			t.Fatalf("停滞应当 no_network 并说明：%v", err)
		}
		if time.Since(t0) > 10*time.Second {
			t.Errorf("停滞检测没生效：%v", time.Since(t0))
		}
		e.assertNoLeftovers()
	})
	t.Run("被取消", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.g.tweak(func(g *fakeGH) { g.HangAfter = 4096 })
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(500*time.Millisecond, cancel)
		defer cancel()
		_, err := e.c.Install(ctx, InstallOptions{})
		if err == nil || ctx.Err() == nil {
			t.Fatalf("被取消应当失败：%v", err)
		}
		if e.current() != "" {
			t.Error("取消不该切换")
		}
		e.assertNoLeftovers()
	})
}

func TestInstallUnsupportedPlatform(t *testing.T) {
	e := newInstEnv(t, "9.9.9")
	e.c.Platform = Platform{OS: "windows", Arch: "amd64"}
	if _, err := e.install(InstallOptions{}); CodeOf(err) != CodeUnsupportedPlatform {
		t.Errorf("Windows 应当 unsupported_platform：%v", err)
	}
	if _, err := e.c.Check(ctxT(t), false); CodeOf(err) != CodeUnsupportedPlatform {
		t.Errorf("check 在 Windows 也应当 unsupported_platform：%v", err)
	}
	if _, err := e.c.Rollback(ctxT(t)); CodeOf(err) != CodeUnsupportedPlatform {
		t.Errorf("rollback 在 Windows 也应当 unsupported_platform：%v", err)
	}
	if e.g.totalHits() != 0 {
		t.Error("不支持的平台不该发网络请求")
	}
	if _, err := os.Stat(e.l.Root); err == nil {
		t.Error("不支持的平台不该建安装目录")
	}
}

func TestCheck(t *testing.T) {
	e := newInstEnv(t, "9.9.1")
	// 没装过。
	res, err := e.c.Check(ctxT(t), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Installed != "" || res.Latest != "9.9.1" || !res.UpdateAvailable || res.Via != "api" || res.Verified || res.CheckedAt == "" ||
		strings.Join(res.HashSources, ",") != "api" || res.Platform != hostPlatKey(t) || len(res.Probe) != 0 {
		t.Errorf("没装过时的检查结果不对：%+v", res)
	}
	if e.downloadHits("9.9.1") != 0 || e.g.hits("/cursor/sdk-bridge/releases/download/v9.9.1/"+checksumsAsset) != 0 {
		t.Error("check 只查版本，不下载、不取校验文件")
	}
	if _, statErr := os.Stat(e.l.Root); statErr == nil {
		t.Error("check 不该建安装目录")
	}
	// 装好之后：已是最新。
	if _, err := e.install(InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err = e.c.Check(ctxT(t), false); err != nil || res.Installed != "9.9.1" || res.UpdateAvailable {
		t.Errorf("已是最新：%+v %v", res, err)
	}
	// 官方出了新版本。
	e.publish("9.9.2")
	if res, err = e.c.Check(ctxT(t), false); err != nil || res.Latest != "9.9.2" || res.Installed != "9.9.1" || !res.UpdateAvailable {
		t.Errorf("有新版本：%+v %v", res, err)
	}
	// 装的比官方最新的还新（比如装了测试版）：不提示更新。
	e.publish("9.9.0")
	if res, err = e.c.Check(ctxT(t), false); err != nil || res.UpdateAvailable {
		t.Errorf("本地更新时不该提示更新：%+v %v", res, err)
	}
	e.publish("9.9.2")
	// --probe：并行探测各下载源，不下载。
	m := newFakeMirror(t, e.archive(), "")
	e.c.Mirrors = []Mirror{mustMirror(t, m.spec("fast"))}
	res, err = e.c.Check(ctxT(t), true)
	if err != nil || len(res.Probe) != 2 || !res.Probe[0].OK || !res.Probe[1].OK {
		t.Fatalf("探测结果不对：%+v %v", res, err)
	}
	names := res.Probe[0].Source + "," + res.Probe[1].Source
	if names != "github,fast" {
		t.Errorf("探测结果应当按候选顺序列出：%s", names)
	}
	if !e.out.has("probe") {
		t.Error("应当有探测事件")
	}
}

func TestCheckHashConflictAndLimited(t *testing.T) {
	plat := hostPlatKey(t)
	t.Run("内置清单与官方接口冲突", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		withBuiltin(t, "9.9.9", plat, strings.Repeat("ab", 32), int64(len(e.archive())))
		if _, err := e.c.Check(ctxT(t), false); CodeOf(err) != CodeHashConflict {
			t.Errorf("应当 hash_conflict：%v", err)
		}
	})
	t.Run("内置清单认识就标已核验", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		withBuiltin(t, "9.9.9", plat, sha256Hex(e.archive()), int64(len(e.archive())))
		res, err := e.c.Check(ctxT(t), false)
		if err != nil || !res.Verified || strings.Join(res.HashSources, ",") != "api,builtin" {
			t.Errorf("%+v %v", res, err)
		}
	})
	t.Run("接口限额：只取到标签，没有哈希依据", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.g.tweak(func(g *fakeGH) { g.APILimit = true })
		res, err := e.c.Check(ctxT(t), false)
		if err != nil || res.Via != "redirect" || res.Latest != "9.9.9" || res.HashSources == nil || len(res.HashSources) != 0 {
			t.Errorf("%+v %v", res, err)
		}
	})
	t.Run("官方根本连不上", func(t *testing.T) {
		e := newInstEnv(t, "9.9.9")
		e.c.APIBase = "http://127.0.0.1:1"
		e.c.ReleaseBase = "http://127.0.0.1:1/cursor/sdk-bridge/releases"
		if _, err := e.c.Check(ctxT(t), false); CodeOf(err) != CodeNoNetwork {
			t.Errorf("应当 no_network：%v", err)
		}
	})
}
