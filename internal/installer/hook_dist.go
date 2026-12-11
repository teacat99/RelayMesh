package installer

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var hookAssetRe = regexp.MustCompile(`^relaymesh-hook-(linux|darwin|windows)-(amd64|arm64)(\.exe)?$`)

// ValidHookAssetName 判断 name 是否是允许分发的 hook 二进制文件名。
func ValidHookAssetName(name string) bool { return hookAssetRe.MatchString(name) }

// 分发目录里除了 Agent 本体，还放着另外几类「按名字白名单分发」的文件（hook、SDK 垫片）。
// 它们的列出 / 打开 / 校验和完全一样，只有「哪些名字算数」不同，所以共用下面三个以白名单正则为参数的实现：
// 目录里正则之外的文件一律不对外提供，也不会出现在校验文件里。

// listMatching 列出目录里文件名通过 re 的、非空的普通文件（按名字排序）。目录不存在或不可读时返回空。
func (d *Dist) listMatching(re *regexp.Regexp) []Asset {
	if d == nil || d.dir == "" {
		return nil
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return nil
	}
	var out []Asset
	for _, e := range entries {
		if !re.MatchString(e.Name()) {
			continue
		}
		st, err := os.Stat(filepath.Join(d.dir, e.Name()))
		if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			continue
		}
		out = append(out, Asset{Name: e.Name(), Size: st.Size(), ModTime: st.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// openMatching 打开一个文件名通过 re 的文件；名字不合法、不存在、不是普通文件或是空文件都返回 ErrNotFound。
func (d *Dist) openMatching(re *regexp.Regexp, name string) (*os.File, fs.FileInfo, error) {
	if d == nil || d.dir == "" || !re.MatchString(name) {
		return nil, nil, ErrNotFound
	}
	f, err := os.Open(filepath.Join(d.dir, name))
	if err != nil {
		return nil, nil, ErrNotFound
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		_ = f.Close()
		return nil, nil, ErrNotFound
	}
	return f, st, nil
}

// checksumsMatching 生成只含 re 所指那一类文件的 checksums.txt（sha256sum 格式）。
// 哈希按（大小, 修改时间）缓存：部署方替换文件后无需重启服务端；没有任何可分发文件时返回 ErrNotFound。
func (d *Dist) checksumsMatching(re *regexp.Regexp) ([]byte, error) {
	assets := d.listMatching(re)
	if len(assets) == 0 {
		return nil, ErrNotFound
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var b strings.Builder
	for _, a := range assets {
		if cached, ok := d.sums[a.Name]; ok && cached.size == a.Size && cached.mtime.Equal(a.ModTime) {
			b.WriteString(cached.hex + "  " + a.Name + "\n")
			continue
		}
		sum, err := hashFile(filepath.Join(d.dir, a.Name))
		if err != nil {
			delete(d.sums, a.Name)
			continue
		}
		d.sums[a.Name] = sumEntry{size: a.Size, mtime: a.ModTime, hex: sum}
		b.WriteString(sum + "  " + a.Name + "\n")
	}
	if b.Len() == 0 {
		return nil, ErrNotFound
	}
	return []byte(b.String()), nil
}

// ListHooks 列出目录里可分发的 hook 二进制。
func (d *Dist) ListHooks() []Asset { return d.listMatching(hookAssetRe) }

// HooksAvailable 判断是否有 hook 二进制可分发。
func (d *Dist) HooksAvailable() bool { return len(d.ListHooks()) > 0 }

// OpenHook 打开 hook 二进制。
func (d *Dist) OpenHook(name string) (*os.File, fs.FileInfo, error) {
	return d.openMatching(hookAssetRe, name)
}

// HookChecksums 只包含 hook 二进制的 checksums.txt。
func (d *Dist) HookChecksums() ([]byte, error) { return d.checksumsMatching(hookAssetRe) }
