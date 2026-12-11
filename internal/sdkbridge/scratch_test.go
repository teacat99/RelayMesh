//go:build unix

package sdkbridge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func scratchDir(t *testing.T) string { return filepath.Join(t.TempDir(), "tmp") }

func TestAcquireScratchGivesDistinctDirsToConcurrentHolders(t *testing.T) {
	dir := scratchDir(t)
	a, relA, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, relB, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("同时占着的两个运行拿到了同一个目录：%s", a)
	}
	for _, p := range []string{a, b} {
		st, err := os.Stat(p)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Errorf("%s 应是权限 0700 的目录：%v %v", p, st, err)
		}
		if filepath.Dir(p) != dir {
			t.Errorf("%s 应在 %s 之下", p, dir)
		}
	}
	relA()
	relB()
	for _, p := range []string{a, b} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("release 之后 %s 应被删掉：%v", p, err)
		}
	}
}

func TestAcquireScratchReusesLowestFreeNameAndReleaseIsIdempotent(t *testing.T) {
	dir := scratchDir(t)
	a, relA, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, relB, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	relA()
	relA() // 重复 release 不出事，也不能把别人的锁放掉
	c, relC, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c != a {
		t.Errorf("释放之后应复用编号最小的空闲名额：%s != %s", c, a)
	}
	if c == b {
		t.Errorf("还被占着的 %s 不能被分走", b)
	}
	relA() // 名字已经转给 c：旧的 release 被再调用一次，不能清掉 c 的目录，也不能放掉 c 的锁
	if st, err := os.Stat(c); err != nil || !st.IsDir() {
		t.Errorf("旧 release 的重复调用不能动新主人的目录：%v", err)
	}
	d, relD, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d == c || d == b {
		t.Errorf("c、b 都还占着，第三个运行不能拿到它们的目录：%s（c=%s b=%s）", d, c, b)
	}
	relD()
	relB()
	relC()
}

func TestAcquireScratchWipesLeftoversOfAKilledRun(t *testing.T) {
	// 被 kill -9 的垫片没来得及清：遗留的令牌目录与别的文件，下一个抢到这个名额的运行一上来就扫掉。
	dir := scratchDir(t)
	left := filepath.Join(dir, "scratch-0", "cursor-sdk-bridge-dead")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(left, "auth-token"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 再放一个被去掉写权限的子目录：普通 RemoveAll 删不动它。
	locked := filepath.Join(dir, "scratch-0", "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	p, rel, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if p != filepath.Join(dir, "scratch-0") {
		t.Fatalf("应拿到 scratch-0：%s", p)
	}
	ents, err := os.ReadDir(p)
	if err != nil || len(ents) != 0 {
		t.Errorf("抢到名额时目录应是空的（遗留已扫掉）：%v %v", ents, err)
	}
}

func TestAcquireScratchRespectsAHeldLock(t *testing.T) {
	// 别的运行（这里用另一个打开的描述符代替）占着 scratch-0 的锁：不能碰它，也不能清它的目录。
	dir := scratchDir(t)
	if err := os.MkdirAll(filepath.Join(dir, "scratch-0"), 0o700); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(dir, "scratch-0", "in-use")
	if err := os.WriteFile(mine, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "scratch-0.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	p, rel, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if p != filepath.Join(dir, "scratch-1") {
		t.Errorf("scratch-0 被占着，应拿 scratch-1：%s", p)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Errorf("别人正在用的目录不能被清：%v", err)
	}
}

func TestAcquireScratchFailsCleanlyWhenParentIsAFile(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "afile")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, rel, err := AcquireScratch(filepath.Join(file, "tmp"))
	if err == nil || rel != nil {
		t.Fatalf("父目录建不出来应报错、不返回 release：%v", err)
	}
	if !strings.Contains(err.Error(), "私有临时目录") {
		t.Errorf("错误信息应点名私有临时目录：%v", err)
	}
}

