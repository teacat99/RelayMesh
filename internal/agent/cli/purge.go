package cli

import (
	"path/filepath"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
	"github.com/teacat99/RelayMesh/v2/internal/agent/holder"
)

// `uninstall --purge` 对数据目录里「已知内容」的清理（#343 F6，用户 Q279 选 a：删到干净）。
//
// 身份文件（agent.RemoveIdentity）、守护进程的状态目录（holder.PurgeState）与已信任服务器记录仍由卸载流程各自删；
// 这里管的是其余 Agent 与会话守护进程创建的东西：同意标记与各项设置、GUI 唤醒的同意 / 状态 / 审计日志、
// 命令输出（runs/）、终端记录（records/，只存在本机，删了无法恢复）、SSH 网关的密钥与凭据（ssh-gateway/）。
// 按已知名字删，不扫目录、不碰名单之外的任何文件；名单的维护规则见 internal/agent/purge.go。
//
// 升级机制的产物（升级目录、升级器日志）不在这里：它们每次卸载都清，不论 --purge（agent.RemoveUpgradeArtifacts）。

// purgeFlagHelp 是 uninstall --purge 的帮助文字：如实写清楚删什么，终端记录删了无法恢复。
const purgeFlagHelp = "同时删除 Agent 在数据目录里创建的全部已知内容：身份文件（机器码将永久丢失）、已信任服务器记录、" +
	"各项设置与同意标记（含「允许从 Web 升级」）、GUI 唤醒的文件、SSH 网关的密钥与凭据、命令输出（runs/）、" +
	"终端记录（records/，只存在本机，删除后无法恢复）；只按已知名字删，数据目录里的其他文件不动"

// dataDirUndetermined 报告 dir 是不是「没有确定的数据目录」：空串，或文件系统的根。
// 对这两种目录一律不清理：空串会让 filepath.Join 拼出相对当前目录的路径，根目录又太大——宁可不清，也不拿它们去拼路径。
func dataDirUndetermined(dir string) bool {
	if dir == "" {
		return true
	}
	clean := filepath.Clean(dir)
	return filepath.Dir(clean) == clean
}

// purgeKnownData 删除数据目录里的全部已知内容，返回 (删掉的路径, 想删却没删掉的路径)。
// 数据目录没有确定（空串或文件系统根）时什么都不做。
func purgeKnownData(dataDir string) (removed, left []string) {
	if dataDirUndetermined(dataDir) {
		return nil, nil
	}
	r, l := agent.PurgeFiles(dataDir)
	removed, left = append(removed, r...), append(left, l...)
	r, l = guiwake.PurgeFiles(dataDir)
	removed, left = append(removed, r...), append(left, l...)
	for _, dir := range knownDataDirs(dataDir) {
		ok, err := agent.RemoveKnownDir(dir)
		switch {
		case err != nil:
			left = append(left, dir)
		case ok:
			removed = append(removed, dir)
		}
	}
	return removed, left
}

// knownDataDirs 是 Agent 与会话守护进程按目录存放的内容：命令输出、终端记录、SSH 网关的密钥与凭据。
func knownDataDirs(dataDir string) []string {
	return []string{holder.RunsDir(dataDir), holder.RecordDir(dataDir), holder.SSHCredDir(dataDir)}
}

// removeUpgradeArtifacts 是每次卸载都做的清理（不论 --purge）：升级目录与升级器日志，把结果记进 res。
func removeUpgradeArtifacts(res *uninstallResult, dataDir string) {
	if dataDirUndetermined(dataDir) {
		return
	}
	removed, left := agent.RemoveUpgradeArtifacts(dataDir)
	res.Removed = append(res.Removed, removed...)
	res.Leftovers = append(res.Leftovers, left...)
}

// purgeData 是 --purge 的数据目录清理，把结果记进 res。
func purgeData(res *uninstallResult, dataDir string) {
	removed, left := purgeKnownData(dataDir)
	res.Removed = append(res.Removed, removed...)
	res.Leftovers = append(res.Leftovers, left...)
}

// printLeftovers 把没能删掉的已知内容如实告诉使用者（卸载本身已经完成）。
func printLeftovers(env Env, res uninstallResult) {
	for _, p := range res.Leftovers {
		env.printf("⚠ 没能删除: %s（请手动删除）\n", p)
	}
}
