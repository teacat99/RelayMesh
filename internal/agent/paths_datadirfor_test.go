package agent

import (
	"path/filepath"
	"runtime"
	"testing"
)

// DataDirFor 给出两种身份各自的默认目录，必须与 DefaultDataDir 对本进程身份的取值一致，
// 否则 status 的身份核对会去看一个服务根本不会用的目录。
func TestDataDirForMatchesDefaultDataDir(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	if got, want := DataDirFor(IsElevated()), DefaultDataDir(); got != want {
		t.Errorf("DataDirFor(%v) = %q，DefaultDataDir() = %q", IsElevated(), got, want)
	}
	// XDG_STATE_HOME 只在 Linux 上决定默认目录；macOS 用「应用程序支持」目录、Windows 用 %LOCALAPPDATA%，不看它。
	if got, want := DataDirFor(false), filepath.Join(state, "relaymesh-agent"); runtime.GOOS == "linux" && got != want {
		t.Errorf("普通用户的默认目录 = %q，想要 %q（应跟 XDG_STATE_HOME）", got, want)
	}
	if DataDirFor(true) == DataDirFor(false) {
		t.Errorf("管理员与普通用户的默认目录应不同：%q", DataDirFor(true))
	}
}
