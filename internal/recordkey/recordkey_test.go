package recordkey

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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

func newSeed(t *testing.T) []byte {
	t.Helper()
	b := make([]byte, seedLen)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func keyFile(dir string) string { return filepath.Join(dir, filepath.FromSlash(FileRel)) }

func TestEnvKeyRoundTripAndFingerprint(t *testing.T) {
	seed := base64.StdEncoding.EncodeToString(newSeed(t))
	k := New(Options{Enabled: true, EnvKey: seed})
	if !k.Active() {
		t.Fatal("开关开着且环境变量有效，应该 Active")
	}
	sealed, err := k.Seal("ls -la /srv", "terminal_runs|r1|command")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "ls -la") {
		t.Fatalf("密文里不该出现明文: %q", sealed)
	}
	if got, err := k.Open(sealed, "terminal_runs|r1|command"); err != nil || got != "ls -la /srv" {
		t.Fatalf("解密 = %q, %v", got, err)
	}
	if _, err := k.Open(sealed, "terminal_runs|r2|command"); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("搬到别的行应解不开: %v", err)
	}
	if _, err := k.Open(sealed, "terminal_runs|r1|cwd"); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("搬到别的列应解不开: %v", err)
	}

	kid := k.KeyID()
	if len(kid) != 16 {
		t.Fatalf("指纹应是 16 位十六进制: %q", kid)
	}
	pub := k.PublicKey()
	if len(pub) != 32 {
		t.Fatalf("X25519 公钥应是 32 字节: %d", len(pub))
	}
	sum := sha256.Sum256(pub)
	if hex.EncodeToString(sum[:8]) != kid {
		t.Fatalf("指纹应是公钥 SHA-256 的前 8 字节: %s", kid)
	}

	// 同一把种子的另一个实例：指纹相同、能互相解开。
	other := New(Options{Enabled: false, EnvKey: seed})
	if other.KeyID() != kid {
		t.Fatalf("同一把种子的指纹应一致: %s vs %s", other.KeyID(), kid)
	}
	if got, err := other.Open(sealed, "terminal_runs|r1|command"); err != nil || got != "ls -la /srv" {
		t.Fatalf("开关关着也应能解开已有密文: %q, %v", got, err)
	}
	// 另一把种子：解不开、指纹不同。
	stranger := New(Options{Enabled: true, EnvKey: base64.StdEncoding.EncodeToString(newSeed(t))})
	if stranger.KeyID() == kid {
		t.Fatal("不同种子的指纹不该相同")
	}
	if _, err := stranger.Open(sealed, "terminal_runs|r1|command"); !errors.Is(err, secure.ErrSealOpen) {
		t.Fatalf("错钥应解不开: %v", err)
	}
}

