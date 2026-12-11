package bridgeinst

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// 磁盘布局（<状态目录> = 垫片的状态目录，默认 ~/.config/relaymesh-sdk-agent）：
//
//	<状态目录>/bridge/
//	  <版本>/cursor-sdk-bridge        0755
//	  <版本>/manifest.json
//	  <版本>/.rm-installed.json       压缩包哈希、可执行文件哈希、来源名、哈希来源、时间
//	  current  -> <版本>              符号链接，切换 = 先建临时链接再 rename（原子）
//	  previous -> <版本>              上一个，给回退用
//	  last-source                     上次成功的下载源名
//	  .lock                           flock：同一台主机同时只有一个安装 / 回退
//	  .dl/                            下载临时文件
//	  <版本>.tmp/  .check-*/  .old-*  安装中的临时目录（残留超过 1 小时的启动时清掉）
const (
	linkCurrent    = "current"
	linkPrevious   = "previous"
	recordName     = ".rm-installed.json"
	lastSourceName = "last-source"
	lockName       = ".lock"
	downloadDir    = ".dl"
	staleAge       = time.Hour
)

// Layout 是桥在磁盘上的位置。
type Layout struct{ Root string }

// NewLayout 以垫片状态目录造布局。
func NewLayout(stateDir string) Layout { return Layout{Root: filepath.Join(stateDir, "bridge")} }

// VersionDir 是某个版本的目录。
func (l Layout) VersionDir(v string) string { return filepath.Join(l.Root, v) }

// ExePath 是某个版本桥的可执行文件。
func (l Layout) ExePath(v string) string { return filepath.Join(l.Root, v, ExeName) }

// CurrentExe 是 current 链接指向的桥的可执行文件（没有 / 链接异常 / 文件不在返回 ok=false）。
func (l Layout) CurrentExe() (exe, version string, ok bool) {
	v, ok := l.link(linkCurrent)
	if !ok {
		return "", "", false
	}
	exe = l.ExePath(v)
	if st, err := os.Stat(exe); err != nil || !st.Mode().IsRegular() {
		return "", v, false
	}
	return exe, v, true
}

// link 读 current / previous 链接指向的版本目录名；链接不存在、不是符号链接或指向的不是一个干净的版本目录名都返回 false。
func (l Layout) link(name string) (string, bool) {
	t, err := os.Readlink(filepath.Join(l.Root, name))
	if err != nil {
		return "", false
	}
	if t != filepath.Base(t) || !versionRe.MatchString(t) {
		return "", false
	}
	return t, true
}

// linkState 报告链接的状态：ok / missing / broken（有链接但目标不是干净的版本目录名或目录里没有可执行文件）。
func (l Layout) linkState(name string) (version, state string) {
	t, err := os.Readlink(filepath.Join(l.Root, name))
	if err != nil {
		return "", "missing"
	}
	v, ok := l.link(name)
	if !ok {
		return clipText(t, 40), "broken"
	}
	if st, err := os.Stat(l.ExePath(v)); err != nil || !st.Mode().IsRegular() {
		return v, "broken"
	}
	return v, "ok"
}

// setLink 原子地把链接指向版本目录（相对目标）：先在同目录建临时链接，再 rename 盖过去。
func (l Layout) setLink(name, version string) error {
	if !versionRe.MatchString(version) {
		return fmt.Errorf("版本目录名 %q 不合法", version)
	}
	tmp := filepath.Join(l.Root, fmt.Sprintf(".link-%s-%d", name, os.Getpid()))
	_ = os.Remove(tmp)
	if err := os.Symlink(version, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(l.Root, name)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Switch 把 current 指向 newVersion；原来的 current（若不同）变成 previous。返回原来的 current（可能为空）。
func (l Layout) Switch(newVersion string) (prev string, err error) {
	cur, _ := l.link(linkCurrent)
	if cur != "" && cur != newVersion {
		if err := l.setLink(linkPrevious, cur); err != nil {
			return cur, err
		}
	}
	if err := l.setLink(linkCurrent, newVersion); err != nil {
		return cur, err
	}
	return cur, nil
}

// Swap 对调 current 与 previous。没有可用的 previous 报 no_previous。
func (l Layout) Swap() (from, to string, err error) {
	cur, _ := l.link(linkCurrent)
	prev, ok := l.link(linkPrevious)
	if !ok {
		return cur, "", errf(CodeNoPrevious, "没有上一个版本可以回退")
	}
	if st, e := os.Stat(l.ExePath(prev)); e != nil || !st.Mode().IsRegular() {
		return cur, prev, errf(CodeNoPrevious, "上一个版本 %s 的文件已经不在了，没法回退", prev)
	}
	if err := l.setLink(linkCurrent, prev); err != nil {
		return cur, prev, wrapf(CodeLocalIO, err, "切换 current 失败：%v", err)
	}
	if cur != "" && cur != prev {
		if err := l.setLink(linkPrevious, cur); err != nil {
			return cur, prev, wrapf(CodeLocalIO, err, "回退已生效，但更新 previous 失败：%v", err)
		}
	}
	return cur, prev, nil
}

// Record 是 <版本>/.rm-installed.json：装的是什么、从哪来、凭什么信它。
type Record struct {
	Version        string   `json:"version"`
	Platform       string   `json:"platform"`
	ArchiveSHA256  string   `json:"archive_sha256"`
	ArchiveSize    int64    `json:"archive_size"`
	ExeSHA256      string   `json:"exe_sha256"`
	ExeSize        int64    `json:"exe_size"`
	ManifestSHA256 string   `json:"manifest_sha256"`
	SDKVersion     string   `json:"sdk_version,omitempty"`
	BridgeVersion  string   `json:"bridge_version,omitempty"`
	Source         string   `json:"source"`
	HashSources    []string `json:"hash_sources"`
	InstalledAt    string   `json:"installed_at"`
	ShimVersion    string   `json:"shim_version"`
}

func (l Layout) readRecord(version string) (Record, error) {
	b, err := os.ReadFile(filepath.Join(l.VersionDir(version), recordName))
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, err
	}
	return r, nil
}

func writeRecord(dir string, r Record) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, recordName), append(b, '\n'), 0o644)
}

