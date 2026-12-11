//go:build !windows && !android

package holder

// 除 Android 外的类 Unix 平台：候选与默认 PATH 保持原样（Linux / macOS 的行为不因 Android 适配而改变）。

// platformShellFirst 没有额外候选。
func platformShellFirst() []string { return nil }

// platformShellDirs 没有额外目录。
func platformShellDirs() []string { return nil }

// platformShellHint 没有额外的已检查位置（错误信息与以前逐字相同）。
func platformShellHint() string { return "" }

// platformDefaultPATH 是环境里没有 PATH 时补的默认值。
func platformDefaultPATH() string {
	return "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
}
