package sdkshimdist

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// ---------- 测试台：假 Hub / 假镜像、伪造 uname、假垫片 ----------

func sumOf(content string) string {
	s := sha256.Sum256([]byte(content))
	return hex.EncodeToString(s[:])
}

// fakeShimScript 是「垫片」的替身：一个会回答 version、并把 bridge 子命令收到的参数逐行记进 $RECORD_FILE 的 shell 脚本。
// 安装脚本只关心它能运行、哈希对得上，所以不必真编译垫片。
func fakeShimScript(tag string) string {
	return "#!/bin/sh\n# " + tag + "\n" +
		"case \"$1\" in\n" +
		"  version) echo \"relaymesh-sdk-agent " + tag + " (protocol sdk.v1)\" ;;\n" +
		"  bridge) : > \"$RECORD_FILE\"; for a in \"$@\"; do printf '%s\\n' \"$a\" >> \"$RECORD_FILE\"; done; exit \"${FAKE_BRIDGE_EXIT:-0}\" ;;\n" +
		"  *) exit 3 ;;\n" +
		"esac\n"
}

type fakeSite struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []string
}

func (s *fakeSite) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reqs...)
}

// newFakeSite 在 prefix 下提供 files 与 checksums.txt（prefix 形如 "/sdk/cursor/bin/" 或 "/"）；别的路径一律 404。
func newFakeSite(t *testing.T, prefix string, files map[string]string, sums string) *fakeSite {
	t.Helper()
	s := &fakeSite{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r.URL.Path)
		s.mu.Unlock()
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, prefix)
		if name == "checksums.txt" && sums != "" {
			_, _ = w.Write([]byte(sums))
			return
		}
		if body, ok := files[name]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

const hubPrefix = "/sdk/cursor/bin/"

// hubWith 是一个正常的假 Hub：给定平台名下放 content，checksums.txt 里的哈希与之相符。
func hubWith(t *testing.T, name, content string) *fakeSite {
	return newFakeSite(t, hubPrefix, map[string]string{name: content}, sumOf(content)+"  "+name+"\n")
}

type installOpts struct {
	hub, mirror string            // RELAYMESH_SDK_INSTALL_BASE / RELAYMESH_DOWNLOAD_BASE
	args        []string          // 传给脚本的参数
	binDir      string            // RELAYMESH_SDK_BIN_DIR；空 = 默认 $HOME/.local/bin
	uname       [2]string         // 伪造的 uname -s / -m；空 = Linux / x86_64
	env         map[string]string // 额外环境变量
	preexisting string            // 非空：先把它写成已装的垫片
	extraPath   string            // 非空：放到 PATH 最前面（保留假 uname）
	padScript   int               // >0：在脚本开头附近塞这么多字节的注释（让脚本远大于 shell 一次从管道读取的块）
	fromFile    bool              // 默认把脚本从 stdin 喂给 sh -s（curl | sh 的真实用法）
	minimalPath bool              // PATH 里只有脚本需要的工具、没有 curl 与 sha256sum（走 wget 与 shasum 两条备用路径）
}

type installRun struct {
	out    string
	err    error
	code   int
	root   string
	home   string
	binDir string
	tmpDir string
	record string
}

func (r installRun) dest() string { return filepath.Join(r.binDir, "relaymesh-sdk-agent") }

func (r installRun) read(t *testing.T, path string) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b), true
}

// leftovers 返回安装目录与临时目录里不该留下的东西（除了垫片本体与 .prev 之外的一切）。
func (r installRun) leftovers(t *testing.T) []string {
	t.Helper()
	var out []string
	if es, err := os.ReadDir(r.binDir); err == nil {
		for _, e := range es {
			if n := e.Name(); n != "relaymesh-sdk-agent" && n != "relaymesh-sdk-agent.prev" {
				out = append(out, "bin/"+n)
			}
		}
	}
	es, err := os.ReadDir(r.tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		out = append(out, "tmp/"+e.Name())
	}
	return out
}

func writeExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func runInstall(t *testing.T, o installOpts) installRun {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("需要 curl")
	}
	root := t.TempDir()
	run := installRun{
		root: root, home: filepath.Join(root, "home"), tmpDir: filepath.Join(root, "tmp"),
		record: filepath.Join(root, "bridge-args.txt"),
	}
	for _, d := range []string{run.home, run.tmpDir, filepath.Join(root, "fakebin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run.binDir = filepath.Join(run.home, ".local", "bin")
	if o.binDir != "" {
		run.binDir = o.binDir
	}
	if o.preexisting != "" {
		if err := os.MkdirAll(run.binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeExec(t, run.dest(), o.preexisting)
	}
	uname := o.uname
	if uname[0] == "" {
		uname = [2]string{"Linux", "x86_64"}
	}
	writeExec(t, filepath.Join(root, "fakebin", "uname"),
		"#!/bin/sh\ncase \"$1\" in\n  -s) printf '%s\\n' \"$FAKE_UNAME_S\" ;;\n  -m) printf '%s\\n' \"$FAKE_UNAME_M\" ;;\n  *) exit 2 ;;\nesac\n")

	pathEnv := filepath.Join(root, "fakebin") + string(os.PathListSeparator) + os.Getenv("PATH")
	if o.minimalPath {
		tools := filepath.Join(root, "tools")
		if err := os.MkdirAll(tools, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"awk", "tr", "head", "cmp", "mktemp", "mv", "ln", "cp", "rm", "chmod", "mkdir", "sha256sum"} {
			real, err := exec.LookPath(tool)
			if err != nil {
				t.Skipf("需要 %s", tool)
			}
			if tool == "sha256sum" {
				// 没有 sha256sum，只有 shasum -a 256（macOS 的情况）。
				writeExec(t, filepath.Join(tools, "shasum"), "#!/bin/sh\n[ \"$1\" = \"-a\" ] && [ \"$2\" = \"256\" ] || exit 2\nshift 2\nexec "+real+" \"$@\"\n")
				continue
			}
			if err := os.Symlink(real, filepath.Join(tools, tool)); err != nil {
				t.Fatal(err)
			}
		}
		realCurl, _ := exec.LookPath("curl")
		// 没有 curl，只有 wget：用 curl 实现一个只认脚本用到的那种调用的假 wget。
		writeExec(t, filepath.Join(tools, "wget"),
			"#!/bin/sh\n[ \"$1\" = \"-q\" ] && [ \"$2\" = \"-T\" ] && [ \"$4\" = \"-O\" ] || { echo \"wget 参数不对: $*\" >&2; exit 2; }\nexec "+realCurl+" -fsSL \"$6\" -o \"$5\"\n")
		pathEnv = filepath.Join(root, "fakebin") + string(os.PathListSeparator) + tools
	}
	if o.extraPath != "" {
		pathEnv = o.extraPath + string(os.PathListSeparator) + pathEnv
	}

	env := map[string]string{
		"HOME": run.home, "PATH": pathEnv, "TMPDIR": run.tmpDir, "RECORD_FILE": run.record,
		"FAKE_UNAME_S": uname[0], "FAKE_UNAME_M": uname[1],
	}
	if o.hub != "" {
		env["RELAYMESH_SDK_INSTALL_BASE"] = o.hub
	}
	if o.mirror != "" {
		env["RELAYMESH_DOWNLOAD_BASE"] = o.mirror
	}
	if o.binDir != "" {
		env["RELAYMESH_SDK_BIN_DIR"] = o.binDir
	}
	for k, v := range o.env {
		env[k] = v
	}

	body := InstallSh()
	if o.padScript > 0 {
		// 在 set -eu 之后塞一大段注释，让后面的命令远远落在 shell 第一次从管道读到的那一块之外。
		pad := []byte(strings.Repeat("# "+strings.Repeat("x", 78)+"\n", o.padScript/80))
		idx := bytes.Index(body, []byte("set -eu\n")) + len("set -eu\n")
		body = append(append(append([]byte{}, body[:idx]...), pad...), body[idx:]...)
	}
	var cmd *exec.Cmd
	if o.fromFile {
		script := filepath.Join(root, "install.sh")
		if err := os.WriteFile(script, body, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd = exec.Command("sh", append([]string{script}, o.args...)...)
	} else {
		cmd = exec.Command("sh", append([]string{"-s", "--"}, o.args...)...)
		cmd.Stdin = bytes.NewReader(body)
	}
	cmd.Dir = root
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	run.out, run.err = string(out), err
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		run.code = ee.ExitCode()
	default:
		t.Fatalf("无法运行脚本：%v", err)
	}
	return run
}

func mustOK(t *testing.T, r installRun) {
	t.Helper()
	if r.err != nil {
		t.Fatalf("脚本应成功，退出码 %d：\n%s", r.code, r.out)
	}
}

func mustFail(t *testing.T, r installRun, wantSubs ...string) {
	t.Helper()
	if r.err == nil {
		t.Fatalf("脚本应失败，却成功了：\n%s", r.out)
	}
	for _, s := range wantSubs {
		if !strings.Contains(r.out, s) {
			t.Errorf("输出应包含 %q：\n%s", s, r.out)
		}
	}
}

func mustNotInstall(t *testing.T, r installRun) {
	t.Helper()
	if _, ok := r.read(t, r.dest()); ok {
		t.Errorf("不该装上任何东西：\n%s", r.out)
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Errorf("不该留下临时文件：%v", left)
	}
}

func recorded(t *testing.T, r installRun) ([]string, bool) {
	t.Helper()
	s, ok := r.read(t, r.record)
	if !ok {
		return nil, false
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n"), true
}

const linuxAMD64 = "relaymesh-sdk-agent-linux-amd64"

// ---------- 脚本本身 ----------

func TestInstallShSyntaxAndContract(t *testing.T) {
	script := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(script, InstallSh(), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", script).CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}
	if _, err := exec.LookPath("dash"); err == nil {
		if out, err := exec.Command("dash", "-n", script).CombinedOutput(); err != nil {
			t.Fatalf("dash -n: %v\n%s", err, out)
		}
	}
	body := string(InstallSh())
	for _, must := range []string{"RELAYMESH_SDK_INSTALL_BASE", "RELAYMESH_DOWNLOAD_BASE", "RELAYMESH_SDK_BIN_DIR", "--no-bridge", "SHA256", "checksums.txt", "bridge install", "/sdk/cursor/bin"} {
		if !strings.Contains(body, must) {
			t.Errorf("脚本应包含 %q", must)
		}
	}
	// 垫片不进公开发行物：脚本里不能有任何指向 GitHub 的下载地址（也就没有「回退到 GitHub」）。
	for _, banned := range []string{"github.com", "githubusercontent", "releases/download", "releases/latest"} {
		if strings.Contains(body, banned) {
			t.Errorf("脚本不该出现 %q（垫片没有 GitHub 回退）", banned)
		}
	}
	// 脚本不碰 Key。
	for _, banned := range []string{"CURSOR_API_KEY", "--key-file", "--key-ticket", "api-key"} {
		if strings.Contains(body, banned) {
			t.Errorf("安装脚本不该提到 Key：%q", banned)
		}
	}
	// 返回的是副本：改它不影响下一次。
	a := InstallSh()
	a[0] = '#'
	a[1] = '#'
	if !bytes.HasPrefix(InstallSh(), []byte("#!/bin/sh")) {
		t.Error("InstallSh 应返回副本")
	}
}

// 脚本要在 dash / BusyBox / macOS 的 sh 上都能跑：不能用 bash 独有的写法，也不能用 tr 的字符类
// （BusyBox 没编译字符类支持时会悄悄转错字符而不是报错，internal/installer 里的 install.sh 出过这个事故）。
func TestInstallShIsPortablePOSIX(t *testing.T) {
	trClass := regexp.MustCompile(`\btr\s+['"]?\[:`)
	for i, line := range strings.Split(string(InstallSh()), "\n") {
		code := strings.TrimSpace(line)
		if strings.HasPrefix(code, "#") {
			continue
		}
		if trClass.MatchString(line) {
			t.Errorf("第 %d 行用了 tr 的字符类：%s", i+1, line)
		}
		for _, bashism := range []string{"[[", "]]", "local ", "$'", "<<<", "echo -e", "${#!", "=~", "declare ", "function ", "source ", "pushd", "popd", "<(", "$RANDOM", "&>", "|&"} {
			if strings.Contains(code, bashism) {
				t.Errorf("第 %d 行用了 bash 独有的写法 %q：%s", i+1, bashism, line)
			}
		}
		if strings.Contains(code, "${") && regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*(//|\^\^|,,|:[0-9])`).MatchString(code) {
			t.Errorf("第 %d 行用了 bash 独有的参数展开：%s", i+1, line)
		}
	}
	if !strings.HasPrefix(string(InstallSh()), "#!/bin/sh\n") {
		t.Error("脚本应以 #!/bin/sh 开头（不是 bash）")
	}
}

func TestInstallFreshHostHandsOffToBridgeInstall(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v1"))
	r := runInstall(t, installOpts{hub: hub.URL})
	mustOK(t, r)

	got, ok := r.read(t, r.dest())
	if !ok || got != fakeShimScript("v1") {
		t.Fatalf("垫片内容不对：%q\n%s", got, r.out)
	}
	if st, _ := os.Stat(r.dest()); st.Mode().Perm() != 0o755 {
		t.Errorf("垫片权限应为 0755，got %v", st.Mode().Perm())
	}
	if _, ok := r.read(t, r.dest()+".prev"); ok {
		t.Error("全新安装不该有 .prev")
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Errorf("不该留下临时文件：%v", left)
	}
	args, ran := recorded(t, r)
	if !ran || strings.Join(args, " ") != "bridge install" {
		t.Fatalf("应默认接着运行 bridge install（不带多余参数），got %v ran=%v\n%s", args, ran, r.out)
	}
	// 只访问本 Hub 的垫片路径：先校验文件，再二进制。
	if reqs := hub.requests(); strings.Join(reqs, " ") != hubPrefix+"checksums.txt "+hubPrefix+linuxAMD64 {
		t.Errorf("请求不对：%v", reqs)
	}
	if !strings.Contains(r.out, "已安装垫片") || !strings.Contains(r.out, "relaymesh-sdk-agent v1 (protocol sdk.v1)") {
		t.Errorf("应提示装好了并带上版本：\n%s", r.out)
	}
	// ~/.local/bin 不在 PATH 里：提示预设里填完整路径。
	if !strings.Contains(r.out, "不在 PATH 里") || !strings.Contains(r.out, r.dest()) {
		t.Errorf("应提示 PATH 与完整路径：\n%s", r.out)
	}
}

// 安装脚本也常被保存成文件再运行；两种喂法行为一致。
func TestInstallWorksFromAFileToo(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v1"))
	r := runInstall(t, installOpts{hub: hub.URL, fromFile: true, args: []string{"--no-bridge"}})
	mustOK(t, r)
	if got, _ := r.read(t, r.dest()); got != fakeShimScript("v1") {
		t.Fatalf("垫片没装上：\n%s", r.out)
	}
}

func TestInstallPassesArgumentsThroughToBridgeInstall(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v1"))
	args := []string{"--version", "1.5.4", "--no-bridge-not-this-one", "--mirror", "gh=https://m.example/", "带 空格 的值", "", "--json", "it's \"quoted\" $HOME `x`"}
	r := runInstall(t, installOpts{hub: hub.URL, args: args})
	mustOK(t, r)
	got, ran := recorded(t, r)
	want := append([]string{"bridge", "install"}, args...)
	if !ran || strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("参数应原样、按顺序交给 bridge install（含空值与带引号 / 空格的值）：\n got  %q\n want %q\n%s", got, want, r.out)
	}
}

func TestInstallDashDashNoBridgeIsConsumedAnywhere(t *testing.T) {
	for _, args := range [][]string{
		{"--no-bridge"},
		{"--no-bridge", "--json"},
		{"--json", "--no-bridge"},
		{"--version", "1.5.4", "--no-bridge", "--json"},
	} {
		hub := hubWith(t, linuxAMD64, fakeShimScript("v1"))
		r := runInstall(t, installOpts{hub: hub.URL, args: args})
		mustOK(t, r)
		if _, ran := recorded(t, r); ran {
			t.Errorf("%v：带 --no-bridge 就不该运行 bridge install", args)
		}
		if got, _ := r.read(t, r.dest()); got != fakeShimScript("v1") {
			t.Errorf("%v：垫片仍应装上", args)
		}
		if !strings.Contains(r.out, "--no-bridge") {
			t.Errorf("%v：应说明跳过了桥的安装：\n%s", args, r.out)
		}
	}
}

func TestInstallBridgeExitCodeBecomesTheScriptExitCode(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v1"))
	r := runInstall(t, installOpts{hub: hub.URL, env: map[string]string{"FAKE_BRIDGE_EXIT": "7"}})
	if r.err == nil || r.code != 7 {
		t.Fatalf("bridge install 的退出码应原样成为脚本的退出码（7），got %d err=%v\n%s", r.code, r.err, r.out)
	}
	if got, _ := r.read(t, r.dest()); got != fakeShimScript("v1") {
		t.Error("垫片本身已经装好，桥失败不该回滚它")
	}
}

// ---------- 升级与 .prev ----------

func TestInstallUpgradeKeepsPreviousAsPrev(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v2"))
	r := runInstall(t, installOpts{hub: hub.URL, args: []string{"--no-bridge"}, preexisting: fakeShimScript("v1")})
	mustOK(t, r)
	if got, _ := r.read(t, r.dest()); got != fakeShimScript("v2") {
		t.Fatalf("应升级到 v2：\n%s", r.out)
	}
	if prev, ok := r.read(t, r.dest()+".prev"); !ok || prev != fakeShimScript("v1") {
		t.Fatalf("旧版应留作 .prev：%q ok=%v", prev, ok)
	}
	if st, _ := os.Stat(r.dest() + ".prev"); st.Mode().Perm()&0o100 == 0 {
		t.Error(".prev 应保持可执行，改回原名就能用")
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Errorf("不该留下临时文件：%v", left)
	}
	if !strings.Contains(r.out, ".prev") {
		t.Errorf("应告诉用户旧版在哪：\n%s", r.out)
	}
}

// 重复运行同一条命令不能把真正的旧版冲掉：内容一样就什么都不动（连文件本身都不换）。
func TestInstallSameContentLeavesEverythingUntouched(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v2"))
	r1 := runInstall(t, installOpts{hub: hub.URL, args: []string{"--no-bridge"}, preexisting: fakeShimScript("v1")})
	mustOK(t, r1)
	before, _ := os.Stat(r1.dest())

	// 同一个 HOME 再跑一次：复用 r1 的安装目录。
	r2 := runInstall(t, installOpts{hub: hub.URL, args: []string{"--no-bridge"}, binDir: r1.binDir})
	mustOK(t, r2)
	after, _ := os.Stat(r1.dest())
	if !os.SameFile(before, after) {
		t.Error("内容相同时不该替换文件")
	}
	if prev, _ := r2.read(t, r2.dest()+".prev"); prev != fakeShimScript("v1") {
		t.Errorf(".prev 应仍是真正的旧版 v1，got %q", prev)
	}
	if !strings.Contains(r2.out, "已是这个版本") {
		t.Errorf("应说明已是这个版本：\n%s", r2.out)
	}
	if left := r2.leftovers(t); len(left) != 0 {
		t.Errorf("不该留下临时文件：%v", left)
	}
}

func TestInstallSameContentStillHandsOffToBridgeInstall(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v1"))
	r := runInstall(t, installOpts{hub: hub.URL, preexisting: fakeShimScript("v1")})
	mustOK(t, r)
	if args, ran := recorded(t, r); !ran || strings.Join(args, " ") != "bridge install" {
		t.Fatalf("垫片没变也要接着装桥：%v ran=%v\n%s", args, ran, r.out)
	}
}

// 安装路径上是指向别处的符号链接：替换的是链接本身，链接指向的文件不被改动。
func TestInstallReplacesASymlinkWithoutTouchingItsTarget(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v2"))
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	target := filepath.Join(root, "elsewhere", "shim-v1")
	writeExec(t, target, fakeShimScript("v1"))
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(binDir, "relaymesh-sdk-agent")); err != nil {
		t.Fatal(err)
	}
	r := runInstall(t, installOpts{hub: hub.URL, args: []string{"--no-bridge"}, binDir: binDir})
	mustOK(t, r)
	if got, _ := os.ReadFile(target); string(got) != fakeShimScript("v1") {
		t.Fatalf("链接指向的文件不该被改动：%q", got)
	}
	if st, err := os.Lstat(r.dest()); err != nil || st.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("安装路径应变成普通文件：%v %v", st, err)
	}
	if got, _ := r.read(t, r.dest()); got != fakeShimScript("v2") {
		t.Errorf("应装上新版：%q", got)
	}
	if prev, ok := r.read(t, r.dest()+".prev"); !ok || prev != fakeShimScript("v1") {
		t.Errorf(".prev 应能读到旧版内容：%q ok=%v", prev, ok)
	}
}

// ---------- 信任与失败（失败时现有垫片一个字节都不能动） ----------

func TestInstallRefusesWrongChecksumAndKeepsTheExistingShim(t *testing.T) {
	hub := newFakeSite(t, hubPrefix, map[string]string{linuxAMD64: fakeShimScript("evil")},
		sumOf(fakeShimScript("v2"))+"  "+linuxAMD64+"\n")
	r := runInstall(t, installOpts{hub: hub.URL, preexisting: fakeShimScript("v1")})
	mustFail(t, r, "SHA256 校验失败", "没有安装任何东西")
	if got, _ := r.read(t, r.dest()); got != fakeShimScript("v1") {
		t.Errorf("现有垫片不该被动：%q", got)
	}
	if _, ok := r.read(t, r.dest()+".prev"); ok {
		t.Error("校验失败不该产生 .prev")
	}
	if _, ran := recorded(t, r); ran {
		t.Error("校验失败不该运行任何垫片命令")
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Errorf("不该留下临时文件：%v", left)
	}
}

func TestInstallRefusesAMissingOrMalformedChecksumEntry(t *testing.T) {
	good := fakeShimScript("v1")
	cases := []struct {
		label, sums string
		want        string
	}{
		{"没有这个文件的条目", sumOf(good) + "  relaymesh-sdk-agent-darwin-arm64\n", "校验文件里没有"},
		{"校验文件只有别的文件", sumOf(good) + "  relaymesh-hook-linux-amd64\n", "校验文件里没有"},
		{"哈希不是十六进制", strings.Repeat("z", 64) + "  " + linuxAMD64 + "\n", "不是合法的 SHA-256"},
		{"哈希太短", sumOf(good)[:60] + "  " + linuxAMD64 + "\n", "长度不对"},
		{"哈希太长", sumOf(good) + "00  " + linuxAMD64 + "\n", "长度不对"},
		{"哈希里夹了命令替换", "$(id>/tmp/rm-pwned)  " + linuxAMD64 + "\n", "不是合法的 SHA-256"},
		{"哈希里夹了反引号", "`id>/tmp/rm-pwned`  " + linuxAMD64 + "\n", "不是合法的 SHA-256"},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			hub := newFakeSite(t, hubPrefix, map[string]string{linuxAMD64: good}, tc.sums)
			r := runInstall(t, installOpts{hub: hub.URL})
			mustFail(t, r, tc.want)
			mustNotInstall(t, r)
		})
	}
	if _, err := os.Stat("/tmp/rm-pwned"); err == nil {
		_ = os.Remove("/tmp/rm-pwned")
		t.Fatal("校验文件里的内容被当成命令执行了")
	}
}

