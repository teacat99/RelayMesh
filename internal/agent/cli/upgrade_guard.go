package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 升级前的身份核对（#371 / Q321）。
//
// 没有系统服务管理器的 Linux 主机上，Agent 由程序自带的看护拉起。看护清单里写着 Agent 的数据目录（身份就放在那里），
// 但旧版本的看护并不把它交给 Agent——Agent 按「谁启动它」取默认目录：桌面自启拉起的是普通用户身份，用的是普通用户的默认位置，
// 与清单里写的（比如 sudo 安装时落下的管理员默认位置）常常不是同一个。新版本的看护改成老老实实用清单里的目录，
// 于是「原地升级」一次，在线的主机会悄悄换成另一个机器码：旧的那台在 Web 上变成离线，多出一台等人启用的新主机。
//
// 所以手动升级动手之前，先把清单指向的身份与本机上的其它身份对一遍：只有一个身份、或清单指向的就是唯一的那个，什么也不说；
// 清单指向的身份与另一个身份并存时，说清楚两边是谁，要求使用者确认之后才升级（--yes，或在终端里回答 y）。
// 核对只读，不创建、不修改任何东西；Web 一键升级与自动升级（--from / --auto-rollback）不经过这里。

// identityRisk 描述一次升级可能换掉在线身份的风险。
type identityRisk struct {
	Manifest string        // 已安装服务的 Agent 清单路径
	Declared identityDir   // 清单写明的数据目录（Code 为空表示那里还没有身份）
	Others   []identityDir // 机器码与清单指向的不同的其它身份
}

// upgradeIdentityRisk 找出升级会让在线身份换掉的风险；没有风险（或判断不了）时 ok 为 false。
// 只对没有系统服务管理器的 Linux 主机判断：systemd 等服务管理器的单元由固定身份运行，不存在「谁拉起它谁说了算」的歧义。
func (s sysOps) upgradeIdentityRisk(o upgradeOptions) (identityRisk, bool) {
	if !s.onUserlandHost() {
		return identityRisk{}, false
	}
	scope, err := s.installedScope(o.wantUser)
	if err != nil {
		return identityRisk{}, false
	}
	raw, err := os.ReadFile(s.p(scope.unitPath))
	if err != nil {
		return identityRisk{}, false
	}
	declared := declaredDataDirOf(raw)
	if declared == "" {
		return identityRisk{}, false
	}
	declared = filepath.Clean(declared)
	// 用户级安装、身份放在普通用户的默认位置：这是「装对了」的样子（比如在 DroidDeck 上改用 --user 重装之后）——
	// 谁来拉起它，取到的默认目录都是同一个，不存在换身份的可能；旧管理员身份留下的孤儿目录不该每次升级都来问一遍。
	if scope.user && declared == filepath.Clean(defaultDataDirFor(false)) {
		return identityRisk{}, false
	}
	risk := identityRisk{Manifest: scope.unitPath, Declared: identityDir{Dir: declared}}
	var others []identityDir
	for _, d := range s.identityDirs(declared) {
		switch {
		case d.Dir == declared:
			risk.Declared = d
		case d.Code != "":
			others = append(others, d)
		}
	}
	for _, d := range others {
		if d.Code != risk.Declared.Code {
			risk.Others = append(risk.Others, d)
		}
	}
	return risk, len(risk.Others) > 0
}

// text 是给使用者看的说明：两边各是谁、为什么要拦、怎么判断该怎么办。
func (r identityRisk) text(env Env) string {
	var b strings.Builder
	b.WriteString("⚠ 升级前核对：这台主机上有不止一个 Agent 身份（机器码），升级之后在线的那一个可能会换掉。\n")
	fmt.Fprintf(&b, "  已安装的服务清单 %s 指向的数据目录是 %s", r.Manifest, r.Declared.Dir)
	if r.Declared.Code != "" {
		fmt.Fprintf(&b, "，机器码 %s。\n", r.Declared.Code)
	} else {
		b.WriteString("，那里还没有身份（升级后看护会在那里新建一个）。\n")
	}
	b.WriteString("  这台主机上另外还有：\n")
	for _, o := range r.Others {
		fmt.Fprintf(&b, "    %s  机器码 %s（%s）\n", o.Dir, o.Code, strings.Join(o.Roles, "；"))
	}
	b.WriteString("  为什么要先核对：如果现在装着的是旧版本，它的看护不把清单里的数据目录交给 Agent，在线的可能是上面「另外」的身份；\n" +
		"  新版本的看护会老老实实用清单里的目录，升级之后在线的主机就会换成清单指向的那个——\n" +
		"  原来那台在 Web 上变成离线，并多出一台等你启用的新主机。\n")
	b.WriteString("  先去 Web 的「接入主机」里看当前在线的是哪个机器码：\n")
	if r.Declared.Code != "" {
		fmt.Fprintf(&b, "    · 在线的就是 %s（清单指向的那个）：放心，确认后继续升级；\n", r.Declared.Code)
	} else {
		b.WriteString("    · 你就是想让它换成新建的身份：确认后继续升级；\n")
	}
	fmt.Fprintf(&b, "    · 在线的是另一个：先让安装与它一致——卸载（不加 --purge，机器码与数据都保留）后按「仅当前用户」重装（%s，别加 sudo），再升级。\n",
		env.Prog+" install --user …")
	return b.String()
}

// guardUpgradeIdentity 在手动升级动手之前核对身份：有风险时说明情况，要使用者确认（--yes，或在终端里回答 y）才继续。
// 问话与安装共用同一条通道：标准输入是终端就用它，否则退到 /dev/tty——Web 的「升级窗口」给的是
// `curl … | sudo sh -s -- agent upgrade …`，标准输入被管道占着，使用者却就坐在终端前。
// stop 为 true 表示不要升级，code 是退出码。
func guardUpgradeIdentity(env Env, s sysOps, o upgradeOptions) (code int, stop bool) {
	// Web 一键升级（--from）、自动回滚升级与暂存清理不是使用者在场的手动升级：照旧，不在这里拦。
	if o.from != "" || o.autoRollback || o.removeSource {
		return 0, false
	}
	risk, found := s.upgradeIdentityRisk(o)
	if !found {
		return 0, false
	}
	text := risk.text(env)
	if o.yes {
		env.errorf("%s  已按 --yes 继续升级。\n", text)
		return 0, false
	}
	a, ok := openAsker(env)
	if !ok {
		env.errorf("%s  没有终端可以确认：为避免换掉在线的身份，这次没有升级。核对之后加 --yes 重新执行。\n", text)
		return 1, true
	}
	defer a.Close()
	a.say("%s", text)
	if yes, answered := a.yesNo("核对过了，继续升级吗？", false); !answered || !yes {
		a.say("已取消升级（什么都没有改动）。\n")
		return 1, true
	}
	return 0, false
}
