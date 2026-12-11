package agent

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 临时身份（run --temp）的模型执行输出目录（#352，Q281 选 a）。
//
// 模型执行要把每次运行的完整输出保存在本机，所以需要一个目录；临时身份又承诺「不落盘」——--data-dir 里什么都不写。
// 折中的做法：在系统临时目录下为本进程建一个只有本人能进的私有目录，正常退出时整个删除；进程被强杀 / 断电来不及删的，
// 由之后任何一次临时 Agent 启动时清理（目录里记着属主进程号，只清「属主进程已经不在」的）。
// 运行输出因此不会长期留在磁盘上，也不会出现在 --data-dir 或用户目录里。
//
// 已知取舍：属主进程号被别的进程复用时，这个遗留目录会一直留到那个进程也退出为止（只多留，不会误删别人的目录）。

const (
	tempRunsPrefix = "relaymesh-temp-runs-"
	// tempRunsOwner 是属主进程号标记，放在目录顶层；运行日志的回收逻辑只看 tempRunsSub，碰不到它。
	tempRunsOwner = "owner.pid"
	// tempRunsSub 是交给运行管理器保存输出的子目录。
	tempRunsSub = "runs"
	// 没有属主标记的残留目录（创建到一半就被杀）至少存在这么久、并且是空的，才会被当作垃圾清掉；
	// 避免碰到另一个进程刚建好、还没来得及写标记的目录。
	tempRunsOrphanAge = 10 * time.Minute
	// 属主标记最多读这么多字节（正常只有十来个字节），防止被换成大文件。
	tempRunsOwnerMax = 32
)

// hardenTempRunsDir 收紧新建目录的权限；是变量只是为了让测试能模拟「收紧失败」。
var hardenTempRunsDir = HardenDir

// TempRunsDir 是一个临时身份进程独占的运行输出目录。
type TempRunsDir struct {
	root string
	logf func(format string, args ...any)
}

// NewTempRunsDir 在 base（空则用系统临时目录）下创建只有本人能访问的私有目录，
// 并先清理此前遗留的、属主进程已经不在的同类目录。创建失败时不留下任何东西。
func NewTempRunsDir(base string, logf func(format string, args ...any)) (*TempRunsDir, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if base == "" {
		base = os.TempDir()
	}
	if n := sweepStaleTempRunsDirs(base, logf, time.Now()); n > 0 {
		logf("已清理 %d 个此前遗留的临时运行输出目录（属主进程已不在）", n)
	}
	root, err := os.MkdirTemp(base, tempRunsPrefix) // Unix 上权限为 0700
	if err != nil {
		return nil, fmt.Errorf("创建临时运行输出目录失败: %w", err)
	}
	d := &TempRunsDir{root: root, logf: logf}
	if err := d.init(); err != nil {
		_ = os.RemoveAll(root)
		return nil, err
	}
	return d, nil
}

func (d *TempRunsDir) init() error {
	// 先收紧权限再写入任何内容（Windows 上设置私有 ACL；Unix 由创建时的 0700 保证）。
	if err := hardenTempRunsDir(d.root); err != nil {
		return fmt.Errorf("收紧临时运行输出目录权限失败: %w", err)
	}
	owner := []byte(strconv.Itoa(os.Getpid()) + "\n")
	if err := os.WriteFile(filepath.Join(d.root, tempRunsOwner), owner, 0o600); err != nil {
		return fmt.Errorf("写入临时运行输出目录的属主标记失败: %w", err)
	}
	if err := os.Mkdir(filepath.Join(d.root, tempRunsSub), 0o700); err != nil {
		return fmt.Errorf("创建临时运行输出子目录失败: %w", err)
	}
	return nil
}

// Path 是交给运行管理器保存输出的目录。
func (d *TempRunsDir) Path() string { return filepath.Join(d.root, tempRunsSub) }

// Remove 删除整个目录（可重复调用）。删不掉时只记一行日志：下次临时 Agent 启动会再清理。
func (d *TempRunsDir) Remove() {
	if d == nil || d.root == "" {
		return
	}
	if err := os.RemoveAll(d.root); err != nil {
		d.logf("删除临时运行输出目录 %s 失败（之后启动的临时 Agent 会再清理）: %v", d.root, err)
	}
}

// sweepStaleTempRunsDirs 清理 base 下遗留的临时运行输出目录，返回清掉的个数。只清同时满足下列条件的：
// 名字带前缀、是真目录（不是符号链接）、属于当前用户，并且属主进程已经不在（或没有标记、是空的、已经放了很久）。
// 任何一步读不出来都当作「不是我们能确定的垃圾」跳过。
func sweepStaleTempRunsDirs(base string, logf func(string, ...any), now time.Time) int {
	entries, err := os.ReadDir(base)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), tempRunsPrefix) {
			continue
		}
		dir := filepath.Join(base, e.Name())
		fi, err := os.Lstat(dir)
		if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || !ownedByCurrentUser(fi) {
			continue
		}
		if pid, ok := readTempRunsOwner(dir); ok {
			if pid == os.Getpid() || processAlive(pid) {
				continue
			}
		} else if !emptyAndOld(dir, fi, now) {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			logf("清理遗留的临时运行输出目录 %s 失败: %v", dir, err)
			continue
		}
		removed++
	}
	return removed
}

// readTempRunsOwner 读出目录里记的属主进程号；标记缺失、不是普通文件、过大或内容不对时 ok=false。
func readTempRunsOwner(dir string) (pid int, ok bool) {
	p := filepath.Join(dir, tempRunsOwner)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > tempRunsOwnerMax {
		return 0, false
	}
	f, err := os.Open(p)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, tempRunsOwnerMax))
	if err != nil {
		return 0, false
	}
	pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func emptyAndOld(dir string, fi os.FileInfo, now time.Time) bool {
	if now.Sub(fi.ModTime()) < tempRunsOrphanAge {
		return false
	}
	ents, err := os.ReadDir(dir)
	return err == nil && len(ents) == 0
}