func TestInstallAcceptsUppercaseAndStarMarkedChecksums(t *testing.T) {
	good := fakeShimScript("v1")
	for label, sums := range map[string]string{
		"大写哈希":               strings.ToUpper(sumOf(good)) + "  " + linuxAMD64 + "\n",
		"sha256sum -b 的星号写法": sumOf(good) + " *" + linuxAMD64 + "\n",
		"多条目里取对的那条":          sumOf("x") + "  other\n" + sumOf(good) + "  " + linuxAMD64 + "\n" + sumOf("y") + "  another\n",
	} {
		t.Run(label, func(t *testing.T) {
			hub := newFakeSite(t, hubPrefix, map[string]string{linuxAMD64: good}, sums)
			r := runInstall(t, installOpts{hub: hub.URL, args: []string{"--no-bridge"}})
			mustOK(t, r)
			if got, _ := r.read(t, r.dest()); got != good {
				t.Errorf("应装上：\n%s", r.out)
			}
		})
	}
}

// 哈希对得上、但文件在本机跑不起来：不替换，现有垫片原样保留。
func TestInstallSelfCheckBlocksAShimThatCannotRun(t *testing.T) {
	broken := "#!/bin/sh\necho 'cannot execute: exec format error' >&2\nexit 1\n"
	hub := hubWith(t, linuxAMD64, broken)
	r := runInstall(t, installOpts{hub: hub.URL, preexisting: fakeShimScript("v1")})
	mustFail(t, r, "无法运行", "没有替换现有文件", "exec format error")
	if got, _ := r.read(t, r.dest()); got != fakeShimScript("v1") {
		t.Errorf("现有垫片不该被动：%q", got)
	}
	if _, ok := r.read(t, r.dest()+".prev"); ok {
		t.Error("自检失败不该产生 .prev")
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Errorf("不该留下临时文件：%v", left)
	}
}

