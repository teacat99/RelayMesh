package terminal

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// ---------- 命令串：形状与校验 ----------

func TestSDKCommandsHaveTheExactFixedShape(t *testing.T) {
	const bin = "~/.local/bin/relaymesh-sdk-agent"
	mirrors := []store.SDKMirror{{Name: "fast", Prefix: "https://mirror.example.com/gh/"}, {Name: "b", Prefix: "https://b.example.org/x/"}}

	got, err := sdkCheckCommand(bin, true, mirrors)
	want := "~/.local/bin/relaymesh-sdk-agent bridge check --json --probe --mirror 'fast=https://mirror.example.com/gh/' --mirror 'b=https://b.example.org/x/' </dev/null"
	if err != nil || got != want {
		t.Fatalf("check\n got: %q\nwant: %q (err=%v)", got, want, err)
	}
	if got, _ = sdkCheckCommand(bin, false, nil); got != "~/.local/bin/relaymesh-sdk-agent bridge check --json </dev/null" {
		t.Fatalf("check（不探测、没镜像）: %q", got)
	}
	got, err = sdkInstallCommand(bin, sdkInstallOpts{Version: "1.5.5", Source: "fast"}, mirrors)
	want = "~/.local/bin/relaymesh-sdk-agent bridge install --json --version 1.5.5 --source fast --mirror 'fast=https://mirror.example.com/gh/' --mirror 'b=https://b.example.org/x/' </dev/null"
	if err != nil || got != want {
		t.Fatalf("install\n got: %q\nwant: %q (err=%v)", got, want, err)
	}
	if got, _ = sdkInstallCommand(bin, sdkInstallOpts{}, nil); got != "~/.local/bin/relaymesh-sdk-agent bridge install --json </dev/null" {
		t.Fatalf("install（全默认）: %q", got)
	}
	if got, _ = sdkRollbackCommand("relaymesh-sdk-agent"); got != "relaymesh-sdk-agent bridge rollback --json </dev/null" {
		t.Fatalf("rollback: %q", got)
	}
}

func TestSDKCommandsRejectEveryDynamicPartThatIsNotValid(t *testing.T) {
	badBins := []string{"", "a b", "a;b", "$(id)", "`id`", "a'b", "a\"b", "a\nb", "a|b", "a&b", "a>b", "env", "sudo", "nohup", "x\x00y"}
	for _, b := range badBins {
		if _, err := sdkStatusCommand(b); err == nil {
			t.Errorf("status 应拒绝路径 %q", b)
		}
		if _, err := sdkCheckCommand(b, false, nil); err == nil {
			t.Errorf("check 应拒绝路径 %q", b)
		}
		if _, err := sdkInstallCommand(b, sdkInstallOpts{}, nil); err == nil {
			t.Errorf("install 应拒绝路径 %q", b)
		}
		if _, err := sdkRollbackCommand(b); err == nil {
			t.Errorf("rollback 应拒绝路径 %q", b)
		}
	}
	badOpts := []sdkInstallOpts{
		{Version: "1.5"}, {Version: "latest"}, {Version: "1.5.5; id"}, {Version: "$(id)"}, {Version: "1.5.5 --force"}, {Version: "1.5.5\n"},
		{Version: "../1.5.5"}, {Version: "1234567.0.0"}, {Source: "a b"}, {Source: "a;b"}, {Source: "$(id)"}, {Source: strings.Repeat("a", 33)}, {Source: "--force"},
	}
	for _, o := range badOpts {
		if _, err := sdkInstallCommand("relaymesh-sdk-agent", o, nil); err == nil {
			t.Errorf("install 应拒绝 %+v", o)
		}
	}
	for _, o := range []sdkInstallOpts{{Version: "v1.5.5"}, {Version: "1.5.5-rc.1"}, {Source: "github"}, {Source: "auto"}, {Source: "My_Mirror-1.x"}} {
		if _, err := sdkInstallCommand("relaymesh-sdk-agent", o, nil); err != nil {
			t.Errorf("install 应接受 %+v：%v", o, err)
		}
	}
	// 镜像清单里混进不合法的条目：整条命令拒绝，而不是悄悄丢掉那一条。
	for _, m := range []store.SDKMirror{
		{Name: "a", Prefix: "http://a.example.com/"}, {Name: "a", Prefix: "https://10.0.0.1/"}, {Name: "a b", Prefix: "https://a.example.com/"},
		{Name: "a", Prefix: "https://a.example.com/'; id; '"}, {Name: "github", Prefix: "https://a.example.com/"},
	} {
		if _, err := sdkCheckCommand("relaymesh-sdk-agent", true, []store.SDKMirror{m}); err == nil {
			t.Errorf("check 应拒绝镜像 %+v", m)
		}
		if _, err := sdkInstallCommand("relaymesh-sdk-agent", sdkInstallOpts{}, []store.SDKMirror{m}); err == nil {
			t.Errorf("install 应拒绝镜像 %+v", m)
		}
	}
}

