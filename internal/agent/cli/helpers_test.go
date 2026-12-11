package cli

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// skipOnWindows 跳过只在 POSIX 系统上有意义的用例：清单与单元里写的 POSIX 绝对路径、用 /bin/sh 脚本冒充的程序、
// systemd 单元的解析等，在 Windows 上要么根本不成立（filepath.IsAbs("/usr/bin/x") 为假），要么用不到。
func skipOnWindows(t *testing.T, why string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip(why)
	}
}

// skipUnlessLinux 跳过要用真实看护（supervise）的用例：看护靠 flock、/proc 与进程组，只在 Linux 上实现，
// 其它系统一律返回「不支持」（macOS 有 launchd、Windows 有计划任务，不需要它）。
func skipUnlessLinux(t *testing.T, why string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip(why)
	}
}

// useReadOnlyRealSys 让一条用例读真实主机的只读信息（goos、uid、HOME、可执行文件位置……），
// 但把所有会动手的入口都堵上：路径前缀指向临时目录、外部命令一律报错。
// 给「参数不合规，必须在任何副作用之前退出」这类用例用：它们本来就走不到动手那一步；
// 万一校验以后不再拦住，也只会在这里失败，不会碰到这台机器上真实装着的服务。
//
// 放在不分平台的辅助文件里：用到它的 wintask_highest_test.go 不带构建标签，Windows 上也要编译；
// 它只依赖 install.go 里不分平台的 sysOps / realSys / installRealSys。
func useReadOnlyRealSys(t *testing.T) {
	t.Helper()
	old := installRealSys
	t.Cleanup(func() { installRealSys = old })
	root := t.TempDir()
	installRealSys = func() (sysOps, error) {
		s, err := realSys()
		if err != nil {
			return s, err
		}
		s.root = root
		s.host = nil
		s.run = func(name string, args ...string) (string, error) {
			return "", fmt.Errorf("这条用例不该走到动手那一步，却执行了外部命令 %s", name)
		}
		return s, nil
	}
}

func testEnv(t *testing.T) Env {
	t.Helper()
	e := Env{Version: "1.7.0-test", Prog: "relaymesh-agent", Stdout: &syncBuffer{}, Stderr: &syncBuffer{}, Stdin: strings.NewReader("")}
	e.normalize()
	return e
}

func testConfig(t *testing.T, c common) (common, resolved) {
	t.Helper()
	if c.server == "" {
		c.server = "https://relay.example.com"
	}
	c.dataDir = t.TempDir()
	c.configDir = t.TempDir()
	if c.holderMode == "" {
		// 沿用单服务（内嵌）形态做基线；双服务形态由 holder_install_test.go 专门覆盖。
		c.holderMode = "embedded"
	}
	cfg, err := c.resolve(testEnv(t), false)
	if err != nil {
		t.Fatal(err)
	}
	return c, cfg
}