func TestInstallSelfCheckDoesNotLetTheShimReadTheScriptStream(t *testing.T) {
	// 垫片替身在 version 时把 stdin 全部读掉：如果脚本没把它的 stdin 切断，这会吃掉 curl | sh 管道里剩下的脚本。
	greedy := "#!/bin/sh\ncase \"$1\" in\n  version) cat >/dev/null; echo \"relaymesh-sdk-agent greedy\" ;;\n  bridge) : > \"$RECORD_FILE\" ;;\nesac\n"
	hub := hubWith(t, linuxAMD64, greedy)
	r := runInstall(t, installOpts{hub: hub.URL, padScript: 300_000})
	mustOK(t, r)
	if _, ran := recorded(t, r); !ran {
		t.Fatalf("自检不该吃掉脚本后面的内容，最后一步 bridge install 应当执行：\n%s", r.out)
	}
}

// ---------- 下载来源 ----------

func TestInstallWithoutAnySourceExplainsHowToSetOne(t *testing.T) {
	r := runInstall(t, installOpts{})
	mustFail(t, r, "RELAYMESH_SDK_INSTALL_BASE", "SDK 页")
	mustNotInstall(t, r)
}

func TestInstallWhenTheHubHasNoShimSaysSoAndNeverFallsBack(t *testing.T) {
	hub := newFakeSite(t, hubPrefix, nil, "") // 部署里没有垫片：校验文件与二进制都是 404
	r := runInstall(t, installOpts{hub: hub.URL, preexisting: fakeShimScript("v1")})
	mustFail(t, r, "这个 Hub 没有垫片可分发", "RELAYMESH_DOWNLOAD_BASE", "go build", "不会改去 GitHub")
	if got, _ := r.read(t, r.dest()); got != fakeShimScript("v1") {
		t.Errorf("现有垫片不该被动：%q", got)
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Errorf("不该留下临时文件：%v", left)
	}
	for _, req := range hub.requests() {
		if !strings.HasPrefix(req, hubPrefix) {
			t.Errorf("只该访问 Hub 的垫片路径，却请求了 %q", req)
		}
	}
}

