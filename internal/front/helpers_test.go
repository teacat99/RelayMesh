package front

import (
	"bufio"
	"io"
	"os"
)

func writeRaw(path, content string) error {
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func removeFile(path string) error { return os.Remove(path) }

// statFile 返回文件的权限位。
func statFile(path string) (os.FileMode, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Mode().Perm(), nil
}

func bufioReader(r io.Reader) *bufio.Reader { return bufio.NewReader(r) }

func dirOf(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return "."
}
