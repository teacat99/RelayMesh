package installer

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// 用户 #2797（QWRT 路由器，OpenWrt 系固件）：安装命令报「不支持的操作系统: Linlx」。
//
// 根因：detect_platform 用 `tr '[:upper:]' '[:lower:]'` 转小写；BusyBox 没编译 tr 的字符类支持时，
// [:upper:] 被当成普通字符序列逐位对应（u→l、p→o…），「Linux」就变成了「Linlx」。
// 这里用一个按同样方式出错的 tr 垫片复现，并要求平台检测不依赖 tr。

// extractShellFunc 取出脚本里顶格的 `name() {` 到顶格 `}` 之间的整个函数。
func extractShellFunc(t *testing.T, script, name string) string {
	t.Helper()
	start := strings.Index(script, "\n"+name+"() {\n")
	if start < 0 {
		t.Fatalf("脚本里没有找到函数 %s", name)
	}
	rest := script[start+1:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatalf("函数 %s 没有找到结尾的 }", name)
	}
	return rest[:end+3]
}

// fakeBusyBoxBin 造一个只含 uname 与 tr 的目录：uname 按环境变量回答；tr 模拟没有字符类支持的 BusyBox。
func fakeBusyBoxBin(t *testing.T) string {
	t.Helper()
	realTr, err := exec.LookPath("tr")
	if err != nil {
		t.Skip("没有 tr，无法搭建垫片")
	}
	dir := t.TempDir()
	uname := `#!/bin/sh
case "$1" in
    -m) printf '%s\n' "$FAKE_UNAME_M" ;;
    *) printf '%s\n' "$FAKE_UNAME_S" ;;
esac
`
	// [:upper:] / [:lower:] 当作普通字符序列：去掉两边相同的 [ : ] 之后，逐位对应就是 upper→lower（u→l、p→o、p→w、e→e、r→r）。
	tr := `#!/bin/sh
if [ "$1" = '[:upper:]' ] && [ "$2" = '[:lower:]' ]; then
    exec "` + realTr + `" 'upper' 'lower'
fi
exec "` + realTr + `" "$@"
`
	for name, body := range map[string]string{"uname": uname, "tr": tr} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestDetectPlatformSurvivesBusyBoxTr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("需要 POSIX sh")
	}
	raw, err := RawScript(ScriptSh)
	if err != nil {
		t.Fatal(err)
	}
	fn := extractShellFunc(t, string(raw), "detect_platform")
	bin := fakeBusyBoxBin(t)

	// 先确认垫片真的会复现事故：旧写法在它面前得到 Linlx。
	if sh, err := exec.LookPath("sh"); err == nil {
		cmd := exec.Command(sh, "-c", `uname -s | tr '[:upper:]' '[:lower:]'`)
		cmd.Env = []string{"PATH=" + bin, "FAKE_UNAME_S=Linux", "FAKE_UNAME_M=aarch64"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("垫片自检失败: %v", err)
		}
		if got := strings.TrimSpace(string(out)); got != "Linlx" {
			t.Fatalf("垫片没有复现 BusyBox 的行为：旧写法得到 %q，期望 Linlx", got)
		}
	}

	harness := `die() { printf '%s\n' "$*" >&2; exit 1; }
` + fn + `
detect_platform
printf '%s %s\n' "${OS}" "${ARCH}"
`
	cases := []struct {
		name    string
		unameS  string
		unameM  string
		want    string // 成功时的「OS ARCH」
		wantErr string // 失败时 stderr 应包含的内容
	}{
		{"路由器：Linux + aarch64（用户 #2797）", "Linux", "aarch64", "linux arm64", ""},
		{"Linux + x86_64", "Linux", "x86_64", "linux amd64", ""},
		{"全小写的 linux", "linux", "amd64", "linux amd64", ""},
		{"macOS 苹果芯片", "Darwin", "arm64", "darwin arm64", ""},
		{"Windows 的 Git Bash", "MINGW64_NT-10.0-19045", "x86_64", "windows amd64", ""},
		{"Windows 的 MSYS", "MSYS_NT-10.0-19045", "x86_64", "windows amd64", ""},
		{"Windows 的 Cygwin", "CYGWIN_NT-10.0", "x86_64", "windows amd64", ""},
		{"不支持的系统会带上原值与 CPU", "FreeBSD", "amd64", "", "不支持的操作系统: FreeBSD（CPU: amd64）"},
		{"不支持的 CPU 会带上原值与系统", "Linux", "armv7l", "", "不支持的 CPU 架构: armv7l（系统: Linux）"},
	}
	for _, shellName := range []string{"sh", "bash"} {
		shell, err := exec.LookPath(shellName)
		if err != nil {
			continue
		}
		for _, tc := range cases {
			t.Run(shellName+"/"+tc.name, func(t *testing.T) {
				// PATH 里只有垫片：既没有真的 uname，也没有认得字符类的 tr。
				cmd := exec.Command(shell, "-c", harness)
				cmd.Env = []string{"PATH=" + bin, "FAKE_UNAME_S=" + tc.unameS, "FAKE_UNAME_M=" + tc.unameM}
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if tc.wantErr != "" {
					if err == nil {
						t.Fatalf("应当失败，却得到 %q", strings.TrimSpace(string(out)))
					}
					if !strings.Contains(stderr.String(), tc.wantErr) {
						t.Fatalf("错误信息里应含 %q，实际: %s", tc.wantErr, stderr.String())
					}
					return
				}
				if err != nil {
					t.Fatalf("平台检测失败: %v\n%s", err, stderr.String())
				}
				if got := strings.TrimSpace(string(out)); got != tc.want {
					t.Fatalf("得到 %q，期望 %q", got, tc.want)
				}
			})
		}
	}
}

// 整个安装脚本都不许再用 tr 的字符类：BusyBox 没编译它时会悄悄转错字符，而不是报错。
func TestInstallScriptAvoidsTrCharacterClasses(t *testing.T) {
	raw, err := RawScript(ScriptSh)
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`\btr\s+['"]?\[:`)
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue // 注释里解释事故原因时会写到它
		}
		if re.MatchString(line) {
			t.Errorf("install.sh 第 %d 行用了 tr 的字符类（BusyBox 可能不支持，会把 Linux 转成 Linlx）: %s", i+1, line)
		}
	}
}