func TestEnvKeyFormatsAndInvalid(t *testing.T) {
	raw := newSeed(t)
	want := New(Options{EnvKey: base64.StdEncoding.EncodeToString(raw)}).KeyID()
	for name, s := range map[string]string{
		"std":    base64.StdEncoding.EncodeToString(raw),
		"raw":    base64.RawStdEncoding.EncodeToString(raw),
		"url":    base64.URLEncoding.EncodeToString(raw),
		"rawurl": base64.RawURLEncoding.EncodeToString(raw),
		"spaces": "  " + base64.StdEncoding.EncodeToString(raw) + "\n",
	} {
		if got := New(Options{EnvKey: s}).KeyID(); got != want {
			t.Errorf("%s 写法应得到同一把密钥: %q vs %q", name, got, want)
		}
	}

	dir := t.TempDir()
	for name, s := range map[string]string{
		"short":   base64.StdEncoding.EncodeToString(raw[:16]),
		"long":    base64.StdEncoding.EncodeToString(append(append([]byte(nil), raw...), 1)),
		"garbage": "not-base64-!!!",
	} {
		k := New(Options{Enabled: true, EnvKey: s, DataDir: dir})
		if k.Active() {
			t.Errorf("%s: 无效的环境变量不该 Active", name)
		}
		st := k.Status()
		if st.State != StateKeyError || !strings.Contains(st.Error, EnvName) {
			t.Errorf("%s: 状态 = %+v", name, st)
		}
		if strings.Contains(st.Error, s) && len(s) > 8 {
			t.Errorf("%s: 错误信息里不该带出密钥内容: %q", name, st.Error)
		}
		if _, err := k.Seal("x", "a"); !errors.Is(err, ErrBadKey) {
			t.Errorf("%s: Seal 应返回 ErrBadKey: %v", name, err)
		}
	}
	// 环境变量写错时不会悄悄退回「自动生成文件」：那样会让运维以为用的是自己的密钥。
	if _, err := os.Stat(keyFile(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("环境变量无效时不该创建密钥文件: %v", err)
	}
}

func TestFileKeyCreatedOnceAndNeverOverwritten(t *testing.T) {
	dir := t.TempDir()
	k := New(Options{Enabled: true, DataDir: dir})
	k.Prepare()
	if !k.Active() {
		t.Fatalf("开关开着、有数据目录，应自动生成密钥: %+v", k.Status())
	}
	path := keyFile(dir)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("密钥文件权限 = %v，应为 0600", fi.Mode().Perm())
		}
		di, _ := os.Stat(filepath.Dir(path))
		if di.Mode().Perm() != 0o700 {
			t.Fatalf("密钥目录权限 = %v，应为 0700", di.Mode().Perm())
		}
	}
	data, _ := os.ReadFile(path)
	if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data))); err != nil || len(b) != seedLen {
		t.Fatalf("文件内容应是 base64 编码的 32 字节: %q", data)
	}
	st := k.Status()
	if st.State != StateActive || st.Source != SourceFile || st.File != FileRel || st.KeyID == "" {
		t.Fatalf("状态 = %+v", st)
	}

	// 第二个实例读到同一把密钥，不会重新生成。
	k2 := New(Options{Enabled: true, DataDir: dir})
	if k2.KeyID() != k.KeyID() {
		t.Fatalf("第二个实例应读到同一把密钥: %s vs %s", k2.KeyID(), k.KeyID())
	}

	// 内容被改坏：绝不覆盖，状态是 key_error，也不 Active。
	if err := os.WriteFile(path, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k3 := New(Options{Enabled: true, DataDir: dir})
	k3.Prepare()
	if k3.Active() {
		t.Fatal("密钥文件内容无效时不该 Active")
	}
	if st := k3.Status(); st.State != StateKeyError || !strings.Contains(st.Error, FileRel) {
		t.Fatalf("状态 = %+v", st)
	}
	if after, _ := os.ReadFile(path); string(after) != "garbage\n" {
		t.Fatalf("无效的密钥文件不该被覆盖: %q", after)
	}
}

func TestSwitchOffNeverCreatesFile(t *testing.T) {
	dir := t.TempDir()
	k := New(Options{Enabled: false, DataDir: dir})
	k.Prepare()
	if k.Active() {
		t.Fatal("开关关着不该 Active")
	}
	if k.KeyID() != "" || k.PublicKey() != nil {
		t.Fatal("没有密钥时指纹与公钥应为空")
	}
	if _, err := k.Open("v1:AAAA", "a"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("没有密钥时读取应返回 ErrNoKey: %v", err)
	}
	if st := k.Status(); st.State != StateOff || st.Source != "" || st.Switch {
		t.Fatalf("状态 = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir, "keys")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("开关关着不该创建任何文件 / 目录: %v", err)
	}

	// 别的实例（开关开）建了密钥之后，关着的实例照样能读、状态里能看到来源与指纹。
	on := New(Options{Enabled: true, DataDir: dir})
	on.Prepare()
	sealed, err := on.Seal("secret text", "terminal_runs|r9|preview_head")
	if err != nil {
		t.Fatal(err)
	}
	off := New(Options{Enabled: false, DataDir: dir})
	got, err := off.Open(sealed, "terminal_runs|r9|preview_head")
	if err != nil || got != "secret text" {
		t.Fatalf("开关关着也应能读已有密文: %q, %v", got, err)
	}
	if st := off.Status(); st.State != StateOff || st.Source != SourceFile || st.KeyID != on.Status().KeyID {
		t.Fatalf("状态 = %+v", st)
	}
}

func TestNoKeyAtAllReportsNoKeyAndCountsFailures(t *testing.T) {
	log.SetOutput(&bytes.Buffer{})
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	k := New(Options{Enabled: true})
	k.Prepare()
	if k.Active() {
		t.Fatal("没有环境变量也没有数据目录，不该 Active")
	}
	st := k.Status()
	if st.State != StateNoKey || st.Source != "" || st.Error == "" {
		t.Fatalf("状态 = %+v", st)
	}
	if _, err := k.Seal("x", "a"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Seal 应返回 ErrNoKey: %v", err)
	}
	if k.Status().SealFailures != 1 {
		t.Fatalf("加密失败应计数: %+v", k.Status())
	}
}

func TestConcurrentFirstUseConvergesOnOneKey(t *testing.T) {
	dir := t.TempDir()
	const n = 12
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			k := New(Options{Enabled: true, DataDir: dir})
			k.Prepare()
			ids[i] = k.KeyID()
		}(i)
	}
	wg.Wait()
	for i, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("并发首次生成应收敛到同一把密钥: #%d %q vs %q", i, id, ids[0])
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(keyFile(dir)))
	for _, e := range entries {
		if e.Name() != filepath.Base(FileRel) {
			t.Fatalf("不该留下临时文件: %s", e.Name())
		}
	}
}