// versions 列出布局里的版本目录（只认名字合规的目录），按版本从新到旧排。
func (l Layout) versions() []string {
	ents, err := os.ReadDir(l.Root)
	if err != nil {
		return nil
	}
	var vs []string
	for _, e := range ents {
		if e.IsDir() && versionRe.MatchString(e.Name()) {
			vs = append(vs, e.Name())
		}
	}
	sort.Slice(vs, func(i, j int) bool { return CompareVersions(vs[i], vs[j]) > 0 })
	return vs
}

// prune 删掉 keep 之外的版本目录，返回删掉的版本。
func (l Layout) prune(keep ...string) []string {
	keepSet := map[string]bool{}
	for _, k := range keep {
		if k != "" {
			keepSet[k] = true
		}
	}
	var gone []string
	for _, v := range l.versions() {
		if keepSet[v] {
			continue
		}
		if err := os.RemoveAll(l.VersionDir(v)); err == nil {
			gone = append(gone, v)
		}
	}
	return gone
}

// cleanStale 清掉超过 staleAge 的安装残留（<版本>.tmp、.check-*、.old-*、.dl 里的文件、.link-* 临时链接）。
func (l Layout) cleanStale(now time.Time) (removed int) {
	ents, err := os.ReadDir(l.Root)
	if err != nil {
		return 0
	}
	for _, e := range ents {
		name := e.Name()
		stale := strings.HasSuffix(name, ".tmp") || strings.HasPrefix(name, ".check-") ||
			strings.HasPrefix(name, ".old-") || strings.HasPrefix(name, ".link-")
		if name == downloadDir {
			sub, _ := os.ReadDir(filepath.Join(l.Root, name))
			for _, s := range sub {
				if old(s, now) {
					if os.RemoveAll(filepath.Join(l.Root, name, s.Name())) == nil {
						removed++
					}
				}
			}
			continue
		}
		if stale && old(e, now) {
			if os.RemoveAll(filepath.Join(l.Root, name)) == nil {
				removed++
			}
		}
	}
	return removed
}

func old(e os.DirEntry, now time.Time) bool {
	fi, err := e.Info()
	return err == nil && now.Sub(fi.ModTime()) > staleAge
}

func (l Layout) readLastSource() string {
	b, err := os.ReadFile(filepath.Join(l.Root, lastSourceName))
	if err != nil || len(b) > 64 {
		return ""
	}
	s := strings.TrimSpace(string(b))
	if !mirrorNameRe.MatchString(s) {
		return ""
	}
	return s
}

func (l Layout) writeLastSource(name string) {
	_ = os.WriteFile(filepath.Join(l.Root, lastSourceName), []byte(name+"\n"), 0o644)
}

// ensureRoot 建 <状态目录>/bridge（0700）。
func (l Layout) ensureRoot() error {
	if err := os.MkdirAll(l.Root, 0o700); err != nil {
		return wrapf(CodeLocalIO, err, "建不了桥的安装目录：%v", err)
	}
	return nil
}

// replaceDir 用 src 替换 dst：dst 已存在先挪到 .old-*（成功后删），保证 dst 要么是旧的完整目录、要么是新的完整目录。
func (l Layout) replaceDir(src, dst string) error {
	var oldPath string
	if _, err := os.Lstat(dst); err == nil {
		oldPath = filepath.Join(l.Root, fmt.Sprintf(".old-%s-%d", filepath.Base(dst), os.Getpid()))
		_ = os.RemoveAll(oldPath)
		if err := os.Rename(dst, oldPath); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		if oldPath != "" {
			_ = os.Rename(oldPath, dst) // 放回去
		}
		return err
	}
	if oldPath != "" {
		_ = os.RemoveAll(oldPath)
	}
	return nil
}
