package cli

import (
	"os"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/relsign/trust"
)

// ttyProbeEnv 与 ttyProbeMain 是「真实终端端到端检查」的子进程入口（只在 Linux 上由 fakeroot_tty_linux_test.go 提供）。
const ttyProbeEnv = "RM_CLI_TTY_PROBE"

var ttyProbeMain func() int

// 这个包里关于自动升级的测试讲的是「命令的行为」：默认不带任何编进程序的公钥，
// 需要「编进程序的公钥」的用例自己用 trust.SetTextsForTest 提供，不依赖发布用的真实公钥。
// 发布构建里真正编进去的名单由 internal/relsign/trust 的测试把关。
func TestMain(m *testing.M) {
	// 真实终端的端到端检查（fakeroot_tty_linux_test.go）会把本测试程序当作子进程再执行一遍，并带上这个环境变量：
	// 此时不跑任何用例，只执行那个检查要驱动的那一小段代码。
	if ttyProbeMain != nil && os.Getenv(ttyProbeEnv) != "" {
		os.Exit(ttyProbeMain())
	}
	restore := trust.SetTextsForTest(nil)
	code := m.Run()
	restore()
	os.Exit(code)
}
