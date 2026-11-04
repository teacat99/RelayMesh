package terminal

import (
	"fmt"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/agentrev"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// Agent 版本的比较（「这台主机的 Agent 比服务端自带的旧」这类提醒）与 Agent 自己拒绝「升级到不比自己新的版本」用的是同一份判断，
// 实现放在协议包里（termproto/agentversion.go）；这里只保留服务端习惯的名字。

// versionRelation 描述主机当前的 Agent 版本相对服务端自带版本的关系。
type versionRelation = termproto.VersionRelation

const (
	// versionCurrent：一致，或主机的版本更新（例如服务端回退过）——都不需要提醒。
	versionCurrent = termproto.VersionCurrent
	// versionOlder：能确定主机的版本更旧。
	versionOlder = termproto.VersionOlder
	// versionDiffers：与服务端自带的版本不同，但无法比较新旧（短哈希之类）。
	versionDiffers = termproto.VersionDiffers
)

// relateAgentVersion 比较主机当前版本 cur 与服务端自带的版本 latest。任何一边为空都按「无需提醒」处理。
func relateAgentVersion(cur, latest string) versionRelation {
	return termproto.RelateAgentVersion(cur, latest)
}

// 升级提醒的种类（HostView.UpgradeKind）。
const (
	// older：能从版本号确定主机更旧（指纹存在时同时确认了 Agent 代码确实变了）。
	upgradeKindOlder = "older"
	// different：版本号不同但无法比较新旧，且至少有一边没有指纹（回退到比版本号）。
	upgradeKindDiffers = "different"
	// changed：两边都有指纹且不同——Agent 代码确实变了，但版本号无法比较新旧（例如同一天的两次构建）。
	upgradeKindChanged = "changed"
)

// upgradeVerdict 是「这台主机该不该升级」的判断结果。
type upgradeVerdict struct {
	// Available 为 true 时有可升级的新版本；Kind 是 upgradeKind* 之一。
	Available bool
	Kind      string
	// SameCode 为 true 表示两边都有指纹且一致、但版本号不同：这只是构建号不同，Agent 代码完全一致，不需要升级。
	SameCode bool
	// ConfirmedByLevel 为 true 表示两边的指纹不同，但「升级级别」登记表确认：这段差异里没有一行对这台主机的系统要升级——
	// 代码有差异，已确认无需升级（注释、测试辅助、别的系统的改动，见 internal/agentrev）。
	ConfirmedByLevel bool
	// Notes 是登记表里这段差异的说明（新的在前，条数有上限）：Available 时是「升级后得到」（对这个系统要升级的改动），
	// ConfirmedByLevel 时是「已确认无需升级」的那几行。登记表没有给出判断（指纹没登记）时为空。
	Notes []string
}

// judgeUpgrade 判断主机（curVer / curRev 是它自报的版本与代码指纹，goos 是它的系统）相对服务端自带的这批 Agent
// （latestVer / latestRev）要不要升级。hist 是「升级级别」登记表，nil 表示不用。
//
// 版本号跟着整个仓库的构建走：服务端每热更一次就变，Agent 依赖的代码没变也会变。所以两边都有指纹时只比指纹——
//   - 指纹一致：不提醒（版本号不同时标 SameCode，界面据此说明「代码一致」）；
//   - 指纹不同：Agent 代码确实变了。版本号能确定主机更旧 → older；无法比较新旧 → changed；
//     版本号一致或主机更新（服务端回退过、同版本号的本地构建）→ 不提醒，不拿服务端较旧的一批去「升级」主机。
//
// 指纹只回答「代码变没变」，回答不了「这一变对这台主机有没有必要升」（#301）：两边的指纹都登记在 hist 里时，再按登记表看这段差异——
//   - 表里这段差异对 goos 这个系统一行要升级的都没有 → 不提醒，标 ConfirmedByLevel（代码有差异、已确认无需升级）；
//   - 主机在表里排在服务端自带的这一批之后（服务端回退过）→ 不提醒；
//   - 否则照上面的规则提醒，并带上「升级后得到」的说明。
//
// 任何一边没有指纹（旧版本 Agent、没有 REV 文件的部署、非发布构建），或指纹没登记在表里时，不使用登记表：
// 没有指纹回退到只比版本号，有指纹但没登记就是上面只比指纹的规则，与引入登记表之前的行为一致。
func judgeUpgrade(hist *agentrev.History, goos, curVer, curRev, latestVer, latestRev string) upgradeVerdict {
	rel := relateAgentVersion(curVer, latestVer)
	if same, known := termproto.CompareAgentRev(curRev, latestRev); known {
		if same {
			return upgradeVerdict{SameCode: curVer != "" && latestVer != "" && curVer != latestVer}
		}
		span, tabled := hist.Between(goos, curRev, latestRev)
		if tabled {
			switch {
			case !span.Forward:
				return upgradeVerdict{}
			case !span.NeedsUpgrade():
				return upgradeVerdict{ConfirmedByLevel: true, Notes: upgradeNotes(span.Skipped)}
			}
		}
		var v upgradeVerdict
		switch rel {
		case versionOlder:
			v = upgradeVerdict{Available: true, Kind: upgradeKindOlder}
		case versionDiffers:
			v = upgradeVerdict{Available: true, Kind: upgradeKindChanged}
		default:
			return upgradeVerdict{}
		}
		if tabled {
			v.Notes = upgradeNotes(span.Gains)
		}
		return v
	}
	switch rel {
	case versionOlder:
		return upgradeVerdict{Available: true, Kind: upgradeKindOlder}
	case versionDiffers:
		return upgradeVerdict{Available: true, Kind: upgradeKindDiffers}
	}
	return upgradeVerdict{}
}

// maxUpgradeNotes 是主机视图里最多带几条升级说明（新的在前）；更早的折成一句「另有 N 项」。
const maxUpgradeNotes = 8

// upgradeNotes 把登记表的几行（旧的在前）变成给界面看的说明：新的在前，最多 maxUpgradeNotes 条。
func upgradeNotes(es []agentrev.Entry) []string {
	if len(es) == 0 {
		return nil
	}
	out := make([]string, 0, maxUpgradeNotes+1)
	for i := len(es) - 1; i >= 0 && len(out) < maxUpgradeNotes; i-- {
		out = append(out, es[i].Note)
	}
	if more := len(es) - maxUpgradeNotes; more > 0 {
		out = append(out, fmt.Sprintf("另有 %d 项更早的改动", more))
	}
	return out
}

// notesSummary 把升级说明拼成一句话（最多 max 条，其余写「等 N 项」），前面接 prefix；没有说明时返回空串。
func notesSummary(prefix string, notes []string, max int) string {
	if len(notes) == 0 || max <= 0 {
		return ""
	}
	shown := notes
	if len(shown) > max {
		shown = shown[:max]
	}
	s := prefix + strings.Join(shown, "；")
	if rest := len(notes) - len(shown); rest > 0 {
		s += fmt.Sprintf("等 %d 项", len(notes))
	}
	return s
}

// agentGOOS 是这个 Agent 的系统（登记表按系统分别计级）：优先用握手里的平台名（「linux-amd64」，精确），
// 没有就从系统描述推（旧版本 Agent 只报描述）；都认不出来返回空串，登记表据此按最保守的算。
func agentGOOS(m termproto.Meta) string {
	if g := agentrev.GOOSFromPlatform(m.Plat); g != "" {
		return g
	}
	return agentrev.GOOSFromDescription(m.OS)
}

// hostGOOS 是主机视图对应的系统：在线的 Agent 用它这次握手的信息；离线主机只剩主机记录里的系统描述。
func (h *Hub) hostGOOS(code, osDesc string) string {
	if a := h.onlineAgent(code); a != nil {
		if g := agentGOOS(a.meta); g != "" {
			return g
		}
	}
	return agentrev.GOOSFromDescription(osDesc)
}
