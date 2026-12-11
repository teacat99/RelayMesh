package agent

import (
	"os"
	"runtime"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Android App（原生 Agent，#355）里的 Agent 靠这几个环境变量得知自己在哪台设备上、用什么身份：
// Go 读不到 Build.MODEL 与系统版本，内核主机名在 Android 上也只是 localhost。
// 它们和 HostMeta 里的其他字段一样是不可信自报字段，服务端会净化；带 RELAYMESH_ 前缀，终端会话与模型执行的环境里会被过滤掉。
const (
	EnvAndroidName = "RELAYMESH_ANDROID_NAME" // 设备名，例如「Pixel 7」；用作主机名
	EnvAndroidInfo = "RELAYMESH_ANDROID_INFO" // 系统描述，例如「Android 14 (API 34)」
	EnvProvider    = "RELAYMESH_PROVIDER"     // 权限提供者：native / shizuku / su；缺省 native
	// 设备日志读取（#427 第二增量）的两个来源：App 自己的设备日志文件与 Agent 库的日志文件。空 / 缺省表示这台设备不提供那个来源。见 device_log.go。
	EnvDeviceLog = "RELAYMESH_DEVICE_LOG"
	EnvAgentLog  = "RELAYMESH_AGENT_LOG"
)

// HostMeta 收集握手时自报的主机信息。它们全部是「不可信自报字段」，服务端会净化并只按纯文本展示，
// 仅用于让管理员在启用时辨认主机——真正的身份是公钥。
func HostMeta(version, kind string) termproto.Meta {
	host, _ := os.Hostname()
	osDesc := osDescription()
	var env, prov string
	if runtime.GOOS == "android" {
		env, prov, host, osDesc = androidMeta(os.Getenv, host)
	}
	return termproto.Meta{
		Host: host,
		OS:   osDesc,
		Arch: runtime.GOARCH,
		Plat: runtime.GOOS + "-" + runtime.GOARCH,
		Ver:  version,
		Priv: PrivLevel(),
		Kind: kind,
		// 文件能力（stat / hash / 拉取 / push_url）永远具备；是否允许使用由服务端闸门与本机一票否决决定。
		Files: true,
		// 认识「整个文件系统」哨兵（termproto.FileRootAll）：令牌被明确授予该开关时才会用到。
		FilesAll: true,
		Env:      env,
		Prov:     prov,
	}
}

// androidMeta 算出 Android 上的运行环境、权限提供者、主机名与系统描述。host 是外壳没有给设备名时的回落值（内核主机名）。
// 它不依赖 GOOS，所以能在任何平台上单测；HostMeta 只在 GOOS=android 时调用它。
func androidMeta(getenv func(string) string, host string) (env, prov, name, desc string) {
	prov = strings.TrimSpace(getenv(EnvProvider))
	if prov == "" {
		prov = termproto.ProvNative
	}
	name = strings.TrimSpace(getenv(EnvAndroidName))
	if name == "" {
		name = host
	}
	desc = strings.TrimSpace(getenv(EnvAndroidInfo))
	if desc == "" {
		desc = "Android"
	}
	return termproto.EnvAndroid, prov, name, desc
}

// osDescription 返回人类可读的系统描述（限长由服务端处理）。
func osDescription() string {
	switch runtime.GOOS {
	case "linux":
		if raw, err := os.ReadFile("/etc/os-release"); err == nil {
			if v := osReleaseValue(string(raw), "PRETTY_NAME"); v != "" {
				return v
			}
		}
		return "Linux"
	case "darwin":
		return darwinVersion()
	default:
		return runtime.GOOS
	}
}

func osReleaseValue(content, key string) string {
	for _, line := range strings.Split(content, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && k == key {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}
