package embedding

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/secure"
)

// 用途名是写进每份密文 AAD 与 HKDF 的持久化约定：改名等于让库里已有的密文永久解不开，所以在这里钉死字面值。
func TestVaultPurposeNamesArePersistedContracts(t *testing.T) {
	if PurposeEmbeddingKey != "embedding-api-key" {
		t.Fatalf("嵌入 Key 的用途名改了会让已保存的密钥解不开: %q", PurposeEmbeddingKey)
	}
	if PurposeSDKKey != "sdk-cursor-api-key" {
		t.Fatalf("SDK Key 的用途名改了会让已保存的密钥解不开: %q", PurposeSDKKey)
	}
}

// 同一把主密钥、同一个绑定对象，不同用途的密文互相解不开——两层各自独立挡住：子密钥（HKDF 的 info）与 AAD 里的用途名。
func TestVaultPurposesAreIsolated(t *testing.T) {
	dir := t.TempDir()
	v := NewVault(dir)
	const bound = "cursor-sdk"

	sdk, err := v.SealFor(PurposeSDKKey, canary, bound)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sdk, "CANARY") {
		t.Fatalf("密文里不得含明文: %s", sdk)
	}
	if got, err := v.OpenFor(PurposeSDKKey, sdk, bound); err != nil || got != canary {
		t.Fatalf("同用途应能往返: %q %v", got, err)
	}
	if _, err := v.OpenFor(PurposeEmbeddingKey, sdk, bound); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("SDK 用途的密文不该被嵌入用途解开: %v", err)
	}
	if _, err := v.Open(sdk, bound); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("SDK 用途的密文不该被 Open（嵌入）解开: %v", err)
	}
	if _, err := v.OpenFor(PurposeSDKKey, sdk, "other"); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("绑定对象不一致应打不开: %v", err)
	}

	emb, err := v.Seal(canary, bound)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.OpenFor(PurposeSDKKey, emb, bound); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("嵌入用途的密文不该被 SDK 用途解开: %v", err)
	}

	// 单层隔离：手工拼出「子密钥对、AAD 错」与「子密钥错、AAD 对」的密文，任何一层不对都得打不开。
	raw, err := os.ReadFile(filepath.Join(dir, masterKeyFileName))
	if err != nil {
		t.Fatal(err)
	}
	master := strings.TrimSpace(string(raw))
	seal := func(subkeyPurpose, aadPurpose string) string {
		t.Helper()
		sealer, err := secure.NewSealer(master, subkeyPurpose)
		if err != nil {
			t.Fatal(err)
		}
		out, err := sealer.Seal([]byte(canary), aadFor(aadPurpose, bound))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got, err := v.OpenFor(PurposeSDKKey, seal(PurposeSDKKey, PurposeSDKKey), bound); err != nil || got != canary {
		t.Fatalf("手工拼出的合法密文应能解开（否则下面两条没有意义）: %q %v", got, err)
	}
	if _, err := v.OpenFor(PurposeSDKKey, seal(PurposeSDKKey, PurposeEmbeddingKey), bound); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("AAD 里的用途不对应打不开（子密钥对）: %v", err)
	}
	if _, err := v.OpenFor(PurposeSDKKey, seal(PurposeEmbeddingKey, PurposeSDKKey), bound); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("子密钥的用途不对应打不开（AAD 对）: %v", err)
	}
}

// 没登记的用途一律拒绝，且拒绝发生在碰主密钥文件之前（不会因为一次拼错的调用就生成密钥文件）。
func TestVaultRefusesUnregisteredPurposes(t *testing.T) {
	dir := t.TempDir()
	v := NewVault(dir)
	for _, purpose := range []string{"", "nope", "EMBEDDING-API-KEY", PurposeEmbeddingKey + "|x", PurposeSDKKey + " "} {
		if _, err := v.SealFor(purpose, canary, "cursor-sdk"); !errors.Is(err, ErrUnknownPurpose) {
			t.Errorf("SealFor(%q) 应拒绝: %v", purpose, err)
		}
		if _, err := v.OpenFor(purpose, "v1:whatever", "cursor-sdk"); !errors.Is(err, ErrUnknownPurpose) {
			t.Errorf("OpenFor(%q) 应拒绝: %v", purpose, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, masterKeyFileName)); !os.IsNotExist(err) {
		t.Fatalf("被拒绝的调用不该创建主密钥文件: %v", err)
	}
}

// 嵌入 Key 的密文格式一个字节没变：手工按旧写法（子密钥用途 + AAD「用途|主机」）拼出的密文，新代码照样解得开，反过来也一样。
func TestVaultEmbeddingCiphertextFormatIsUnchanged(t *testing.T) {
	dir := t.TempDir()
	master := strings.Repeat("ab", 32)
	if err := os.WriteFile(filepath.Join(dir, masterKeyFileName), []byte(master+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := NewVault(dir)
	const host = "example.com:443"

	old, err := secure.NewSealer(master, "embedding-api-key")
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := old.Seal([]byte(canary), "embedding-api-key|"+host)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := v.Open(legacy, host); err != nil || got != canary {
		t.Fatalf("旧写法的密文应能被 Open 解开: %q %v", got, err)
	}
	if got, err := v.OpenFor(PurposeEmbeddingKey, legacy, host); err != nil || got != canary {
		t.Fatalf("旧写法的密文应能被 OpenFor(嵌入) 解开: %q %v", got, err)
	}

	sealed, err := v.Seal(canary, host)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := old.Open(sealed, "embedding-api-key|"+host)
	if err != nil || string(plain) != canary {
		t.Fatalf("Seal 的输出应仍是旧格式: %q %v", plain, err)
	}
}
