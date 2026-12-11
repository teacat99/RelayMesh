// Package recordkey 保管终端记录的保护密钥（#329：终端记录加密）。
//
// 要防的是「拿到文件的人」：Hub 数据库被单独拷走、备份外泄、磁盘被挂到别的机器。做法：
//   - Hub 持有一把 32 字节随机种子，由它派生出两样东西——① 库里文本列用的 AEAD 子密钥（经 internal/secure 的 Sealer：
//     HKDF 按用途派生、AES-256-GCM、AAD 绑定行与列）；② 一对 X25519 密钥，公钥可以发给各主机的 Agent，让它们只能「加密」、
//     不能「解密」（第 2 期：主机上的完整输出；本包先把密钥体系与指纹定下来，密文头里写的 kid 就是这里的指纹）。
//   - 种子的来源有两种：环境变量 RELAYMESH_RECORD_KEY（base64，32 字节；密钥与数据库不在同一个文件里，可以只给容器、不进备份），
//     或数据目录下的 keys/records.key（0600，只在开关开着且没有环境变量时创建；永不覆盖已存在的文件，沿用 internal/embedding 保管库的做法）。
//   - 丢种子 = 对应的密文永久不可读，没有后门；所以状态里会写明来源与指纹，设置页提醒备份。
//
// 本包只保管密钥、不决定「哪些列要加密」：那是 store 层的事。开关（RELAYMESH_RECORD_ENCRYPT）关着时，既不创建密钥文件、
// 也不加密任何新写入的行；但已有的密文照样可以读（密钥在就解开）。
package recordkey

import (
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/recordcrypt"
	"github.com/teacat99/RelayMesh/v2/internal/secure"
)

const (
	// EnvName 是用环境变量提供密钥种子的名字（base64，解码后 32 字节）。
	EnvName = "RELAYMESH_RECORD_KEY"
	// FileRel 是密钥文件相对数据目录的路径。
	FileRel = "keys/records.key"

	seedLen     = 32
	sealPurpose = "terminal-run/v1"
	// 派生用的盐与标签：版本号写在里面，将来换派生方式时新旧并存。
	hkdfSalt   = "relaymesh/record-key/salt/v1"
	hkdfX25519 = "relaymesh/record-key/x25519/v1"
)

// 状态机取值（Status.State）。
const (
	StateOff      = "off"       // 开关关着：不加密新写入的行
	StateActive   = "active"    // 开关开着且密钥可用：新写入的行加密
	StateNoKey    = "no_key"    // 开关开着但拿不到密钥（没有数据目录又没设环境变量）：新行仍是明文，并告警
	StateKeyError = "key_error" // 开关开着但密钥无效（环境变量格式不对 / 密钥文件内容无效）：新行仍是明文，并告警
)

// 来源取值（Status.Source）。
const (
	SourceEnv  = "env"
	SourceFile = "file"
)

var (
	// ErrNoKey 表示没有可用的记录密钥（环境变量没设、密钥文件不存在）。
	ErrNoKey = errors.New("没有可用的终端记录密钥")
	// ErrBadKey 表示密钥存在但无效。绝不覆盖它：覆盖会让已加密的记录永久读不出。
	ErrBadKey = errors.New("终端记录密钥无效")
)

// Options 是创建 Keeper 的参数。
type Options struct {
	// Enabled 是开关（RELAYMESH_RECORD_ENCRYPT）：为真时新写入的行加密，并在需要时创建密钥文件。
	Enabled bool
	// EnvKey 是环境变量 RELAYMESH_RECORD_KEY 的值（可空）。它是密钥本身，本包任何输出都不会带出它。
	EnvKey string
	// DataDir 是数据目录（数据库所在目录）；空表示没有持久目录（例如内存库），此时只能用环境变量提供密钥。
	DataDir string
}

// material 是由种子派生出的全部密钥材料，创建后不可变，可并发读。
type material struct {
	sealer *secure.Sealer
	priv   *ecdh.PrivateKey
	kid    string // 公钥指纹：SHA-256(公钥) 的前 8 字节，十六进制（16 位小写）
	source string
}

