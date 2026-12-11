//go:build !windows

package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIdentityFilePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent")
	id, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(id.Path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("身份文件权限应为 0600，得到 %o", perm)
	}
	dst, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := dst.Mode().Perm(); perm != 0o700 {
		t.Fatalf("身份目录权限应为 0700，得到 %o", perm)
	}
}

func TestLoadIdentityTightensLoosePermissions(t *testing.T) {
	dir := t.TempDir()
	id, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(id.Path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(dir); err != nil {
		t.Fatalf("属主是自己时应自行收紧而不是失败: %v", err)
	}
	st, _ := os.Stat(id.Path)
	if perm := st.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("权限应被收紧，得到 %o", perm)
	}
}

func TestLoadIdentityRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	id, err := LoadOrCreateIdentity(t.TempDir()) // 「别人」持有的身份文件
	if err != nil {
		t.Fatal(err)
	}
	// 有人在身份目录里预先放了一个指向他自己文件的符号链接：必须拒绝跟随。
	link := filepath.Join(dir, identityFileName)
	if err := os.Symlink(id.Path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(dir); err == nil {
		t.Fatal("符号链接形式的身份文件应被拒绝")
	}
}

func TestLoadIdentityRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, identityFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(dir); err == nil {
		t.Fatal("目录不能当作身份文件")
	}
}

// 属主是别的用户的身份文件读不了：返回的错误带说明文字，并且 errors.Is 认 ErrIdentityNotOwned——
// status 之类的只读命令据此提示「用 sudo 再看」，而不是让人以为身份坏了。
func TestLoadIdentityOwnedByAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("要把文件的属主改成别人，需要 root")
	}
	dir := t.TempDir()
	id, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(id.Path, 12345, 12345); err != nil {
		t.Skipf("这个环境不允许改属主：%v", err)
	}
	_, err = LoadIdentity(dir)
	if !errors.Is(err, ErrIdentityNotOwned) {
		t.Fatalf("属主是别人应返回 ErrIdentityNotOwned，得到 %v", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "属主不是当前用户") || !strings.Contains(msg, "12345") {
		t.Errorf("错误文字应说明属主：%s", msg)
	}
	if errors.Is(err, ErrNoIdentity) {
		t.Error("不能把「读不了」当成「没有身份」")
	}
}
