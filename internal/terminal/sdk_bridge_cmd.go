package terminal

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// SDK 桥管理的固定命令（#384 二期）。
//
// Hub 在主机上运行的每一条管理命令都是这里拼出来的固定串：没有用户自由文本，只有几处经过校验的动态部分——
// 垫片路径（headlessBinRe 校验，与预设里的 Bin 同一个规则）、版本号（sdkVersionRe）、下载源名字（镜像名规则）、
// 镜像清单与 Hub 地址（保存时已校验，这里再校验一次并整个单引号包裹）。命令走 Exec 的全部闸门，与「运行预设」一样。

var (
	// sdkVersionRe 与垫片的 versionRe 同一个口径（可带一个 v 前缀，垫片会去掉）。
	sdkVersionRe = regexp.MustCompile(`^v?[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-[0-9A-Za-z.]{1,24})?$`)
	// sdkSourceRe 是 --source 的值：auto / github / 镜像名（与镜像名同一个字符集，大小写不分由垫片处理）。
	sdkSourceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
)

// sdkManagedShell 是管理命令用的 shell：显式写 sh，不依赖主机上默认 shell 的写法（管理命令是 POSIX sh 脚本）。
const sdkManagedShell = "sh"

// sdkBinOK 报告垫片路径写法是否合法：与预设里 Bin 的校验同一个规则，且不是「前缀命令」（env、sudo 之类）。
func sdkBinOK(bin string) bool {
	return bin != "" && headlessBinRe.MatchString(bin) && !store.IsHeadlessPrefixCmd(bin)
}

// sdkInstallOpts 是 `bridge install` 的可选项。零值 = 装最新版、自动选下载源。
type sdkInstallOpts struct {
	Version string // 空 = 最新；否则 X.Y.Z（可带 v 与预发布后缀）
	Source  string // 空 / auto = 自动；github；或镜像名
}

func (o sdkInstallOpts) validate() error {
	if o.Version != "" && !sdkVersionRe.MatchString(o.Version) {
		return errors.New("版本号要写成 主.次.修订（例如 1.5.5）")
	}
	if o.Source != "" && !sdkSourceRe.MatchString(o.Source) {
		return errors.New("下载源只能是 auto、github 或已配置的镜像名")
	}
	return nil
}

// sdkMirrorFlags 把镜像清单拼成重复的 `--mirror '名字=前缀'`（整个单引号包裹）；再校验一遍，不合法的直接报错而不是悄悄丢掉。
func sdkMirrorFlags(mirrors []store.SDKMirror) ([]string, error) {
	var out []string
	for _, m := range mirrors {
		n, err := store.NormalizeSDKMirror(m)
		if err != nil {
			return nil, err
		}
		out = append(out, "--mirror", shellQuote(n.Name+"="+n.Prefix))
	}
	return out, nil
}

// sdkStatusCommand 是「状态探针」：垫片在就跑 `bridge status --json`，不在就答「缺垫片」，跑不动就把退出码与垫片自己报的版本带回来。
// 它在没有垫片 / 垫片太旧（没有 bridge 子命令，会以用法错误退出）时也是安全的：旧垫片对 `bridge status --json` 只会拒绝参数，不会开始任何运行。
//
// 输出的第一行永远是一个 JSON 对象：垫片的 status 信封（{"event":"done","action":"status","result":{…}}），
// 或 Hub 自己的探针（{"rm_probe":"no_shim"} / {"rm_probe":"status_failed","exit":N}，后者后面跟一行垫片的版本文字）。
func sdkStatusCommand(bin string) (string, error) {
	if !sdkBinOK(bin) {
		return "", errors.New("垫片路径不合法")
	}
	// 带斜杠的是路径，只认「存在且可执行」（command -v 对不可执行的路径也会成功）；不带斜杠的是命令名，按 PATH 找。
	return `B=` + bin + `; if case "$B" in */*) [ -x "$B" ];; *) command -v "$B" >/dev/null 2>&1;; esac; then ` +
		`OUT="$("$B" bridge status --json </dev/null 2>/dev/null)"; RC=$?; ` +
		`if [ "$RC" = 0 ] && [ -n "$OUT" ]; then printf '%s\n' "$OUT"; ` +
		`else printf '{"rm_probe":"status_failed","exit":%s}\n' "$RC"; "$B" version </dev/null 2>/dev/null | head -n 1; fi; ` +
		`else printf '{"rm_probe":"no_shim"}\n'; fi`, nil
}

// sdkCheckCommand 是 `bridge check --json [--probe]`：查官方最新版本并与已装的比较；probe 为真时再探测各下载源（不下载）。
func sdkCheckCommand(bin string, probe bool, mirrors []store.SDKMirror) (string, error) {
	if !sdkBinOK(bin) {
		return "", errors.New("垫片路径不合法")
	}
	parts := []string{bin, "bridge", "check", "--json"}
	if probe {
		parts = append(parts, "--probe")
	}
	mf, err := sdkMirrorFlags(mirrors)
	if err != nil {
		return "", err
	}
	return strings.Join(append(parts, mf...), " ") + " </dev/null", nil
}