func TestSDKShimInstallCommandRejectsBadHubAddresses(t *testing.T) {
	for _, h := range []string{"", "hub.example.com", "ftp://x", "https://u:p@x.com", "https://x.com/?a=1", "https://x.com/a'b", "https://x.com/$(id)", "https://x.com/a b"} {
		if c, err := sdkShimInstallCommand(h); err == nil {
			t.Errorf("应拒绝 Hub 地址 %q，却得到 %q", h, c)
		}
	}
	got, err := sdkShimInstallCommand("https://hub.example.com/relay/")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"'https://hub.example.com/relay/sdk/cursor/install.sh'", "RELAYMESH_SDK_INSTALL_BASE='https://hub.example.com/relay'", "--no-bridge"} {
		if !strings.Contains(got, want) {
			t.Errorf("命令里应有 %s：%s", want, got)
		}
	}
	if strings.Contains(got, "| sh") || strings.Contains(got, "|sh") {
		t.Errorf("不能把下载直接管道给 sh（下载失败会变成空脚本、退出码 0）：%s", got)
	}
}

// ---------- 真的用 sh 跑一遍：假垫片放在临时目录里 ----------

// sdkSh 在隔离的环境里用 sh 跑命令：HOME 指向临时目录，PATH 只有系统目录（再加调用方给的目录）。
func sdkSh(t *testing.T, home, extraPath, command string) (stdout, stderr string, code int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("管理命令是 POSIX sh 脚本")
	}
	cmd := exec.Command("sh", "-c", command)
	cmd.Env = []string{"HOME=" + home, "PATH=" + strings.Trim(extraPath+":/usr/bin:/bin", ":")}
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	code = 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("sh 没能启动: %v", err)
	}
	return so.String(), se.String(), code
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

const sdkStatusEnvelope = `{"action":"status","event":"done","result":{"shim":{"version":"0.4.1-p2"},"capabilities":["bridge-install-v1","key-ticket-v1","agents-list-v1"]}}`

