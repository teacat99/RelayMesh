package agent

import (
	"fmt"
	"os"
	"time"
)

// Windows 上「原子改名」偶发失败的重试（#343 F2）。
//
// 在 Windows 上用户空间的改名（MoveFileEx 覆盖已有文件）要求目标与源此刻没有被别的程序以不允许共享的方式打开。
// 杀毒软件、搜索索引、备份代理恰恰喜欢在一个文件刚写完、刚改名的那几十毫秒里扫描它：这时改名会得到
// ERROR_ACCESS_DENIED / ERROR_SHARING_VIOLATION，过一会儿就好了。没有重试的话，升级会在换程序之前的某一步
// 「安全放弃」（旧版本没有被动，但这次升级白做了），或者让事务日志写不进去。用真实的 Windows 10 + 企业杀毒验证时见过这种偶发失败。
//
// 所以对「看起来是暂时占用」的错误做有限次退避重试；其它错误、其它操作系统一律不重试，原样返回——重试只是把一次
// 偶发的失败变成一次成功，不是用来掩盖真正的权限或路径问题。

const (
	// renameAttempts 是一次改名最多尝试的次数（含第一次）。
	renameAttempts = 10
	// renameFirstDelay 是第一次失败之后的等待；之后每次翻倍，最长 renameMaxDelay。
	renameFirstDelay = 50 * time.Millisecond
	renameMaxDelay   = 200 * time.Millisecond
)

// NewRenameReplace 构造一个遇到「暂时占用」类错误会退避重试的改名函数：
// rename 是真正执行改名的函数；transient 判断一个错误值不值得重试；sleep 是等待函数（测试里换成空函数记录时长）。
// 最多尝试 renameAttempts 次，等待从 50 毫秒起每次翻倍、最长 200 毫秒（总共不到 2 秒）；
// 仍然失败就返回最后一次的错误，并注明已经重试过（errors.Is / errors.As 仍然能认出原始错误）。
func NewRenameReplace(rename func(oldpath, newpath string) error, transient func(error) bool, sleep func(time.Duration)) func(oldpath, newpath string) error {
	return func(oldpath, newpath string) error {
		delay := renameFirstDelay
		var err error
		for attempt := 1; attempt <= renameAttempts; attempt++ {
			if err = rename(oldpath, newpath); err == nil {
				return nil
			}
			if !transient(err) {
				return err
			}
			if attempt == renameAttempts {
				break
			}
			sleep(delay)
			if delay *= 2; delay > renameMaxDelay {
				delay = renameMaxDelay
			}
		}
		return fmt.Errorf("%w（已重试 %d 次；文件可能被杀毒软件、索引服务或别的程序占用）", err, renameAttempts)
	}
}

// renameReplace 是生产用的改名：Windows 上对暂时占用重试，其它系统等同 os.Rename。包内的测试可以换掉它。
var renameReplace = NewRenameReplace(os.Rename, isTransientRenameError, time.Sleep)

// RenameReplace 把 oldpath 改名为 newpath（目标已存在时覆盖它）。Windows 上遇到「文件暂时被别的程序占着」会短暂退避重试，
// 其它错误与其它系统等同 os.Rename。持久化原语（InstallBinary、WriteFileAtomic）与升级路径上的换程序、还原程序都用它。
func RenameReplace(oldpath, newpath string) error { return renameReplace(oldpath, newpath) }

// isTransientWindowsErrno 判断一个 Windows 错误码是不是「文件暂时被占用」：
// ERROR_ACCESS_DENIED(5)、ERROR_SHARING_VIOLATION(32)、ERROR_LOCK_VIOLATION(33)、ERROR_USER_MAPPED_FILE(1224)。
// 放在不分平台的文件里，是为了让所有系统上的测试都能核对这张表；真正用它的只有 Windows（见 renameretry_windows.go）。
func isTransientWindowsErrno(code uintptr) bool {
	switch code {
	case 5, 32, 33, 1224:
		return true
	}
	return false
}
