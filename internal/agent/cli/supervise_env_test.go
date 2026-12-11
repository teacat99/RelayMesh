package cli

import (
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
)

// 看护靠环境变量把清单里的数据目录交给子进程（#370 F1）：两边用的名字必须是同一个，
// 否则清单里写的目录传不过去，子进程又会回到「按启动者的身份猜默认目录」。
func TestSuperviseDataDirEnvMatchesCLI(t *testing.T) {
	if supervise.DataDirEnv != envDataDir {
		t.Fatalf("看护交给子进程的环境变量名 %q 与命令行读取的 %q 不一致", supervise.DataDirEnv, envDataDir)
	}
}
