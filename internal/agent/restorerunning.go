package agent

import (
	"errors"
	"os"
)

// RestoreRunningBinary 把备份 src 放回 dst，dst 此刻可能正被本进程运行（TxnRecovery.Restore 在 Windows 上用它）。
//
// Windows 上正在运行的可执行文件不能被覆盖或删除，但可以改名：先把 dst 改名挪开（.old，下一次升级或卸载时清理），
// 再把备份放到 dst；放不进去就把原来的文件换回去，保证 dst 始终是一个完整的程序。dst 不存在时直接放入。
func RestoreRunningBinary(src, dst string) error {
	if _, err := os.Lstat(dst); errors.Is(err, os.ErrNotExist) {
		return InstallBinary(src, dst)
	}
	aside := dst + ".old"
	_ = os.Remove(aside) // 上一次遗留的、已经没在运行的
	if err := RenameReplace(dst, aside); err != nil {
		return err
	}
	if err := InstallBinary(src, dst); err != nil {
		_ = RenameReplace(aside, dst)
		return err
	}
	return nil
}