func TestSDKStatusCommandAgainstFakeShims(t *testing.T) {
	cmd, err := sdkStatusCommand(store.DefaultSDKBin)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("没有垫片", func(t *testing.T) {
		out, _, code := sdkSh(t, t.TempDir(), "", cmd)
		if code != 0 || strings.TrimSpace(out) != `{"rm_probe":"no_shim"}` {
			t.Fatalf("out=%q code=%d", out, code)
		}
	})
	t.Run("新垫片：原样输出 status 信封（~ 在 HOME 下展开）", func(t *testing.T) {
		home := t.TempDir()
		writeExec(t, filepath.Join(home, ".local/bin/relaymesh-sdk-agent"), "#!/bin/sh\n[ \"$1 $2 $3\" = \"bridge status --json\" ] || exit 9\nprintf '%s\\n' '"+sdkStatusEnvelope+"'\n")
		out, _, code := sdkSh(t, home, "", cmd)
		if code != 0 || strings.TrimSpace(out) != sdkStatusEnvelope {
			t.Fatalf("out=%q code=%d", out, code)
		}
	})
	t.Run("旧垫片：bridge 子命令不认识（用法错误，退出码 2）→ 探针 + 版本行", func(t *testing.T) {
		home := t.TempDir()
		writeExec(t, filepath.Join(home, ".local/bin/relaymesh-sdk-agent"), "#!/bin/sh\ncase \"$1\" in version) printf 'relaymesh-sdk-agent 0.2.0-p2（实验版）\\n协议：sdk.v1\\n';; *) echo '不认识的参数' >&2; exit 2;; esac\n")
		out, _, code := sdkSh(t, home, "", cmd)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if code != 0 || len(lines) != 2 || lines[0] != `{"rm_probe":"status_failed","exit":2}` || lines[1] != "relaymesh-sdk-agent 0.2.0-p2（实验版）" {
			t.Fatalf("out=%q code=%d", out, code)
		}
	})
	t.Run("垫片崩了（退出码 7、没有输出）", func(t *testing.T) {
		home := t.TempDir()
		writeExec(t, filepath.Join(home, ".local/bin/relaymesh-sdk-agent"), "#!/bin/sh\nexit 7\n")
		out, _, code := sdkSh(t, home, "", cmd)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if code != 0 || lines[0] != `{"rm_probe":"status_failed","exit":7}` {
			t.Fatalf("out=%q code=%d", out, code)
		}
	})
	t.Run("退出码 0 却没有任何输出也算失败", func(t *testing.T) {
		home := t.TempDir()
		writeExec(t, filepath.Join(home, ".local/bin/relaymesh-sdk-agent"), "#!/bin/sh\nexit 0\n")
		out, _, _ := sdkSh(t, home, "", cmd)
		if !strings.HasPrefix(out, `{"rm_probe":"status_failed","exit":0}`) {
			t.Fatalf("out=%q", out)
		}
	})
	t.Run("垫片不可执行 = 没有垫片", func(t *testing.T) {
		home := t.TempDir()
		p := filepath.Join(home, ".local/bin/relaymesh-sdk-agent")
		writeExec(t, p, "#!/bin/sh\necho hi\n")
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatal(err)
		}
		out, _, _ := sdkSh(t, home, "", cmd)
		if strings.TrimSpace(out) != `{"rm_probe":"no_shim"}` {
			t.Fatalf("out=%q", out)
		}
	})
	t.Run("只给命令名：按 PATH 找", func(t *testing.T) {
		c2, _ := sdkStatusCommand("relaymesh-sdk-agent")
		dir := t.TempDir()
		writeExec(t, filepath.Join(dir, "relaymesh-sdk-agent"), "#!/bin/sh\nprintf '%s\\n' '"+sdkStatusEnvelope+"'\n")
		out, _, code := sdkSh(t, t.TempDir(), dir, c2)
		if code != 0 || strings.TrimSpace(out) != sdkStatusEnvelope {
			t.Fatalf("out=%q code=%d", out, code)
		}
		// PATH 里没有它：缺垫片。
		out, _, _ = sdkSh(t, t.TempDir(), "", c2)
		if strings.TrimSpace(out) != `{"rm_probe":"no_shim"}` {
			t.Fatalf("out=%q", out)
		}
	})
	t.Run("探针不会把标准输入交给垫片", func(t *testing.T) {
		home := t.TempDir()
		writeExec(t, filepath.Join(home, ".local/bin/relaymesh-sdk-agent"), "#!/bin/sh\nif [ -t 0 ]; then echo tty; else cat >/dev/null; fi\nprintf '%s\\n' '"+sdkStatusEnvelope+"'\n")
		out, _, code := sdkSh(t, home, "", cmd)
		if code != 0 || strings.TrimSpace(out) != sdkStatusEnvelope {
			t.Fatalf("out=%q code=%d", out, code)
		}
	})
}

// TestSDKActionCommandsPassArgumentsLiterally 用一个记录 argv 的假垫片确认：镜像前缀里的 & ? ; 空白之外的特殊字符都按字面传给垫片，
// 不会被 shell 解释（前缀整个单引号包裹）。
func TestSDKActionCommandsPassArgumentsLiterally(t *testing.T) {
	home := t.TempDir()
	rec := filepath.Join(home, "argv")
	writeExec(t, filepath.Join(home, "shim"), "#!/bin/sh\nfor a in \"$@\"; do printf '[%s]' \"$a\" >> \""+rec+"\"; done; printf '\\n' >> \""+rec+"\"\n")
	bin := filepath.Join(home, "shim")
	mirrors := []store.SDKMirror{{Name: "fast", Prefix: "https://mirror.example.com/gh~x/a&b=c;d/"}}

	check, err := sdkCheckCommand(bin, true, mirrors)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, code := sdkSh(t, home, "", check); code != 0 {
		t.Fatalf("check 退出码 %d", code)
	}
	install, err := sdkInstallCommand(bin, sdkInstallOpts{Version: "1.5.5", Source: "fast"}, mirrors)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, code := sdkSh(t, home, "", install); code != 0 {
		t.Fatalf("install 退出码 %d", code)
	}
	rollback, _ := sdkRollbackCommand(bin)
	if _, _, code := sdkSh(t, home, "", rollback); code != 0 {
		t.Fatalf("rollback 退出码 %d", code)
	}
	raw, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	wantLines := []string{
		"[bridge][check][--json][--probe][--mirror][fast=https://mirror.example.com/gh~x/a&b=c;d/]",
		"[bridge][install][--json][--version][1.5.5][--source][fast][--mirror][fast=https://mirror.example.com/gh~x/a&b=c;d/]",
		"[bridge][rollback][--json]",
	}
	if got := strings.TrimSpace(string(raw)); got != strings.Join(wantLines, "\n") {
		t.Fatalf("垫片收到的参数不对：\n%s\n期望：\n%s", got, strings.Join(wantLines, "\n"))
	}
}

