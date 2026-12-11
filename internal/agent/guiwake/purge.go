package guiwake

import (
	"errors"
	"os"
	"path/filepath"
)

// PurgeFiles 删除 GUI 唤醒在数据目录里留下的全部已知文件：同意文件、状态文件、审计日志（含写满后轮转出的一份）。
// 供 `uninstall --purge` 用；返回 (删掉的路径, 想删却没删掉的路径)，没有数据目录（空串）时什么都不做。
// 往数据目录里新增 GUI 唤醒的文件时要加进这里。
func PurgeFiles(dataDir string) (removed, left []string) {
	if dataDir == "" {
		return nil, nil
	}
	for _, p := range []string{
		ConsentPath(dataDir),
		filepath.Join(dataDir, stateFileName),
		AuditPath(dataDir),
		AuditPath(dataDir) + ".1",
	} {
		switch err := os.Remove(p); {
		case err == nil:
			removed = append(removed, p)
		case !errors.Is(err, os.ErrNotExist):
			left = append(left, p)
		}
	}
	return removed, left
}
