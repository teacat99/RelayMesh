package agent

import (
	"os"
	"path/filepath"
	"runtime"
)

const (
	// OpenWrtReleaseFile 是 OpenWrt 系固件（QWRT、ImmortalWrt、iStoreOS 等）都带的版本文件，用它识别这类系统。
	OpenWrtReleaseFile = "/etc/openwrt_release"
	// OpenWrtDataDir 是 OpenWrt 上 root 的默认数据目录：它在 overlay（闪存）上，重启不丢。
	OpenWrtDataDir = "/etc/relaymesh-agent"
)

// openWrtRelease 是实际检查的版本文件路径；测试里替换成临时文件。
var openWrtRelease = OpenWrtReleaseFile

// onOpenWrt 报告这是不是 OpenWrt 系固件。
func onOpenWrt() bool {
	_, err := os.Stat(openWrtRelease)
	return err == nil
}

// DefaultDataDir 返回身份文件等持久数据的默认目录（按是否以管理员权限运行区分）。
//
//	Linux  root : /var/lib/relaymesh-agent          普通用户: $XDG_STATE_HOME 或 ~/.local/state 下的 relaymesh-agent
//	OpenWrt root: /etc/relaymesh-agent              （OpenWrt 的 /var 指向 /tmp，是内存盘，放在那里重启就会丢掉身份）
//	macOS  root : /Library/Application Support/RelayMesh Agent   普通用户: ~/Library/Application Support/RelayMesh Agent
//	Windows 管理员: %ProgramData%\RelayMesh\Agent    普通用户: %LocalAppData%\RelayMesh\Agent
func DefaultDataDir() string {
	return defaultDataDir(runtime.GOOS, IsElevated(), onOpenWrt())
}

// DataDirFor 返回「以管理员（elevated 为 true）或普通用户身份运行」时 DefaultDataDir 会给出的目录（当前系统，OpenWrt 照常识别）。
// 同一份服务清单可能被不同身份启动，命令行核对身份时要能同时看到两个位置（#370）；它不创建任何目录。
func DataDirFor(elevated bool) string { return defaultDataDir(runtime.GOOS, elevated, onOpenWrt()) }

// WindowsUserDataDir 返回 Windows 用户级安装的默认数据目录（%LocalAppData%\RelayMesh\Agent），与当前进程是否提权无关。
// 管理员窗口里的 DefaultDataDir 是系统级的 %ProgramData% 那个，而「用户级 + 最高权限」安装的守护进程与身份放在这里：
// 不区分这两处，管理员窗口里不带选项的 holder 命令就会去连错套接字（#367）。
func WindowsUserDataDir() string { return defaultDataDir("windows", false, false) }

// defaultDataDir 是 DefaultDataDir 的纯函数形式：系统、权限与是否 OpenWrt 都由参数给出，便于测试。
func defaultDataDir(goos string, elevated, openWrt bool) string {
	switch goos {
	case "windows":
		if elevated {
			return filepath.Join(envOr("ProgramData", `C:\ProgramData`), "RelayMesh", "Agent")
		}
		return filepath.Join(envOr("LocalAppData", filepath.Join(homeDir(), "AppData", "Local")), "RelayMesh", "Agent")
	case "darwin":
		if elevated {
			return "/Library/Application Support/RelayMesh Agent"
		}
		return filepath.Join(homeDir(), "Library", "Application Support", "RelayMesh Agent")
	default:
		if elevated {
			if openWrt {
				return OpenWrtDataDir
			}
			return "/var/lib/relaymesh-agent"
		}
		return filepath.Join(envOr("XDG_STATE_HOME", filepath.Join(homeDir(), ".local", "state")), "relaymesh-agent")
	}
}

// DefaultConfigDir 返回服务配置与已信任服务器指纹（known_servers）的默认目录。
func DefaultConfigDir() string {
	elevated := IsElevated()
	switch runtime.GOOS {
	case "windows", "darwin":
		return DefaultDataDir()
	default:
		if elevated {
			return "/etc/relaymesh-agent"
		}
		return filepath.Join(envOr("XDG_CONFIG_HOME", filepath.Join(homeDir(), ".config")), "relaymesh-agent")
	}
}

// HardenDir 把目录收紧为仅本人（与管理员 / SYSTEM）可访问：Unix 由创建时的 0700 保证，Windows 设置私有 ACL。
// 会话守护进程的目录（状态文件与本地套接字）靠它防止其他用户接入。
func HardenDir(dir string) error { return hardenDir(dir) }

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	if runtime.GOOS == "windows" {
		return `C:\Users\Default`
	}
	return "/tmp"
}
