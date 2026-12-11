package sdkbridge

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrNoScratch 表示没有可用的私有临时目录名额。
var ErrNoScratch = errors.New("sdkbridge: 没有可用的私有临时目录")

// wipeDir 删掉目录及其全部内容；不存在不算错。遗留里若有被去掉写权限的子目录（模型跑的命令可能留下只读目录），
// 先补上权限再删。
func wipeDir(p string) error {
	err := os.RemoveAll(p)
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(p, func(path string, d os.DirEntry, werr error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(p)
}