// Keeper 保管记录密钥，可并发使用。
type Keeper struct {
	// envOn 是构造时的开关（环境变量 RELAYMESH_RECORD_ENCRYPT）；mode 是运行期的覆盖（设置页，#363）。
	// 两者合起来才是当前生效的开关（见 switchOn）：覆盖只能整体换、用一个原子量保存，读的人永远看到一致的结果。
	envOn   bool
	mode    atomic.Int32
	envKey  string
	dataDir string

	mu       sync.Mutex
	cached   atomic.Pointer[material]
	failures atomic.Int64
	warnedAt atomic.Int64 // 上次打印「加密失败」警告的 Unix 秒，避免刷屏
}

// 开关的覆盖状态（Keeper.mode）。
const (
	modeEnv int32 = iota // 没有覆盖：沿用构造时的环境变量
	modeOn               // 设置页显式开启
	modeOff              // 设置页显式关闭
)

// nowUnix 是当前 Unix 秒；做成变量只为让测试能固定时间。
var nowUnix = func() int64 { return time.Now().Unix() }

// New 创建 Keeper。不读文件、不创建文件；开关开着时由 Prepare 在启动时完成准备。
func New(o Options) *Keeper {
	return &Keeper{envOn: o.Enabled, envKey: strings.TrimSpace(o.EnvKey), dataDir: strings.TrimSpace(o.DataDir)}
}

// switchOn 是当前生效的开关：设置页的覆盖优先，没有覆盖就用构造时的环境变量。
func (k *Keeper) switchOn() bool {
	switch k.mode.Load() {
	case modeOn:
		return true
	case modeOff:
		return false
	default:
		return k.envOn
	}
}

// Switch 报告开关是否开着。
func (k *Keeper) Switch() bool { return k != nil && k.switchOn() }

// Override 在运行期覆盖开关（#363：设置页里可以直接切换，不用改环境变量、不用重启）：v 非 nil 就以它为准，
// nil 回到构造时的环境变量。它只改开关本身——要让「刚开启」就把密钥准备好（没有就按规则创建），随后调用 Prepare。
// 关闭开关不会删除密钥、也不会改写已有的密文：已加密的行照样解得开，只是不再要求新写入的行加密。
func (k *Keeper) Override(v *bool) {
	if k == nil {
		return
	}
	switch {
	case v == nil:
		k.mode.Store(modeEnv)
	case *v:
		k.mode.Store(modeOn)
	default:
		k.mode.Store(modeOff)
	}
}

// EnvDefault 是构造时的开关（环境变量的值），「恢复默认」会回到它。
func (k *Keeper) EnvDefault() bool { return k != nil && k.envOn }

// Prepare 在启动时调用：开关开着就准备好密钥（没有则按规则创建），并在日志里写明来源与指纹（不含密钥）。
// 失败不阻断启动：状态会是 no_key / key_error，新写入的行保持明文并告警，不会因为密钥问题丢掉终端运行。
func (k *Keeper) Prepare() {
	if k == nil || !k.switchOn() {
		return
	}
	m, err := k.ensure(true)
	switch {
	case err == nil && m.source == SourceFile:
		log.Printf("[record] 终端记录保护已开启：密钥来源=数据目录下的文件 %s，指纹=%s；它不在数据库文件里，只备份数据库文件（含部署回滚点）不会带上它，请另外保管一份（丢失后已加密的运行记录永久无法解开）", FileRel, DisplayKeyID(m.kid))
	case err == nil:
		log.Printf("[record] 终端记录保护已开启：密钥来源=环境变量 %s，指纹=%s；请自行保管这把密钥（丢失后已加密的运行记录永久无法解开）", EnvName, DisplayKeyID(m.kid))
	default:
		log.Printf("[record] 终端记录保护已开启，但密钥不可用（%v）：新写入的运行记录会保持明文，请修复后重启", err)
	}
}

// Active 报告新写入的行是否应该加密：开关开着，且密钥可用。
func (k *Keeper) Active() bool {
	if k == nil || !k.switchOn() {
		return false
	}
	if m := k.cached.Load(); m != nil {
		return true
	}
	m, err := k.ensure(true)
	return err == nil && m != nil
}