func TestInstallFromAMirrorUsesOnlyTheMirror(t *testing.T) {
	good := fakeShimScript("mirror")
	mirror := newFakeSite(t, "/", map[string]string{linuxAMD64: good}, sumOf(good)+"  "+linuxAMD64+"\n")
	hub := hubWith(t, linuxAMD64, fakeShimScript("hub"))
	// 同时给了 Hub 与镜像：只用镜像，Hub 一次都不该被访问。
	r := runInstall(t, installOpts{hub: hub.URL, mirror: mirror.URL + "/", args: []string{"--no-bridge"}})
	mustOK(t, r)
	if got, _ := r.read(t, r.dest()); got != good {
		t.Fatalf("应装镜像里的版本：%q\n%s", got, r.out)
	}
	if n := len(hub.requests()); n != 0 {
		t.Errorf("设置了镜像就不该访问 Hub，却有 %d 次请求：%v", n, hub.requests())
	}
	if reqs := mirror.requests(); strings.Join(reqs, " ") != "/checksums.txt /"+linuxAMD64 {
		t.Errorf("镜像请求不对：%v", reqs)
	}
	if !strings.Contains(r.out, "自建镜像") {
		t.Errorf("应说明来源是自建镜像：\n%s", r.out)
	}
}

func TestInstallMirrorFailureDoesNotFallBackToTheHub(t *testing.T) {
	mirror := newFakeSite(t, "/", nil, "")
	hub := hubWith(t, linuxAMD64, fakeShimScript("hub"))
	r := runInstall(t, installOpts{hub: hub.URL, mirror: mirror.URL})
	mustFail(t, r, "自建镜像", "下载 "+linuxAMD64+" 失败")
	mustNotInstall(t, r)
	if n := len(hub.requests()); n != 0 {
		t.Errorf("镜像失败也不该换去 Hub：%v", hub.requests())
	}
}