// TestSDKShimInstallCommandRunsTheDownloadedScript 用假 curl 与假安装脚本确认：参数与环境变量对、下载失败时整条命令失败、临时文件被清理。
func TestSDKShimInstallCommandRunsTheDownloadedScript(t *testing.T) {
	bins := t.TempDir()
	home := t.TempDir()
	rec := filepath.Join(home, "rec")
	tmp := filepath.Join(home, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	// 假 curl：记下请求的地址；输出脚本到 -o 指定的文件。FAIL 文件存在时模拟下载失败（退出码 22）；
	// HTTP404 文件存在时模拟服务器回了错误页：带 -f 的 curl 失败（22），不带 -f 的 curl 照样把错误页存进文件并退出 0（与真 curl 一致）。
	writeExec(t, filepath.Join(bins, "curl"), `#!/bin/sh
url=""; out=""; strict=""
while [ $# -gt 0 ]; do case "$1" in -o) out="$2"; shift 2;; -*f*) strict=1; shift;; -*) shift;; *) url="$1"; shift;; esac; done
printf 'GET %s\n' "$url" >> "`+rec+`"
[ -e "`+filepath.Join(home, "FAIL")+`" ] && exit 22
if [ -e "`+filepath.Join(home, "HTTP404")+`" ]; then
  [ -n "$strict" ] && exit 22
  printf '%s\n' 'printf "RUN error-page\n" >> "`+rec+`"' > "$out"
  exit 0
fi
cat > "$out" <<'EOS'
printf 'RUN base=%s dl=%s args=%s\n' "$RELAYMESH_SDK_INSTALL_BASE" "${RELAYMESH_DOWNLOAD_BASE-unset}" "$*" >> "`+rec+`"
exit "${FAKE_EXIT:-0}"
EOS
`)
	writeExec(t, filepath.Join(bins, "mktemp"), "#!/bin/sh\nf=\""+tmp+"/rm-shim.$$\"; : > \"$f\"; printf '%s\\n' \"$f\"\n")
	cmd, err := sdkShimInstallCommand("https://hub.example.com/relay")
	if err != nil {
		t.Fatal(err)
	}

	if _, _, code := sdkSh(t, home, bins, cmd); code != 0 {
		t.Fatalf("成功路径退出码 %d", code)
	}
	raw, _ := os.ReadFile(rec)
	want := "GET https://hub.example.com/relay/sdk/cursor/install.sh\nRUN base=https://hub.example.com/relay dl=unset args=--no-bridge\n"
	if string(raw) != want {
		t.Fatalf("记录不对：\n%q\n期望：\n%q", raw, want)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("临时文件没有清理：%v", left)
	}

	// 下载失败：整条命令失败（而不是把空脚本交给 sh 然后报成功），也不留临时文件。
	if err := os.WriteFile(filepath.Join(home, "FAIL"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(rec)
	if _, _, code := sdkSh(t, home, bins, cmd); code == 0 {
		t.Fatal("下载失败时命令必须失败")
	}
	if raw, _ = os.ReadFile(rec); strings.Contains(string(raw), "RUN ") {
		t.Fatalf("下载失败不该执行脚本：%q", raw)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("失败时临时文件也要清理：%v", left)
	}
	// 服务器回了错误页（404 / 5xx）：curl 必须带 -f，否则错误页会被存成「脚本」交给 sh 执行，命令还报成功。
	_ = os.Remove(filepath.Join(home, "FAIL"))
	if err := os.WriteFile(filepath.Join(home, "HTTP404"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(rec)
	if _, _, code := sdkSh(t, home, bins, cmd); code == 0 {
		t.Fatal("服务器回错误页时命令必须失败")
	}
	if raw, _ = os.ReadFile(rec); strings.Contains(string(raw), "RUN ") {
		t.Fatalf("错误页被当成脚本执行了：%q", raw)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("错误页时临时文件也要清理：%v", left)
	}
	_ = os.Remove(filepath.Join(home, "HTTP404"))
	// 脚本自己失败：退出码原样传出。
	cmd7 := "FAKE_EXIT=7; export FAKE_EXIT; " + cmd
	if _, _, code := sdkSh(t, home, bins, cmd7); code != 7 {
		t.Fatalf("脚本的退出码应原样传出，得到 %d", code)
	}
}
