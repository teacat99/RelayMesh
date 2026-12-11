package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimver"
)

// Key 的来源（优先级依次降低）：--key-file / RELAYMESH_SDK_KEY_FILE；环境变量 CURSOR_API_KEY；默认文件
// ~/.config/relaymesh-sdk-agent/api-key。文件必须是 0600 的普通文件、属主是当前用户（符号链接、别人可读的一律拒绝）。
// Key 永远不进命令行、日志与输出：这里所有错误信息只写路径与原因，不写内容。

const (
	maxKeyBytes    = sdkshimver.MaxKeyBytes
	defaultKeyRel  = ".config/relaymesh-sdk-agent/api-key"
	envKeyVariable = "CURSOR_API_KEY"
)

func defaultKeyPath(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, filepath.FromSlash(defaultKeyRel))
}

// resolveKey 按优先级找 Key；全都没有返回带指引的 ErrNoKey。
func resolveKey(keyFile string, getenv func(string) string, home string) (string, error) {
	if keyFile != "" {
		return readKeyFile(keyFile)
	}
	if v := strings.TrimSpace(getenv(envKeyVariable)); v != "" {
		if err := checkKeyShape(v); err != nil {
			return "", fmt.Errorf("%w：环境变量 %s 的值%v", sdkbridge.ErrNoKey, envKeyVariable, err)
		}
		return v, nil
	}
	def := defaultKeyPath(home)
	if def != "" {
		if _, err := os.Lstat(def); err == nil {
			return readKeyFile(def)
		}
	}
	hint := "用 --key-file / RELAYMESH_SDK_KEY_FILE 指定一个权限为 0600 的文件，或设置 " + envKeyVariable
	if def != "" {
		hint += "，或把 Key 存到 " + def
	}
	return "", fmt.Errorf("%w：%s", sdkbridge.ErrNoKey, hint)
}

// checkKeyShape 排除明显不是一把 Key 的内容（空白、控制字符、过长）；错误文字不含内容。
// 规则与 Hub 保存 Key 时用的是同一份（internal/sdkshimver）：Hub 肯存的，这里一定肯收。
func checkKeyShape(k string) error { return sdkshimver.CheckKeyShape(k) }

// readKeyFile 读 Key 文件。用 O_NOFOLLOW 打开后再对已打开的描述符做检查，免得检查与读取之间被换成符号链接。
func readKeyFile(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("%w：路径 %q 不合法", sdkbridge.ErrKeyFile, path)
	}
	f, err := openNoFollow(abs)
	if err != nil {
		return "", fmt.Errorf("%w：%s 打不开（%s；符号链接也不被接受）", sdkbridge.ErrKeyFile, abs, errKind(err))
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("%w：%s 读不了（%s）", sdkbridge.ErrKeyFile, abs, errKind(err))
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%w：%s 不是普通文件", sdkbridge.ErrKeyFile, abs)
	}
	if runtime.GOOS != "windows" {
		if perm := fi.Mode().Perm(); perm&0o077 != 0 {
			return "", fmt.Errorf("%w：%s 的权限是 %04o，别的用户也能读；先 chmod 600", sdkbridge.ErrKeyFile, abs, perm)
		}
		if !ownedByCurrentUser(fi) {
			return "", fmt.Errorf("%w：%s 的属主不是当前用户", sdkbridge.ErrKeyFile, abs)
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, maxKeyBytes+1))
	if err != nil {
		return "", fmt.Errorf("%w：%s 读取失败（%s）", sdkbridge.ErrKeyFile, abs, errKind(err))
	}
	key := strings.TrimSpace(string(b))
	if key == "" {
		return "", fmt.Errorf("%w：%s 是空的", sdkbridge.ErrKeyFile, abs)
	}
	if err := checkKeyShape(key); err != nil {
		return "", fmt.Errorf("%w：%s 的内容%v", sdkbridge.ErrKeyFile, abs, err)
	}
	return key, nil
}

// errKind 只给出错误的种类（不含路径与内容）。
func errKind(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
