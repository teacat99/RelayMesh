//go:build windows

package agent

import "os"

// ownedByCurrentUser 在 Windows 上恒为 true：临时运行输出目录建好时就设了私有 ACL（只有本人与管理员 / SYSTEM 能进），
// 别的用户的目录我们本来就读不到属主标记，会落在「不确定、跳过」的分支里；这里不再另查属主。
func ownedByCurrentUser(os.FileInfo) bool { return true }
