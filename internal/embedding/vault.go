package embedding

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/teacat99/RelayMesh/v2/internal/secure"
)

// 密钥保管。
//
// 用户在 Web 里粘贴的 API Key 要「落库」，但拿到数据库文件（备份、回滚点、磁盘镜像）的人不该直接读出它。做法：
//   - 主密钥是数据目录里自动生成的文件 master.key（32 字节随机数的 hex，权限 0600），与数据库分开——数据库的备份里只有密文；
//   - 用 internal/secure 的 Sealer（HKDF 派生子密钥 + AES-256-GCM + 随机 nonce）密封；
//   - 密文的 AAD 绑定「密钥所属服务的主机:端口」：换了主机，旧密文打不开（防止有人把服务地址改成自己的再点测试把密钥骗走）。

const (
	masterKeyFileName = "master.key"
	masterKeyHexLen   = 64
)

// 密封用途：同一把主密钥按用途派生互不相通的子密钥（HKDF 的 info），用途名也写进每份密文的 AAD——
// 一种用途的密文，拿另一种用途去解永远失败，不会因为有人把库里的密文挪了位置就被解开。
// 新增用途要在这里登记（SealFor / OpenFor 只认登记过的），并配一条与其他用途的隔离测试。
const (
	// PurposeEmbeddingKey 是语义检索所用嵌入服务的 API Key（Seal / Open 用的就是它，密文格式一个字节没变）。
	PurposeEmbeddingKey = "embedding-api-key"
	// PurposeSDKKey 是 Hub 保管的 Cursor API Key（#384 二期：由一次性票据兑换后交给主机上的垫片，只放内存）。
	PurposeSDKKey = "sdk-cursor-api-key"
)

var (
	// ErrVaultUnavailable 表示当前运行方式没有持久的数据目录（例如内存数据库），无法安放主密钥文件。
	ErrVaultUnavailable = errors.New("当前运行方式没有持久数据目录，无法保存密钥")
	// ErrNoMasterKey 表示主密钥文件不存在：只有 Seal（用户保存密钥）才会创建它，Open 永远不会。
	ErrNoMasterKey = errors.New("主密钥文件不存在")
	// ErrBadMasterKey 表示主密钥文件存在但内容无效。绝不覆盖它：覆盖会让库里已有的密文永久解不开。
	ErrBadMasterKey = errors.New("主密钥文件内容无效")
)

// Vault 管理主密钥文件并密封 / 解封 API Key。零值不可用，用 NewVault 创建；可并发使用。
type Vault struct {
	path string
	mu   sync.Mutex
}

// NewVault 创建保管库；dir 是主密钥文件所在目录（通常是数据库所在目录），空串表示不可用。
func NewVault(dir string) *Vault {
	v := &Vault{}
	if strings.TrimSpace(dir) != "" {
		v.path = filepath.Join(dir, masterKeyFileName)
	}
	return v
}

// Available 报告是否有可用的数据目录。
func (v *Vault) Available() bool { return v != nil && v.path != "" }

// ErrUnknownPurpose 表示 SealFor / OpenFor 收到了没有登记的用途（见上面的 Purpose 常量）：这是代码错误，不是用户输入问题。
var ErrUnknownPurpose = errors.New("未知的密封用途")

// registeredPurposes 是 SealFor / OpenFor 认可的用途；传进来的用途名不在这里，一律拒绝，
// 免得拼写错误或外部输入悄悄派生出一把无人审视过的子密钥。
var registeredPurposes = map[string]bool{
	PurposeEmbeddingKey: true,
	PurposeSDKKey:       true,
}

// aadFor 是密文的附加认证数据：用途名 + 绑定对象。嵌入 Key 的用途名与最初的写法一致，旧密文照常能解。
func aadFor(purpose, bound string) string { return purpose + "|" + bound }

// Seal 把嵌入服务的 API Key 密封，绑定到 boundHost（SealFor 的嵌入用途特例，行为与密文格式都没变）。
func (v *Vault) Seal(plain, boundHost string) (string, error) {
	return v.SealFor(PurposeEmbeddingKey, plain, boundHost)
}

// Open 解开 Seal 的输出（OpenFor 的嵌入用途特例）。
func (v *Vault) Open(sealed, boundHost string) (string, error) {
	return v.OpenFor(PurposeEmbeddingKey, sealed, boundHost)
}

// SealFor 把密钥按用途密封，绑定到 bound。主密钥文件不存在时在这里创建（0600，O_EXCL）。
// 用途必须是登记过的（ErrUnknownPurpose）；不同用途互相解不开。
func (v *Vault) SealFor(purpose, plain, bound string) (string, error) {
	if !registeredPurposes[purpose] {
		return "", ErrUnknownPurpose
	}
	if !v.Available() {
		return "", ErrVaultUnavailable
	}
	if plain == "" || bound == "" {
		return "", errors.New("密封需要非空的密钥与绑定对象")
	}
	master, err := v.masterKey(true)
	if err != nil {
		return "", err
	}
	sealer, err := secure.NewSealer(master, purpose)
	if err != nil {
		return "", err
	}
	return sealer.Seal([]byte(plain), aadFor(purpose, bound))
}