func TestInstallMirrorChecksumFileMustCoverTheShim(t *testing.T) {
	good := fakeShimScript("mirror")
	mirror := newFakeSite(t, "/", map[string]string{linuxAMD64: good}, sumOf("hook")+"  relaymesh-hook-linux-amd64\n")
	r := runInstall(t, installOpts{mirror: mirror.URL})
	mustFail(t, r, "校验文件里没有", "自建镜像的 checksums.txt 要包含垫片文件")
	mustNotInstall(t, r)
}

// ---------- 平台 ----------

func TestInstallPicksTheShimForThisPlatform(t *testing.T) {
	for _, tc := range []struct{ s, m, want string }{
		{"Linux", "x86_64", "relaymesh-sdk-agent-linux-amd64"},
		{"Linux", "amd64", "relaymesh-sdk-agent-linux-amd64"},
		{"Linux", "aarch64", "relaymesh-sdk-agent-linux-arm64"},
		{"Linux", "arm64", "relaymesh-sdk-agent-linux-arm64"},
		{"Darwin", "arm64", "relaymesh-sdk-agent-darwin-arm64"},
		{"Darwin", "x86_64", "relaymesh-sdk-agent-darwin-amd64"},
	} {
		t.Run(tc.s+"/"+tc.m, func(t *testing.T) {
			hub := hubWith(t, tc.want, fakeShimScript("p"))
			r := runInstall(t, installOpts{hub: hub.URL, uname: [2]string{tc.s, tc.m}, args: []string{"--no-bridge"}})
			mustOK(t, r)
			if reqs := hub.requests(); len(reqs) != 2 || reqs[1] != hubPrefix+tc.want {
				t.Errorf("应请求 %s：%v", tc.want, reqs)
			}
		})
	}
}

