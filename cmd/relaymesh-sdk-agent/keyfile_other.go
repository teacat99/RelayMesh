//go:build !unix

package main

import "os"

// 非 unix 平台没有 O_NOFOLLOW 与 unix 权限位：只能退而求其次（文档写明 Windows 上请自己用 ACL 保护 Key 文件）。
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }

func ownedByCurrentUser(os.FileInfo) bool { return true }