// Seal 加密 plain，aad 绑定上下文（解密时必须一致）。只有 Active 时才应调用；失败计数并限频告警，由调用方决定退回明文。
func (k *Keeper) Seal(plain, aad string) (string, error) {
	if k == nil {
		return "", ErrNoKey
	}
	on := k.switchOn()
	m, err := k.ensure(on)
	if err != nil {
		// 调用方是在 Active() 为真之后来的；若开关恰好在这中间被关掉、又从来没有过密钥，这不是密钥故障，
		// 不计入失败次数、也不告警——调用方照常退回明文。
		if !on && errors.Is(err, ErrNoKey) {
			return "", err
		}
		k.noteFailure(err)
		return "", err
	}
	out, err := m.sealer.Seal([]byte(plain), aad)
	if err != nil {
		k.noteFailure(err)
		return "", err
	}
	return out, nil
}

// Open 解开 Seal 的输出。永远不会创建密钥文件（读取不该有写入副作用）；没有密钥返回 ErrNoKey，
// 密文被篡改 / 搬到别的行或别的列 / 密钥不对都返回 secure.ErrSealOpen（故意不区分原因）。
func (k *Keeper) Open(sealed, aad string) (string, error) {
	if k == nil {
		return "", ErrNoKey
	}
	m, err := k.ensure(false)
	if err != nil {
		return "", err
	}
	plain, err := m.sealer.Open(sealed, aad)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// KeyID 返回当前密钥的指纹（16 位小写十六进制）；没有密钥返回空串。第 2 期写进密文头里的 kid 就是它。
func (k *Keeper) KeyID() string {
	if k == nil {
		return ""
	}
	if m, err := k.ensure(false); err == nil {
		return m.kid
	}
	return ""
}

// PublicKey 返回 X25519 公钥（32 字节）。公钥不是机密，第 2 期经握手策略发给各主机的 Agent；没有密钥返回 nil。
func (k *Keeper) PublicKey() []byte {
	if k == nil {
		return nil
	}
	m, err := k.ensure(false)
	if err != nil {
		return nil
	}
	return append([]byte(nil), m.priv.PublicKey().Bytes()...)
}

// UnwrapDEK 实现 recordcrypt.Unwrapper：用 Hub 的 X25519 私钥解开 Agent 端密钥头里的数据密钥（第 2 期）。
// 与 Open 一样永远不会创建密钥文件；开关关着但密钥还在时照样能解（关开关只是不再要求新记录加密）。
// 没有密钥返回 ErrNoKey；头不是用本 Hub 的公钥封的返回 recordcrypt.ErrKeyMismatch。
func (k *Keeper) UnwrapDEK(header []byte) ([]byte, error) {
	if k == nil {
		return nil, ErrNoKey
	}
	m, err := k.ensure(false)
	if err != nil {
		return nil, err
	}
	return recordcrypt.UnwrapDEK(m.priv, header)
}

// Recipient 返回应下发给各主机 Agent 的接收方（公钥与指纹）。只有 Active（开关开着且密钥可用）时才有值：
// 返回 ok=false 就表示不要求主机端加密。
func (k *Keeper) Recipient() (recordcrypt.Recipient, bool) {
	if !k.Active() {
		return recordcrypt.Recipient{}, false
	}
	m, err := k.ensure(false)
	if err != nil {
		return recordcrypt.Recipient{}, false
	}
	r, err := recordcrypt.NewRecipient(m.kid, m.priv.PublicKey().Bytes())
	if err != nil {
		return recordcrypt.Recipient{}, false
	}
	return r, true
}

// Status 是给设置页看的状态，不含密钥，也不会创建任何文件。
type Status struct {
	// Switch 是当前生效的开关是否开着（环境变量 RELAYMESH_RECORD_ENCRYPT，或设置页里的覆盖）。
	Switch bool `json:"switch"`
	// Overridden 为真表示开关是设置页里显式设置的（覆盖了环境变量）；EnvDefault 是环境变量给的值，「恢复默认」会回到它。
	Overridden bool `json:"overridden"`
	EnvDefault bool `json:"env_default"`
	// State 见 StateOff / StateActive / StateNoKey / StateKeyError。
	State string `json:"state"`
	// Source 是密钥来源（env / file）；没有密钥为空。
	Source string `json:"source"`
	// KeyID 是密钥指纹（XXXX-XXXX-XXXX-XXXX）；没有密钥为空。
	KeyID string `json:"key_id"`
	// File 是密钥文件相对数据目录的路径，只在来源是文件时给。
	File string `json:"file,omitempty"`
	// SealFailures 是自启动以来「想加密却失败、退回明文」的次数；正常为 0。
	SealFailures int64 `json:"seal_failures"`
	// Error 是密钥不可用时的原因（不含密钥内容）。
	Error string `json:"error,omitempty"`
}

// Status 汇总当前状态。
func (k *Keeper) Status() Status {
	if k == nil {
		return Status{State: StateOff}
	}
	on := k.switchOn()
	st := Status{Switch: on, Overridden: k.mode.Load() != modeEnv, EnvDefault: k.envOn, State: StateOff, SealFailures: k.failures.Load()}
	m, err := k.ensure(false)
	if err == nil {
		st.Source, st.KeyID = m.source, DisplayKeyID(m.kid)
		if m.source == SourceFile {
			st.File = FileRel
		}
		if on {
			st.State = StateActive
		}
		return st
	}
	if !on {
		// 开关关着：没有密钥是正常的；密钥无效也只在这里提示一句（读取已加密的行会受影响）。
		if errors.Is(err, ErrBadKey) {
			st.Error = err.Error()
		}
		return st
	}
	switch {
	case errors.Is(err, ErrBadKey):
		st.State = StateKeyError
	default:
		st.State = StateNoKey
	}
	st.Error = err.Error()
	return st
}

// DisplayKeyID 把 16 位十六进制指纹排成 XXXX-XXXX-XXXX-XXXX（大写），方便口头核对与备份时抄录。
func DisplayKeyID(kid string) string {
	kid = strings.ToUpper(kid)
	if len(kid) != 16 {
		return kid
	}
	return kid[0:4] + "-" + kid[4:8] + "-" + kid[8:12] + "-" + kid[12:16]
}

func (k *Keeper) noteFailure(err error) {
	k.failures.Add(1)
	now := nowUnix()
	last := k.warnedAt.Load()
	if now-last >= 60 && k.warnedAt.CompareAndSwap(last, now) {
		log.Printf("[record] 终端记录加密失败（%v）：这条记录保持明文，请检查密钥（此类告警每分钟最多打印一次，累计 %d 次）", err, k.failures.Load())
	}
}

// ensure 取得密钥材料。create 为真且环境变量与文件都没有时，在数据目录里生成密钥文件。
// 成功的结果缓存在内存里（密钥创建后不可变）；失败不缓存，下次再试（例如运维稍后补上了密钥文件）。
func (k *Keeper) ensure(create bool) (*material, error) {
	if m := k.cached.Load(); m != nil {
		return m, nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if m := k.cached.Load(); m != nil {
		return m, nil
	}
	m, err := k.load(create)
	if err != nil {
		return nil, err
	}
	k.cached.Store(m)
	return m, nil
}

func (k *Keeper) load(create bool) (*material, error) {
	if k.envKey != "" {
		seed, err := decodeSeed(k.envKey)
		if err != nil {
			return nil, fmt.Errorf("%w：环境变量 %s 不是 base64 编码的 %d 字节随机数", ErrBadKey, EnvName, seedLen)
		}
		return derive(seed, SourceEnv)
	}
	if k.dataDir == "" {
		return nil, fmt.Errorf("%w：没有设置环境变量 %s，也没有可以存放密钥文件的数据目录", ErrNoKey, EnvName)
	}
	path := filepath.Join(k.dataDir, filepath.FromSlash(FileRel))
	seed, err := readSeedFile(path)
	switch {
	case err == nil:
		return derive(seed, SourceFile)
	case errors.Is(err, os.ErrNotExist):
		if !create {
			return nil, ErrNoKey
		}
	default:
		return nil, err
	}
	raw := make([]byte, seedLen)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	seed, err = publishSeedFile(path, raw)
	if err != nil {
		return nil, err
	}
	return derive(seed, SourceFile)
}

// decodeSeed 接受标准 / URL 安全的 base64（带或不带补位），要求恰好 32 字节。
func decodeSeed(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == seedLen {
			return b, nil
		}
	}
	return nil, errors.New("seed")
}

// derive 由种子派生全部材料。
func derive(seed []byte, source string) (*material, error) {
	// 库里文本列：Sealer 内部再按用途做一次 HKDF，所以这里直接把种子的 base64 当主密钥即可。
	sealer, err := secure.NewSealer(base64.RawStdEncoding.EncodeToString(seed), sealPurpose)
	if err != nil {
		return nil, err
	}
	xk, err := hkdf.Key(sha256.New, seed, []byte(hkdfSalt), hkdfX25519, 32)
	if err != nil {
		return nil, err
	}
	priv, err := ecdh.X25519().NewPrivateKey(xk)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(priv.PublicKey().Bytes())
	return &material{sealer: sealer, priv: priv, kid: hex.EncodeToString(sum[:8]), source: source}, nil
}

func readSeedFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("读取终端记录密钥文件失败: %w", err)
	}
	seed, derr := decodeSeed(string(data))
	if derr != nil {
		return nil, fmt.Errorf("%w：%s 的内容不是 base64 编码的 %d 字节随机数；为避免已加密的记录永久解不开，没有重新生成，请检查或恢复该文件", ErrBadKey, FileRel, seedLen)
	}
	tightenPerms(path)
	return seed, nil
}