func TestInstallRefusesUnsupportedPlatformsBeforeAnyDownload(t *testing.T) {
	for _, tc := range []struct{ s, m, want string }{
		{"MINGW64_NT-10.0-19045", "x86_64", "不支持 Windows"},
		{"MSYS_NT-10.0", "x86_64", "不支持 Windows"},
		{"CYGWIN_NT-10.0", "x86_64", "不支持 Windows"},
		{"FreeBSD", "amd64", "不支持的操作系统"},
		{"Linux", "armv7l", "不支持的 CPU 架构"},
		{"Linux", "i686", "不支持的 CPU 架构"},
		{"Linux", "riscv64", "不支持的 CPU 架构"},
	} {
		t.Run(tc.s+"/"+tc.m, func(t *testing.T) {
			hub := hubWith(t, linuxAMD64, fakeShimScript("x"))
			r := runInstall(t, installOpts{hub: hub.URL, uname: [2]string{tc.s, tc.m}})
			mustFail(t, r, tc.want)
			mustNotInstall(t, r)
			if n := len(hub.requests()); n != 0 {
				t.Errorf("平台不支持时不该下载任何东西：%v", hub.requests())
			}
		})
	}
}

// ---------- 安装目录 ----------

func TestInstallToACustomDirWithPathHint(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v1"))
	dir := filepath.Join(t.TempDir(), "my bin") // 带空格
	r := runInstall(t, installOpts{hub: hub.URL, binDir: dir, args: []string{"--no-bridge"}})
	mustOK(t, r)
	if got, _ := r.read(t, filepath.Join(dir, "relaymesh-sdk-agent")); got != fakeShimScript("v1") {
		t.Fatalf("应装到自定义目录：\n%s", r.out)
	}
	if !strings.Contains(r.out, "不在 PATH 里") {
		t.Errorf("目录不在 PATH 里应提示：\n%s", r.out)
	}

	// 目录已在 PATH 里就不提示。
	dir2 := filepath.Join(t.TempDir(), "onpath")
	hub2 := hubWith(t, linuxAMD64, fakeShimScript("v1"))
	r2 := runInstall(t, installOpts{hub: hub2.URL, binDir: dir2, args: []string{"--no-bridge"}, extraPath: dir2})
	mustOK(t, r2)
	if strings.Contains(r2.out, "不在 PATH 里") {
		t.Errorf("目录在 PATH 里不该提示：\n%s", r2.out)
	}
}

func TestInstallExplainsAnUnwritableInstallDir(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v1"))
	// 安装目录的上一级是个普通文件：以 root 运行也无法创建（不依赖权限位）。
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runInstall(t, installOpts{hub: hub.URL, binDir: filepath.Join(blocker, "bin")})
	mustFail(t, r, "RELAYMESH_SDK_BIN_DIR")
	if n := len(hub.requests()); n != 0 {
		t.Errorf("目录不可写时不该先下载：%v", hub.requests())
	}
}

// ---------- 备用工具：没有 curl 与 sha256sum 的系统（例如 macOS 只有 shasum） ----------

func TestInstallWorksWithWgetAndShasumOnly(t *testing.T) {
	hub := hubWith(t, linuxAMD64, fakeShimScript("v1"))
	r := runInstall(t, installOpts{hub: hub.URL, minimalPath: true})
	mustOK(t, r)
	if got, _ := r.read(t, r.dest()); got != fakeShimScript("v1") {
		t.Fatalf("没有 curl / sha256sum 时应改用 wget / shasum：\n%s", r.out)
	}
	if args, ran := recorded(t, r); !ran || strings.Join(args, " ") != "bridge install" {
		t.Errorf("handoff 不对：%v", args)
	}
}