func TestLinkUnsupportedFallsBackToExcl(t *testing.T) {
	saved := linkFile
	linkFile = func(_, _ string) error { return errors.New("operation not supported") }
	t.Cleanup(func() { linkFile = saved })
	dir := t.TempDir()
	k := New(Options{Enabled: true, DataDir: dir})
	k.Prepare()
	if !k.Active() {
		t.Fatalf("不支持硬链接时应退回 O_EXCL: %+v", k.Status())
	}
	if _, err := os.Stat(keyFile(dir)); err != nil {
		t.Fatal(err)
	}
}

func TestLoosePermissionsAreTightened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的权限模型不同")
	}
	log.SetOutput(&bytes.Buffer{})
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	dir := t.TempDir()
	path := keyFile(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(newSeed(t))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if k := New(Options{Enabled: false, DataDir: dir}); k.KeyID() == "" {
		t.Fatal("应读到密钥")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("权限过宽的密钥文件应被收紧: %v", fi.Mode().Perm())
	}
}

func TestFailureWarningsAreRateLimited(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	savedNow := nowUnix
	t.Cleanup(func() { nowUnix = savedNow })
	now := int64(1_800_000_000)
	nowUnix = func() int64 { return now }

	k := New(Options{Enabled: true})
	for i := 0; i < 3; i++ {
		k.noteFailure(errors.New("boom"))
	}
	if got := strings.Count(buf.String(), "终端记录加密失败"); got != 1 {
		t.Fatalf("一分钟内的告警只该打印一次，实际 %d 次", got)
	}
	now += 61
	k.noteFailure(errors.New("boom"))
	if got := strings.Count(buf.String(), "终端记录加密失败"); got != 2 {
		t.Fatalf("过了一分钟应再打印一次，实际 %d 次", got)
	}
	if k.Status().SealFailures != 4 {
		t.Fatalf("失败次数应累计: %+v", k.Status())
	}
}

func TestNothingLeaksTheSeed(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	dir := t.TempDir()
	seedB64 := base64.StdEncoding.EncodeToString(newSeed(t))
	for _, k := range []*Keeper{
		New(Options{Enabled: true, EnvKey: seedB64}),
		New(Options{Enabled: true, DataDir: dir}),
	} {
		k.Prepare()
		js, err := json.Marshal(k.Status())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(js), seedB64) || strings.Contains(logs.String(), seedB64) {
			t.Fatal("状态与日志里不该出现密钥种子")
		}
	}
	fileSeed, _ := os.ReadFile(keyFile(dir))
	if s := strings.TrimSpace(string(fileSeed)); s != "" && strings.Contains(logs.String(), s) {
		t.Fatal("日志里不该出现密钥文件的内容")
	}
}

func TestDisplayKeyID(t *testing.T) {
	if got := DisplayKeyID("0123456789abcdef"); got != "0123-4567-89AB-CDEF" {
		t.Fatalf("DisplayKeyID = %q", got)
	}
	if got := DisplayKeyID("short"); got != "SHORT" {
		t.Fatalf("长度不对的指纹原样（大写）返回: %q", got)
	}
}

func TestNilKeeperIsSafe(t *testing.T) {
	var k *Keeper
	if k.Active() || k.Switch() || k.KeyID() != "" || k.PublicKey() != nil {
		t.Fatal("nil Keeper 应当是关闭状态")
	}
	if _, err := k.Open("x", "a"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("nil Keeper 读取应返回 ErrNoKey: %v", err)
	}
	if _, err := k.Seal("x", "a"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("nil Keeper 加密应返回 ErrNoKey: %v", err)
	}
	if st := k.Status(); st.State != StateOff {
		t.Fatalf("nil Keeper 状态 = %+v", st)
	}
	k.Prepare() // 不应 panic
}
