package embedding

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/secure"
)

const canary = "sk-CANARY-0123456789abcdefXYZ"

func TestVaultSealOpenRoundTripAndLazyKeyFile(t *testing.T) {
	dir := t.TempDir()
	v := NewVault(dir)
	keyPath := filepath.Join(dir, "master.key")

	// K2：Open 永远不创建主密钥文件。
	if _, err := v.Open("v1:whatever", "example.com:443"); !errors.Is(err, ErrNoMasterKey) {
		t.Fatalf("没有主密钥文件时 Open 应返回 ErrNoMasterKey: %v", err)
	}
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("Open 不得创建主密钥文件: %v", err)
	}

	sealed, err := v.Seal(canary, "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, canary) || strings.Contains(sealed, "CANARY") {
		t.Fatalf("密文里不得含明文: %s", sealed)
	}
	if !strings.HasPrefix(sealed, "v1:") {
		t.Fatalf("密文应带版本前缀: %s", sealed)
	}

	fi, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("Seal 应创建主密钥文件: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("主密钥文件权限应为 0600，实际 %v", fi.Mode().Perm())
	}
	raw, _ := os.ReadFile(keyPath)
	if k := strings.TrimSpace(string(raw)); !validMasterKey(k) {
		t.Fatalf("主密钥文件应是 64 位十六进制: %q", k)
	}

	got, err := v.Open(sealed, "example.com:443")
	if err != nil || got != canary {
		t.Fatalf("往返失败: %q %v", got, err)
	}

	// 再次 Seal 复用同一把主密钥（文件内容不变），同一明文两次密文不同（随机 nonce）。
	sealed2, err := v.Seal(canary, "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	if sealed2 == sealed {
		t.Fatalf("同一明文的两次密文不应相同")
	}
	raw2, _ := os.ReadFile(keyPath)
	if !bytes.Equal(raw, raw2) {
		t.Fatalf("主密钥文件不应被改写")
	}
	if got, err := NewVault(dir).Open(sealed2, "example.com:443"); err != nil || got != canary {
		t.Fatalf("另一个 Vault 实例（模拟重启）也应能解开: %q %v", got, err)
	}
}

func TestVaultRejectsWrongHostTamperAndForeignMasterKey(t *testing.T) {
	dir := t.TempDir()
	v := NewVault(dir)
	sealed, err := v.Seal(canary, "a.example.com:443")
	if err != nil {
		t.Fatal(err)
	}

	// S3：换主机（含只换端口）都打不开。
	for _, host := range []string{"b.example.com:443", "a.example.com:444", "A.example.com:443", ""} {
		if _, err := v.Open(sealed, host); !errors.Is(err, secure.ErrSealOpen) {
			t.Fatalf("主机 %q 不一致应打不开: %v", host, err)
		}
	}

	// K3：篡改密文。
	tampered := sealed[:len(sealed)-2] + "AA"
	if tampered == sealed {
		tampered = sealed[:len(sealed)-2] + "BB"
	}
	if _, err := v.Open(tampered, "a.example.com:443"); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("被篡改的密文应打不开: %v", err)
	}
	for _, junk := range []string{"", "v1:", "v1:!!!", "v2:abcd", "plain-text-key"} {
		if _, err := v.Open(junk, "a.example.com:443"); !errors.Is(err, secure.ErrSealOpen) {
			t.Fatalf("垃圾输入 %q 应打不开: %v", junk, err)
		}
	}

	// K3：换一把主密钥（模拟数据库被搬到别的机器）。
	other := t.TempDir()
	if _, err := NewVault(other).Seal("another-key-1234567890", "a.example.com:443"); err != nil {
		t.Fatal(err)
	}
	foreign, _ := os.ReadFile(filepath.Join(other, "master.key"))
	if err := os.WriteFile(filepath.Join(dir, "master.key"), foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Open(sealed, "a.example.com:443"); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("换了主密钥应打不开: %v", err)
	}
}

