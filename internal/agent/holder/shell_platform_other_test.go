//go:build !windows && !android

package holder

import (
	"strings"
	"testing"
)

// Android 适配（#355）不能改变其他类 Unix 平台的行为：指纹登记为「无需升级」（bump none）的前提就是这一点。
// 这个测试把「其他平台没有额外候选、额外目录、额外错误文字，默认 PATH 与以前逐字相同」钉住，谁改了谁要重新评估指纹登记。
func TestOtherUnixShellResolutionIsUnchanged(t *testing.T) {
	if got := platformShellFirst(); got != nil {
		t.Fatalf("非 Android 平台不应有额外的 shell 候选: %v", got)
	}
	if got := platformShellDirs(); got != nil {
		t.Fatalf("非 Android 平台不应有额外的 shell 目录: %v", got)
	}
	if got := platformShellHint(); got != "" {
		t.Fatalf("非 Android 平台的「找不到 shell」错误文字不应变化: %q", got)
	}
	const legacy = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	if got := platformDefaultPATH(); got != legacy {
		t.Fatalf("默认 PATH 与以前不同: %q", got)
	}
	// 环境里没有 PATH 时补的就是它。
	env := buildEnv([]string{"HOME=/h"}, "/bin/sh", "/h", "u")
	if !strings.Contains(strings.Join(env, "\n"), "PATH="+legacy) {
		t.Fatalf("buildEnv 没有补上默认 PATH: %v", env)
	}
}