func TestAcquireScratchSkipsASlotItCannotCleanAndReleasesItsLock(t *testing.T) {
	// 模拟「scratch-0 的遗留清不掉」（root 下没法靠权限造出来，所以替换清目录的函数）：应跳过它拿 scratch-1，
	// 而且 scratch-0 的锁要放掉（不能因为跳过就一直占着）。
	dir := scratchDir(t)
	failing := filepath.Join(dir, "scratch-0")
	old := scratchWipe
	scratchWipe = func(p string) error {
		if p == failing {
			return errors.New("模拟：清不掉")
		}
		return old(p)
	}
	defer func() { scratchWipe = old }()

	p, rel, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p != filepath.Join(dir, "scratch-1") {
		t.Fatalf("scratch-0 清不掉应跳过，拿 scratch-1：%s", p)
	}
	// scratch-0 的锁应当是空闲的：能直接抢到。
	f, err := os.OpenFile(filepath.Join(dir, "scratch-0.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("跳过 scratch-0 之后它的锁不该还被占着：%v", err)
	}
	rel()
}

func TestAcquireScratchReportsErrNoScratchWhenEverySlotFails(t *testing.T) {
	dir := scratchDir(t)
	oldLimit, oldWipe := scratchLimit, scratchWipe
	scratchLimit = 3
	scratchWipe = func(string) error { return errors.New("模拟：谁都清不掉") }
	defer func() { scratchLimit, scratchWipe = oldLimit, oldWipe }()

	p, rel, err := AcquireScratch(dir)
	if !errors.Is(err, ErrNoScratch) || p != "" || rel != nil {
		t.Fatalf("没有名额应返回 ErrNoScratch 且不给 release：%q %v", p, err)
	}
	if !strings.Contains(err.Error(), "谁都清不掉") {
		t.Errorf("错误里应带最后一次失败的原因：%v", err)
	}
	// 只试了 scratchLimit 个名额：没有 scratch-3.lock。
	if _, err := os.Stat(filepath.Join(dir, "scratch-3.lock")); !os.IsNotExist(err) {
		t.Errorf("不该超过 scratchLimit 个名额：%v", err)
	}
}

func TestAcquireScratchDirIsNotUsableAfterReleaseButLockFileStays(t *testing.T) {
	// 锁文件留着是故意的（删掉它会让两个运行对同一个名字各锁一个新 inode，互相看不见）；目录要删干净。
	dir := scratchDir(t)
	p, rel, err := AcquireScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	rel()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("release 之后目录应被删掉：%v", err)
	}
	if st, err := os.Stat(p + ".lock"); err != nil {
		t.Errorf("锁文件应保留：%v", err)
	} else if st.Mode().Perm() != 0o600 {
		t.Errorf("锁文件权限 = %v，想要 0600（别的用户不该能读写它）", st.Mode().Perm())
	}
}

func TestAcquireScratchReportsWhyALockFileCannotBeOpened(t *testing.T) {
	// 锁文件的位置被一个目录占了：打不开，换下一个；全都打不开时错误里要带最后一次的原因，排查才有线索。
	dir := scratchDir(t)
	oldLimit := scratchLimit
	scratchLimit = 2
	defer func() { scratchLimit = oldLimit }()
	for _, n := range []string{"scratch-0.lock", "scratch-1.lock"} {
		if err := os.MkdirAll(filepath.Join(dir, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	p, rel, err := AcquireScratch(dir)
	if !errors.Is(err, ErrNoScratch) || p != "" || rel != nil {
		t.Fatalf("锁文件都打不开应返回 ErrNoScratch：%q %v", p, err)
	}
	if !strings.Contains(err.Error(), "directory") {
		t.Errorf("错误里应带打不开锁文件的原因（is a directory）：%v", err)
	}
}

func TestAcquireScratchReleasesTheLockWhenItCannotCreateTheDir(t *testing.T) {
	// 清完之后建目录失败（位置被一个普通文件占了）：这个名额放弃，已经抢到的锁要放回去，下一次仍能拿到 scratch-0。
	dir := scratchDir(t)
	oldLimit, oldWipe := scratchLimit, scratchWipe
	scratchLimit = 2
	scratchWipe = func(p string) error {
		if err := wipeDir(p); err != nil {
			return err
		}
		return os.WriteFile(p, nil, 0o600) // 清完又被占上：Mkdir 会失败
	}
	defer func() { scratchLimit, scratchWipe = oldLimit, oldWipe }()

	if _, _, err := AcquireScratch(dir); !errors.Is(err, ErrNoScratch) {
		t.Fatalf("每个名额都建不出目录应返回 ErrNoScratch：%v", err)
	}
	scratchWipe = wipeDir
	p, rel, err := AcquireScratch(dir)
	if err != nil {
		t.Fatalf("上一次失败的名额应已放锁、可以重新拿到：%v", err)
	}
	defer rel()
	if want := filepath.Join(dir, "scratch-0"); p != want {
		t.Errorf("拿到 %s，想要 %s（scratch-0 的锁没放掉）", p, want)
	}
}