// sdkInstallCommand 是 `bridge install --json [--version V] [--source S] [--mirror …]`：安装 / 更新官方桥。
func sdkInstallCommand(bin string, o sdkInstallOpts, mirrors []store.SDKMirror) (string, error) {
	if !sdkBinOK(bin) {
		return "", errors.New("垫片路径不合法")
	}
	if err := o.validate(); err != nil {
		return "", err
	}
	parts := []string{bin, "bridge", "install", "--json"}
	if o.Version != "" {
		parts = append(parts, "--version", o.Version)
	}
	if o.Source != "" {
		parts = append(parts, "--source", o.Source)
	}
	mf, err := sdkMirrorFlags(mirrors)
	if err != nil {
		return "", err
	}
	return strings.Join(append(parts, mf...), " ") + " </dev/null", nil
}

// sdkRollbackCommand 是 `bridge rollback --json`：把 current 与 previous 对调（垫片先对 previous 做握手自检）。
func sdkRollbackCommand(bin string) (string, error) {
	if !sdkBinOK(bin) {
		return "", errors.New("垫片路径不合法")
	}
	return bin + " bridge rollback --json </dev/null", nil
}

// sdkShimInstallCommand 在主机上从这个 Hub 安装 / 更新垫片（只装垫片，桥另外装：--no-bridge）。
// 先把脚本下载到临时文件再执行——直接 `curl | sh` 在下载失败时会把空脚本交给 sh、退出码 0，看起来像成功。
// hub 是主机访问本 Hub 的地址（已校验）；垫片的二进制与校验和也从同一个地址取（脚本里没有别的来源，没有 GitHub 回退）。
func sdkShimInstallCommand(hub string) (string, error) {
	h, err := store.NormalizeSDKHubURL(hub)
	if err != nil || h == "" {
		return "", errors.New("Hub 地址不合法")
	}
	u := shellQuote(h + "/sdk/cursor/install.sh")
	return `U=` + u + `; T="$(mktemp)" && { if command -v curl >/dev/null 2>&1; then curl -fsSL "$U" -o "$T"; else wget -qO "$T" "$U"; fi; } && ` +
		`RELAYMESH_SDK_INSTALL_BASE=` + shellQuote(h) + ` sh "$T" --no-bridge; RC=$?; rm -f "$T"; exit $RC`, nil
}

// sdkAgentsLimit 是向垫片要的会话条数：垫片的默认值；sdkAgentsMaxLimit 是垫片 --limit 的上限（与 sdkbridge.MaxAgentsLimit 一致，测试对照）。
const (
	sdkAgentsLimit    = 100
	sdkAgentsMaxLimit = 200
)

// sdkKeyArgs 是命令里 Hub 保管 Key 的取用凭据：一次性票据与取 Key 用的 Hub 地址（--key-ticket / --key-url）。
type sdkKeyArgs struct{ Ticket, URL string }

// sdkAgentsCommand 是 `agents --json --workspace <dir> --limit N`：列出工作目录里的本地 SDK 会话（只读，#406）。
//
// 垫片不在时答 {"rm_probe":"no_shim"}（与状态探针同一个约定）。旧垫片没有 agents 子命令，也不认识 --json：它们读完全部参数之前就以用法错误
// 退出（退出码 2），什么都不会运行——这正是命令里总带 --json 的原因之一（deriveSDKSessions 据此认出「垫片太旧」）。
// 动态部分只有三处：垫片路径与工作目录经校验（目录整个单引号包裹），Key 票据与地址再核对一遍形状（与预设运行同一道关）。
// 命令的退出码就是垫片的退出码（垫片是 then 分支的最后一条命令）。
func sdkAgentsCommand(bin, dir string, limit int, key *sdkKeyArgs) (string, error) {
	if !sdkBinOK(bin) {
		return "", errors.New("垫片路径不合法")
	}
	if err := headlessDirOK(dir, false); err != nil {
		return "", err
	}
	if limit < 1 || limit > sdkAgentsMaxLimit {
		return "", errors.New("会话条数要在 1 到 " + strconv.Itoa(sdkAgentsMaxLimit) + " 之间")
	}
	parts := []string{`"$B"`, "agents", "--json", "--workspace", shellQuote(dir), "--limit", strconv.Itoa(limit)}
	if key != nil {
		if err := checkKeyTicketArgs(key.Ticket, key.URL); err != nil {
			return "", err
		}
		parts = append(parts, "--key-ticket", shellQuote(key.Ticket), "--key-url", shellQuote(key.URL))
	}
	return `B=` + bin + `; if case "$B" in */*) [ -x "$B" ];; *) command -v "$B" >/dev/null 2>&1;; esac; then ` +
		strings.Join(parts, " ") + ` </dev/null; else printf '{"rm_probe":"no_shim"}\n'; fi`, nil
}