// K1：内容无效的主密钥文件绝不覆盖——覆盖会让库里已有的密文永久解不开。
func TestVaultNeverOverwritesInvalidMasterKey(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")
	for _, content := range []string{"garbage", "", strings.Repeat("z", 64), strings.Repeat("a", 63), strings.Repeat("a", 65)} {
		if err := os.WriteFile(keyPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		v := NewVault(dir)
		if _, err := v.Seal(canary, "example.com:443"); !errors.Is(err, ErrBadMasterKey) {
			t.Fatalf("内容 %q：Seal 应返回 ErrBadMasterKey: %v", content, err)
		}
		if _, err := v.Open("v1:abc", "example.com:443"); !errors.Is(err, ErrBadMasterKey) {
			t.Fatalf("内容 %q：Open 应返回 ErrBadMasterKey: %v", content, err)
		}
		after, _ := os.ReadFile(keyPath)
		if string(after) != content {
			t.Fatalf("无效的主密钥文件不得被覆盖: %q → %q", content, after)
		}
	}
}

func TestVaultTightensLoosePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的权限模型不同")
	}
	dir := t.TempDir()
	v := NewVault(dir)
	sealed, err := v.Seal(canary, "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "master.key")
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	if got, err := v.Open(sealed, "example.com:443"); err != nil || got != canary {
		t.Fatalf("权限过宽不应影响使用: %q %v", got, err)
	}
	fi, _ := os.Stat(keyPath)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("权限应被收紧到 0600，实际 %v", fi.Mode().Perm())
	}
	if !strings.Contains(logs.String(), "已收紧") {
		t.Fatalf("收紧时应记一行日志: %q", logs.String())
	}
	raw, _ := os.ReadFile(keyPath)
	if strings.Contains(logs.String(), strings.TrimSpace(string(raw))) {
		t.Fatalf("日志里不得含主密钥")
	}
}

func TestVaultUnavailableWithoutDataDir(t *testing.T) {
	for _, v := range []*Vault{NewVault(""), NewVault("   "), nil} {
		if v.Available() {
			t.Fatalf("没有数据目录时不应可用")
		}
	}
	v := NewVault("")
	if _, err := v.Seal(canary, "example.com:443"); !errors.Is(err, ErrVaultUnavailable) {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := v.Open("v1:abc", "example.com:443"); !errors.Is(err, ErrVaultUnavailable) {
		t.Fatalf("Open: %v", err)
	}
}

func TestVaultSealRejectsEmptyInputs(t *testing.T) {
	v := NewVault(t.TempDir())
	if _, err := v.Seal("", "example.com:443"); err == nil {
		t.Fatalf("空密钥不应被密封")
	}
	if _, err := v.Seal(canary, ""); err == nil {
		t.Fatalf("空主机不应被密封")
	}
	if _, err := os.Stat(filepath.Join(v.path)); !os.IsNotExist(err) {
		t.Fatalf("参数无效时不应创建主密钥文件")
	}
}

// 两个进程 / 协程同时首次保存：O_EXCL 保证只有一把主密钥，所有密文都能被最终的那把解开。
func TestVaultConcurrentFirstSealUsesOneMasterKey(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	sealed := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// 每个协程一个 Vault 实例：不共享互斥锁，真正考验文件层面的 O_EXCL。
			s, err := NewVault(dir).Seal(canary, "example.com:443")
			if err != nil {
				t.Errorf("协程 %d: %v", i, err)
				return
			}
			sealed[i] = s
		}(i)
	}
	wg.Wait()
	v := NewVault(dir)
	for i, s := range sealed {
		if s == "" {
			continue
		}
		if got, err := v.Open(s, "example.com:443"); err != nil || got != canary {
			t.Fatalf("密文 #%d 应能被最终的主密钥解开: %q %v", i, got, err)
		}
	}
}

// 文件系统不支持硬链接时退回 O_EXCL 创建：结果与正常路径一致，且不留临时文件。
func TestVaultFallsBackWhenHardLinksUnsupported(t *testing.T) {
	linkFile = func(string, string) error { return errors.New("operation not supported") }
	t.Cleanup(func() { linkFile = os.Link })
	dir := t.TempDir()
	v := NewVault(dir)
	sealed, err := v.Seal(canary, "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := v.Open(sealed, "example.com:443"); err != nil || got != canary {
		t.Fatalf("退回路径也应能往返: %q %v", got, err)
	}
	fi, err := os.Stat(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("权限应为 0600: %v", fi.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "master.key" {
			t.Fatalf("不应留下临时文件: %s", e.Name())
		}
	}
}

// 别的进程抢先发布了主密钥：输的一方读到赢的一方那把，而不是覆盖或报错。
func TestVaultLosesPublishRaceAndUsesWinnersKey(t *testing.T) {
	dir := t.TempDir()
	winner := strings.Repeat("ab", 32)
	linkFile = func(_, dst string) error {
		if err := os.WriteFile(dst, []byte(winner+"\n"), 0o600); err != nil {
			t.Error(err)
		}
		return os.ErrExist
	}
	t.Cleanup(func() { linkFile = os.Link })
	v := NewVault(dir)
	sealed, err := v.Seal(canary, "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "master.key")); strings.TrimSpace(string(got)) != winner {
		t.Fatalf("不得覆盖赢家的主密钥: %q", got)
	}
	linkFile = os.Link
	if got, err := NewVault(dir).Open(sealed, "example.com:443"); err != nil || got != canary {
		t.Fatalf("应使用赢家的主密钥密封: %q %v", got, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "master.key" {
			t.Fatalf("不应留下临时文件: %s", e.Name())
		}
	}
}
