package bridgeinst

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// 官方压缩包的结构（2026-12-08 对 v1.5.5 linux-x64 真实下载核对）：
//
//	bin/cursor-sdk-bridge      122407088 字节，0755，桥的可执行文件
//	manifest.json              337 字节
//	proto/sdk/v1/*.proto       七个协议说明文件（用不到）
//
// 只取前两项；其余条目一律跳过。包里出现符号链接 / 硬链接 / 设备文件 / 管道、绝对路径、`..`、反斜杠或 NUL，整包拒绝（unpack_unsafe）；
// 权限强制 0755 / 0644，不信包里的模式位；解压出来的总量（含被跳过的条目）有上限，防「压缩炸弹」。
const (
	entryExe      = "bin/cursor-sdk-bridge"
	entryManifest = "manifest.json"
	// ExeName 是桥的可执行文件装好之后的名字（装在 <版本>/ 下，不再带 bin/）。
	ExeName          = "cursor-sdk-bridge"
	manifestFileName = "manifest.json"
	maxManifestBytes = 64 << 10
)

// Manifest 是包里 manifest.json 的内容（只列用到的字段；未知字段忽略）。
type Manifest struct {
	BridgeVersion string `json:"bridgeVersion"`
	SDKVersion    string `json:"sdkVersion"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	Entrypoint    string `json:"entrypoint"`
	Protocol      string `json:"protocol"`
	Distribution  string `json:"distribution"`
	Runtime       string `json:"runtime"`
	SourceCommit  string `json:"sourceCommit"`
	BridgeCommit  string `json:"bridgeCommit"`
}

// Unpacked 是解包结果。
type Unpacked struct {
	ExeSHA256      string
	ExeSize        int64
	ManifestSHA256 string
	Manifest       Manifest
}

// errUnpackedTooLarge：解压出来的总量超过上限。
var errUnpackedTooLarge = errors.New("解压总量超过上限")

// limitedReader 数一数读出来的总字节数（含被跳过的条目），超过上限就报错。
type limitedReader struct {
	r io.Reader
	n int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errUnpackedTooLarge
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	return n, err
}

// safeEntryName 校验并规范条目名：返回清理后的相对路径，不安全返回 false。
func safeEntryName(name string) (string, bool) {
	if name == "" || strings.ContainsAny(name, "\x00\\") || strings.HasPrefix(name, "/") {
		return "", false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", false
		}
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", false
	}
	return clean, true
}

// unpack 把 archive 里的两个条目解到 dstDir（必须是新建的空目录）：<dstDir>/cursor-sdk-bridge 与 <dstDir>/manifest.json。
func (c Config) unpack(archive, dstDir string, plat Platform) (Unpacked, error) {
	var out Unpacked
	f, err := os.Open(archive)
	if err != nil {
		return out, wrapf(CodeLocalIO, err, "打不开下载好的压缩包：%v", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return out, errf(CodeBadPackage, "压缩包不是有效的 gzip 文件")
	}
	defer gz.Close()
	lr := &limitedReader{r: gz, n: c.MaxUnpacked + 1}
	tr := tar.NewReader(lr)

	seenExe, seenManifest := false, false
	var manifestBytes []byte
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, errUnpackedTooLarge) {
				return out, errf(CodeTooLarge, "压缩包解开后超过 %d MB 的上限，拒绝", c.MaxUnpacked>>20)
			}
			return out, errf(CodeBadPackage, "压缩包的 tar 结构读不下去（%v）", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		clean, ok := safeEntryName(hdr.Name)
		if !ok {
			return out, errf(CodeUnpackUnsafe, "压缩包里有不安全的条目名（绝对路径、.. 或特殊字符），拒绝整包")
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return out, errf(CodeUnpackUnsafe, "压缩包里有不允许的条目类型（符号链接 / 硬链接 / 设备 / 管道等），拒绝整包")
		}
		switch clean {
		case entryExe:
			if seenExe {
				return out, errf(CodeUnpackUnsafe, "压缩包里 %s 出现了不止一次，拒绝整包", entryExe)
			}
			seenExe = true
			if hdr.Size <= 0 || hdr.Size > c.MaxUnpacked {
				return out, errf(CodeTooLarge, "桥的可执行文件大小 %d 字节不合理，拒绝", hdr.Size)
			}
			sum, err := writeExe(filepath.Join(dstDir, ExeName), tr, hdr.Size)
			if err != nil {
				if errors.Is(err, errUnpackedTooLarge) {
					return out, errf(CodeTooLarge, "压缩包解开后超过 %d MB 的上限，拒绝", c.MaxUnpacked>>20)
				}
				return out, wrapf(CodeBadPackage, err, "解出桥的可执行文件失败：%v", err)
			}
			out.ExeSHA256, out.ExeSize = sum, hdr.Size
		case entryManifest:
			if seenManifest {
				return out, errf(CodeUnpackUnsafe, "压缩包里 %s 出现了不止一次，拒绝整包", entryManifest)
			}
			seenManifest = true
			if hdr.Size <= 0 || hdr.Size > maxManifestBytes {
				return out, errf(CodeBadPackage, "manifest.json 大小 %d 字节不合理", hdr.Size)
			}
			manifestBytes, err = io.ReadAll(io.LimitReader(tr, hdr.Size))
			if err != nil {
				return out, errf(CodeBadPackage, "读 manifest.json 失败（%v）", err)
			}
		}
	}
	if !seenExe || !seenManifest {
		return out, errf(CodeBadPackage, "压缩包里缺少 %s 或 %s：不是预期的官方包结构", entryExe, entryManifest)
	}
	var m Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return out, errf(CodeBadPackage, "manifest.json 不是有效的 JSON")
	}
	if err := checkManifest(m, plat); err != nil {
		return out, err
	}
	if err := os.WriteFile(filepath.Join(dstDir, manifestFileName), manifestBytes, 0o644); err != nil {
		return out, wrapf(CodeLocalIO, err, "写 manifest.json 失败：%v", err)
	}
	sum := sha256.Sum256(manifestBytes)
	out.ManifestSHA256 = hex.EncodeToString(sum[:])
	out.Manifest = m
	return out, nil
}

// checkManifest 核对 manifest.json 与预期一致：入口、协议、发行形态、平台。
func checkManifest(m Manifest, plat Platform) error {
	osName, arch := plat.ManifestOSArch()
	switch {
	case m.Entrypoint != entryExe:
		return errf(CodeBadPackage, "manifest.json 的入口是 %q，预期 %q", clipText(m.Entrypoint, 60), entryExe)
	case m.Protocol != "sdk.v1":
		return errf(CodeBadPackage, "manifest.json 的协议是 %q，垫片只认 sdk.v1", clipText(m.Protocol, 30))
	case m.Distribution != "standalone":
		return errf(CodeBadPackage, "manifest.json 的发行形态是 %q，预期 standalone", clipText(m.Distribution, 30))
	case m.OS != osName || m.Arch != arch:
		return errf(CodeBadPackage, "manifest.json 的平台是 %s/%s，这台主机是 %s/%s：下错了平台的包", clipText(m.OS, 20), clipText(m.Arch, 20), osName, arch)
	case strings.TrimSpace(m.BridgeVersion) == "":
		return errf(CodeBadPackage, "manifest.json 没有 bridgeVersion")
	}
	return nil
}

// writeExe 把条目的 size 个字节写成 0755 的新文件，边写边算 SHA-256。目标已存在就失败（O_EXCL）。
func writeExe(dst string, r io.Reader, size int64) (string, error) {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, size))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		_ = os.Remove(dst)
		return "", err
	}
	if err := os.Chmod(dst, 0o755); err != nil { // 不信 umask
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