// publishSeedFile 把新种子以「要么完整出现、要么不出现」的方式放到目标路径：先写好一个 0600 的临时文件，
// 再用硬链接发布（目标已存在则失败）——两个进程同时首次生成时，输的一方读到赢的一方那把密钥，
// 任何时刻都看不到写了一半的文件。文件系统不支持硬链接时退回 O_EXCL 直接创建。
func publishSeedFile(path string, raw []byte) ([]byte, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建终端记录密钥目录失败: %w", err)
	}
	text := base64.StdEncoding.EncodeToString(raw) + "\n"
	tmp, err := os.CreateTemp(dir, ".records.key.*")
	if err != nil {
		return nil, fmt.Errorf("创建终端记录密钥文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		return nil, fmt.Errorf("设置终端记录密钥文件权限失败: %w", err)
	}
	if _, err := tmp.WriteString(text); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("写入终端记录密钥文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("写入终端记录密钥文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("写入终端记录密钥文件失败: %w", err)
	}
	switch err := linkFile(tmpPath, path); {
	case err == nil:
		return raw, nil
	case errors.Is(err, os.ErrExist):
		return readSeedFile(path)
	}
	// 不支持硬链接：退回 O_EXCL（极小的「读到空文件」窗口只会让输的一方报 ErrBadKey，不会损坏任何数据）。
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return readSeedFile(path)
		}
		return nil, fmt.Errorf("创建终端记录密钥文件失败: %w", err)
	}
	if _, err := f.WriteString(text); err == nil {
		err = f.Sync()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			return raw, nil
		}
	} else {
		_ = f.Close()
	}
	_ = os.Remove(path)
	return nil, errors.New("写入终端记录密钥文件失败")
}

// linkFile 是硬链接系统调用；做成变量只为让测试能模拟「文件系统不支持硬链接」。
var linkFile = os.Link

// tightenPerms 把权限过宽（group / other 有任何位）的密钥文件收紧到 0600；收紧失败只记日志，不让功能整体不可用。
// 日志里不含文件内容。Windows 的权限模型不同，跳过。
func tightenPerms(path string) {
	if runtime.GOOS == "windows" {
		return
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm()&0o077 == 0 {
		return
	}
	if err := os.Chmod(path, 0o600); err != nil {
		log.Printf("[record] 终端记录密钥文件权限过宽（%v）且无法收紧：%v", fi.Mode().Perm(), err)
		return
	}
	log.Printf("[record] 终端记录密钥文件权限过宽（%v），已收紧为 0600", fi.Mode().Perm())
}
