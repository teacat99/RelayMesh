//go:build android

package holder

// Android 没有 /etc/passwd，系统 shell 是 /system/bin/sh（mksh），PATH 也与桌面 Linux 不同（#355 S0 实测）。
// 模拟器镜像里 /bin 是指向 /system/bin 的链接，所以旧候选碰巧能用；真机镜像通常没有 /bin，必须显式给出系统路径。

// platformShellFirst 是排在「账户 shell / $SHELL」之后、通用候选之前的本平台 shell。
func platformShellFirst() []string { return []string{"/system/bin/sh"} }

// platformShellDirs 是 findShell 额外优先查找的目录。
func platformShellDirs() []string { return []string{"/system/bin", "/system/xbin"} }

// platformShellHint 补在「找不到可用的 shell」错误里已检查位置的末尾。
func platformShellHint() string { return "、/system/bin/sh" }

// platformDefaultPATH 是环境里没有 PATH 时补的默认值（正常情况下 App 进程从 zygote 继承了完整的 PATH，不会走到这里）。
func platformDefaultPATH() string { return "/system/bin:/system/xbin:/vendor/bin" }
