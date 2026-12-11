package agent

import (
	"errors"
	"os"
	"path/filepath"
)

// 卸载时清理数据目录里的内容（#343 F6 / F8）。
//
// 清理靠「已知名字」的名单：不扫描目录，也不碰名单之外的任何文件——用户可能把 --data-dir 指到自己的目录，
// 里面有我们没创建过的东西。往数据目录里新增文件或子目录时必须加进这里的名单（或 guiwake / holder 各自的名单），
// cli 包里的 TestPurgeListsCoverEveryDataDirName 会盯着源码里出现的名字，漏了会红。
//
// 两档，对应两种卸载：
//   - 升级机制的产物（RemoveUpgradeArtifacts）：升级目录与升级器日志。它们属于程序本身，程序被卸载就没有用了，
//     每次卸载都清，不论带不带 --purge（程序旁边的上一版备份 <程序>.prev 由各平台的卸载流程删）；
//   - 其余已知内容（PurgeFiles，以及 cli 里按目录删的 runs / records / ssh-gateway）：只有 --purge 才清，
//     因为默认的卸载承诺保留身份与设置，重装后机器码不变。
//
// 每个函数都返回 (删掉的路径, 想删却没删掉的路径)：后者要如实告诉使用者，不能悄悄吞掉。

// UpdaterLogName 是升级器的日志文件名（在数据目录里）；没有控制台的升级器把输出都写进它，写满会轮转成 .1。
const UpdaterLogName = "updater.log"

// rotatedSuffix 是日志写满后旧文件被改成的名字后缀（见 cli 的轮转文件）。
const rotatedSuffix = ".1"

// RemoveUpgradeArtifacts 删除升级机制留在数据目录里的产物：升级目录整个（下载暂存的新版本、事务日志、上线标记、作业单、
// 认领、上报队列、自动升级的检查结果与尝试记录……）与升级器日志（含一份轮转）。
// 没有数据目录（空串）时什么都不做。符号链接只删链接本身，不会顺着删到别处。
func RemoveUpgradeArtifacts(dataDir string) (removed, left []string) {
	if dataDir == "" {
		return nil, nil
	}
	collect := func(p string, ok bool, err error) {
		switch {
		case err != nil:
			left = append(left, p)
		case ok:
			removed = append(removed, p)
		}
	}
	dir := UpgradeDir(dataDir)
	ok, err := RemoveKnownDir(dir)
	collect(dir, ok, err)
	// 路径直接写成 Join(dataDir, 常量)：cli 里盯名单的测试靠它认出这里删的是哪个名字。
	for _, p := range []string{
		filepath.Join(dataDir, UpdaterLogName),
		filepath.Join(dataDir, UpdaterLogName+rotatedSuffix),
	} {
		ok, err := RemoveKnownFile(p)
		collect(p, ok, err)
	}
	return removed, left
}

// PurgeFiles 删除 Agent 本体在数据目录里创建的其余已知单个文件：「允许从 Web 升级」的同意标记、自动升级的设置、
// 守护进程续期的设置与状态、设备日志读取的开关与最近一次读取的记录。身份文件、守护进程的状态目录与各个按目录存放的内容另有处理。
// 没有数据目录（空串）时什么都不做。
func PurgeFiles(dataDir string) (removed, left []string) {
	if dataDir == "" {
		return nil, nil
	}
	for _, p := range []string{
		WebUpgradeFlagPath(dataDir),
		AutoUpgradePath(dataDir),
		HolderRenewPath(dataDir),
		HolderRenewStatePath(dataDir),
		DeviceLogSharePath(dataDir),
		DeviceLogLastPath(dataDir),
	} {
		ok, err := RemoveKnownFile(p)
		switch {
		case err != nil:
			left = append(left, p)
		case ok:
			removed = append(removed, p)
		}
	}
	return removed, left
}

// RemoveKnownFile 删除一个「已知名字」的文件：删掉了返回 (true, nil)，本来就没有返回 (false, nil)，删不掉返回错误。
func RemoveKnownFile(path string) (bool, error) {
	err := os.Remove(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	}
	return false, err
}

// RemoveKnownDir 删除一个「已知名字」的子目录（连同里面的全部内容）。符号链接只删链接本身；
// 同名的普通文件不是我们创建的，不动。删掉了返回 (true, nil)，本来就没有或不是目录返回 (false, nil)，删不干净返回错误。
func RemoveKnownDir(path string) (bool, error) {
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	switch {
	case st.Mode()&os.ModeSymlink != 0:
		if err := os.Remove(path); err != nil {
			return false, err
		}
		return true, nil
	case st.IsDir():
		if err := os.RemoveAll(path); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}
