package archive

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// 这个文件是压缩包的「读」侧：把 zip 文件或解开后的目录统一成 pkgReader，供校验与合并使用。
// 以后的 import-archive 读包也走这里。

// maxZipEntryBytes 是读一个文件时的上限，防止畸形压缩包把内存撑爆。
const maxZipEntryBytes = 2 << 30

// pkgReader 是一个已经打开的压缩包（zip 或目录）的只读视图。
type pkgReader interface {
	// Names 是包里所有文件的名字（不含目录），升序。名字是压缩包里的原始写法，不保证合法——校验会检查。
	Names() []string
	// Read 读一个文件的全部内容；name 必须是 Names 里的。
	Read(name string) ([]byte, error)
}

type zipPkg struct {
	byName map[string]*zip.File
	names  []string
}

func openZipPkg(r io.ReaderAt, size int64) (pkgReader, []Problem) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, []Problem{{Reason: "不是有效的 zip：" + err.Error()}}
	}
	z := &zipPkg{byName: make(map[string]*zip.File, len(zr.File))}
	for _, f := range zr.File {
		if _, dup := z.byName[f.Name]; dup {
			return nil, []Problem{{Path: f.Name, Reason: "压缩包里同名文件出现了两次"}}
		}
		z.byName[f.Name] = f
		z.names = append(z.names, f.Name)
	}
	sort.Strings(z.names)
	return z, nil
}

func (z *zipPkg) Names() []string { return z.names }

func (z *zipPkg) Read(name string) ([]byte, error) {
	f, ok := z.byName[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if f.UncompressedSize64 > maxZipEntryBytes {
		return nil, fmt.Errorf("文件过大（%d 字节）", f.UncompressedSize64)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("无法打开：%w", err)
	}
	defer rc.Close()
	return readCapped(rc)
}

func readCapped(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxZipEntryBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取失败：%w", err)
	}
	if int64(len(data)) > maxZipEntryBytes {
		return nil, errors.New("文件过大")
	}
	return data, nil
}

type dirPkg struct {
	root  string
	names []string
	set   map[string]bool
}

func openDirPkg(root string) (pkgReader, []Problem) {
	st, err := os.Stat(root)
	if err != nil {
		return nil, []Problem{{Reason: "无法打开目录：" + err.Error()}}
	}
	if !st.IsDir() {
		return nil, []Problem{{Reason: "不是目录"}}
	}
	d := &dirPkg{root: root, set: map[string]bool{}}
	var probs []Problem
	err = filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if !de.Type().IsRegular() {
			probs = append(probs, Problem{Path: name, Reason: "不是普通文件（归档里不允许符号链接、设备等）"})
			return nil
		}
		d.names = append(d.names, name)
		d.set[name] = true
		return nil
	})
	if err != nil {
		return nil, []Problem{{Reason: "遍历目录失败：" + err.Error()}}
	}
	sort.Strings(d.names)
	return d, probs
}

func (d *dirPkg) Names() []string { return d.names }

func (d *dirPkg) Read(name string) ([]byte, error) {
	if !d.set[name] {
		return nil, fs.ErrNotExist
	}
	f, err := os.Open(filepath.Join(d.root, filepath.FromSlash(name)))
	if err != nil {
		return nil, fmt.Errorf("无法打开：%w", err)
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > maxZipEntryBytes {
		return nil, fmt.Errorf("文件过大（%d 字节）", st.Size())
	}
	return readCapped(f)
}

// Package 是一个读进来的压缩包：zip 文件，或者解开 / 合并出来的目录。
type Package struct {
	Path string
	// Manifest 与 ManifestRaw 在清单读得出来时才有；ManifestSHA256 是 manifest.json 原始字节的 SHA-256。
	Manifest       *Manifest
	ManifestRaw    []byte
	ManifestSHA256 string
	pr             pkgReader
	closer         io.Closer
}

// OpenPackage 打开一个压缩包（zip 文件或目录）并核对它。返回的问题清单为空才说明包是完整的；
// 即使有问题，清单读得出来时也会返回 Package（方便把「是哪个包、出了什么问题」说清楚）。
// 打不开（文件不存在等）返回 error。调用方负责 Close。
func OpenPackage(path string) (*Package, []Problem, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	pkg := &Package{Path: path}
	var probs []Problem
	if st.IsDir() {
		pkg.pr, probs = openDirPkg(path)
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, err
		}
		pkg.closer = f
		pkg.pr, probs = openZipPkg(f, st.Size())
	}
	if pkg.pr == nil {
		pkg.Close()
		return nil, probs, nil
	}
	m, raw, vp := verifyPackage(pkg.pr)
	pkg.Manifest, pkg.ManifestRaw = m, raw
	if raw != nil {
		sum := sha256.Sum256(raw)
		pkg.ManifestSHA256 = hex.EncodeToString(sum[:])
	}
	probs = append(probs, vp...)
	return pkg, probs, nil
}

// Close 释放底层文件。
func (p *Package) Close() error {
	if p.closer != nil {
		c := p.closer
		p.closer = nil
		return c.Close()
	}
	return nil
}

// Names 是包里的文件名（不含目录）。
func (p *Package) Names() []string { return p.pr.Names() }

// Read 读包里的一个文件。
func (p *Package) Read(name string) ([]byte, error) { return p.pr.Read(name) }