// OpenFor 解开 SealFor 的输出。主密钥文件不存在返回 ErrNoMasterKey（不会创建）；密文被篡改、主密钥不对、
// 用途不一致、绑定对象不一致都返回 secure.ErrSealOpen（故意不区分原因）。
func (v *Vault) OpenFor(purpose, sealed, bound string) (string, error) {
	if !registeredPurposes[purpose] {
		return "", ErrUnknownPurpose
	}
	if !v.Available() {
		return "", ErrVaultUnavailable
	}
	master, err := v.masterKey(false)
	if err != nil {
		return "", err
	}
	sealer, err := secure.NewSealer(master, purpose)
	if err != nil {
		return "", err
	}
	plain, err := sealer.Open(sealed, aadFor(purpose, bound))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// masterKey 读取主密钥；create 为 true 且文件不存在时生成。每次都读文件（只有几十字节，调用也很少），
// 这样外部替换 / 删除文件的效果立刻可见，不会出现「内存里还有旧密钥」的不一致。
func (v *Vault) masterKey(create bool) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.masterKeyLocked(create)
}

func (v *Vault) masterKeyLocked(create bool) (string, error) {
	data, err := os.ReadFile(v.path)
	if err == nil {
		k := strings.TrimSpace(string(data))
		if !validMasterKey(k) {
			return "", fmt.Errorf("%w：%s 不是 %d 位十六进制，为避免已保存的密钥永久解不开，没有重新生成；请检查或删除该文件后重新粘贴密钥",
				ErrBadMasterKey, masterKeyFileName, masterKeyHexLen)
		}
		tightenPerms(v.path)
		return k, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("读取主密钥文件失败: %w", err)
	}
	if !create {
		return "", ErrNoMasterKey
	}
	if err := os.MkdirAll(filepath.Dir(v.path), 0o700); err != nil {
		return "", fmt.Errorf("创建数据目录失败: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	k := hex.EncodeToString(raw)
	return v.publishMasterKey(k)
}

// publishMasterKey 把新主密钥以「要么完整出现、要么不出现」的方式放到目标路径：
// 先写好一个 0600 的临时文件，再用硬链接发布（目标已存在则失败）——两个进程同时首次保存时，
// 输的一方读到赢的一方那把密钥，任何时刻都看不到写了一半的文件。
// 文件系统不支持硬链接时退回 O_EXCL 直接创建。
func (v *Vault) publishMasterKey(k string) (string, error) {
	tmp, err := os.CreateTemp(filepath.Dir(v.path), ".master.key.*")
	if err != nil {
		return "", fmt.Errorf("创建主密钥文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		return "", fmt.Errorf("设置主密钥文件权限失败: %w", err)
	}
	if _, err := tmp.WriteString(k + "\n"); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("写入主密钥文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("写入主密钥文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("写入主密钥文件失败: %w", err)
	}
	switch err := linkFile(tmpPath, v.path); {
	case err == nil:
		return k, nil
	case errors.Is(err, os.ErrExist):
		return v.masterKeyLocked(false)
	}
	// 不支持硬链接：退回 O_EXCL（极小的「读到空文件」窗口只会让输的一方报 ErrBadMasterKey，不会损坏任何数据）。
	f, err := os.OpenFile(v.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return v.masterKeyLocked(false)
		}
		return "", fmt.Errorf("创建主密钥文件失败: %w", err)
	}
	if _, err := f.WriteString(k + "\n"); err == nil {
		err = f.Sync()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			return k, nil
		}
	} else {
		_ = f.Close()
	}
	_ = os.Remove(v.path)
	return "", fmt.Errorf("写入主密钥文件失败")
}

// linkFile 是硬链接系统调用；做成变量只为让测试能模拟「文件系统不支持硬链接」与「别的进程抢先发布」。
var linkFile = os.Link

func validMasterKey(k string) bool {
	if len(k) != masterKeyHexLen {
		return false
	}
	_, err := hex.DecodeString(k)
	return err == nil
}

// tightenPerms 把权限过宽（group / other 有任何位）的主密钥文件收紧到 0600；收紧失败只记日志（比如不支持权限的文件系统），
// 不让功能整体不可用。日志里不含文件内容。Windows 的权限模型不同，跳过。
func tightenPerms(path string) {
	if runtime.GOOS == "windows" {
		return
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm()&0o077 == 0 {
		return
	}
	if err := os.Chmod(path, 0o600); err != nil {
		log.Printf("[embedding] 主密钥文件权限过宽（%v）且无法收紧：%v", fi.Mode().Perm(), err)
		return
	}
	log.Printf("[embedding] 主密钥文件权限过宽（%v），已收紧为 0600", fi.Mode().Perm())
}
