package installer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// 分发目录里除了 Agent 本体，还有按名字白名单分发的其他几类文件（hook、SDK 垫片）。
// 它们的「列出 / 打开 / 校验和」共用同一份实现，只有白名单不同——这里把每一类描述成同一张表，
// 同一组断言对每一类都跑一遍：以后再加一类，只要往 families 里加一行。
type assetFamily struct {
	label     string
	valid     func(string) bool
	list      func(*Dist) []Asset
	available func(*Dist) bool
	open      func(*Dist, string) (*os.File, os.FileInfo, error)
	checksums func(*Dist) ([]byte, error)
	// 这一类允许的文件名（每个都应通过白名单），以及一个「别的类才有」的文件名。
	names []string
	other []string
}

var families = []assetFamily{
	{
		label:     "hook",
		valid:     ValidHookAssetName,
		list:      (*Dist).ListHooks,
		available: (*Dist).HooksAvailable,
		open:      (*Dist).OpenHook,
		checksums: (*Dist).HookChecksums,
		names: []string{
			"relaymesh-hook-linux-amd64", "relaymesh-hook-linux-arm64",
			"relaymesh-hook-darwin-amd64", "relaymesh-hook-darwin-arm64",
			"relaymesh-hook-windows-amd64.exe",
		},
		other: []string{"relaymesh-agent-linux-amd64", "relaymesh-sdk-agent-linux-amd64", "relaymesh-agent-android-universal.apk"},
	},
	{
		label:     "sdk-shim",
		valid:     ValidSDKShimAssetName,
		list:      (*Dist).ListSDKShims,
		available: (*Dist).SDKShimsAvailable,
		open:      (*Dist).OpenSDKShim,
		checksums: (*Dist).SDKShimChecksums,
		names: []string{
			"relaymesh-sdk-agent-linux-amd64", "relaymesh-sdk-agent-linux-arm64",
			"relaymesh-sdk-agent-darwin-amd64", "relaymesh-sdk-agent-darwin-arm64",
		},
		other: []string{
			"relaymesh-agent-linux-amd64", "relaymesh-hook-linux-amd64", "relaymesh-hook-windows-amd64.exe",
			"relaymesh-agent-windows-amd64.exe", "relaymesh-agent-android-arm64.apk",
		},
	},
	{
		label:     "android",
		valid:     ValidAndroidAssetName,
		list:      (*Dist).ListAndroid,
		available: (*Dist).AndroidAvailable,
		open:      (*Dist).OpenAndroid,
		checksums: (*Dist).AndroidChecksums,
		names:     []string{AndroidUniversalAPK, AndroidArm64APK},
		other: []string{
			"relaymesh-agent-linux-amd64", "relaymesh-agent-windows-amd64.exe", "relaymesh-hook-linux-amd64",
			"relaymesh-sdk-agent-linux-amd64",
		},
	},
}

// 垫片只在 Linux 与 macOS 上分发，不带扩展名：Windows、别的系统与架构、带扩展名的变体都不放行。
func TestSDKShimWhitelistIsExactlyLinuxAndDarwin(t *testing.T) {
	for _, n := range []string{
		"relaymesh-sdk-agent-windows-amd64", "relaymesh-sdk-agent-windows-amd64.exe", "relaymesh-sdk-agent-windows-arm64.exe",
		"relaymesh-sdk-agent-linux-amd64.exe", "relaymesh-sdk-agent-darwin-arm64.exe",
		"relaymesh-sdk-agent-freebsd-amd64", "relaymesh-sdk-agent-linux-386", "relaymesh-sdk-agent-linux-armv7",
		"relaymesh-sdk-agent-linux", "relaymesh-sdk-agent-amd64", "relaymesh-sdk-agent", "relaymesh-sdk-agent-",
		"relaymesh-sdk-agent-linux-amd64-extra", "xrelaymesh-sdk-agent-linux-amd64", " relaymesh-sdk-agent-linux-amd64",
		"relaymesh-sdk-agent-linux-amd64 ", "relaymesh-sdk-agent-Linux-amd64", "relaymesh-sdk-bridge-linux-amd64",
	} {
		if ValidSDKShimAssetName(n) {
			t.Errorf("不该放行 %q", n)
		}
	}
	for _, n := range []string{
		"relaymesh-sdk-agent-linux-amd64", "relaymesh-sdk-agent-linux-arm64",
		"relaymesh-sdk-agent-darwin-amd64", "relaymesh-sdk-agent-darwin-arm64",
	} {
		if !ValidSDKShimAssetName(n) {
			t.Errorf("应放行 %q", n)
		}
	}
}

// 垫片与 hook、Agent 共用一个分发目录（也共用校验和缓存）：同一目录里三类文件并存时互不串味。
func TestSDKShimListingIsIsolatedFromAgentAndHook(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "relaymesh-agent-linux-amd64", "agent")
	writeFile(t, dir, "relaymesh-hook-linux-amd64", "hook")
	writeFile(t, dir, "relaymesh-sdk-agent-linux-amd64", "shim")
	d := NewDist(dir)
	// 先让 hook 与 Agent 的校验和进缓存，再看垫片的校验文件里有没有它们。
	if _, err := d.HookChecksums(); err != nil {
		t.Fatal(err)
	}
	if got := assetNames(d.ListSDKShims()); len(got) != 1 || got[0] != "relaymesh-sdk-agent-linux-amd64" {
		t.Fatalf("垫片列表不对：%v", got)
	}
	if got := assetNames(d.List()); len(got) != 1 || got[0] != "relaymesh-agent-linux-amd64" {
		t.Fatalf("Agent 列表被垫片污染：%v", got)
	}
	if got := assetNames(d.ListHooks()); len(got) != 1 || got[0] != "relaymesh-hook-linux-amd64" {
		t.Fatalf("hook 列表被垫片污染：%v", got)
	}
	sums, err := d.SDKShimChecksums()
	if err != nil {
		t.Fatal(err)
	}
	if want := sha("shim") + "  relaymesh-sdk-agent-linux-amd64\n"; string(sums) != want {
		t.Fatalf("垫片校验文件应只含垫片：\n%q\nwant %q", sums, want)
	}
}

// 任何一类都不能放行的名字：路径穿越、别的文件、夹带控制字符、大小写变体、签名与备份文件。
var neverValidNames = []string{
	"", ".", "..", "../relaymesh-hook-linux-amd64", "a/relaymesh-hook-linux-amd64",
	"relaymesh-hook-linux-amd64/", "relaymesh-hook-linux-amd64\x00", "relaymesh-hook-linux-amd64\n",
	"RELAYMESH-HOOK-LINUX-AMD64", "Relaymesh-Hook-Linux-Amd64",
	"relaymesh-hook-linux-amd64.sig", "relaymesh-hook-linux-amd64.prev",
	"relaymesh-sdk-agent-linux-amd64.sig", "relaymesh-sdk-agent-linux-amd64.prev",
	"relaymesh-sdk-agent-linux-amd64\n", "..%2f", "%2e%2e", "checksums.txt", "VERSION", "REV",
	"relaymesh-agent-linux-amd64.sig", "evil.bin",
	"relaymesh-agent-android-universal.apk.sig", "relaymesh-agent-android-universal.apk.prev", "relaymesh-agent-android-arm64.apk.bak",
	"relaymesh-agent-android-universal.apk\n", "relaymesh-agent-android-universal.apk\x00", "../relaymesh-agent-android-universal.apk",
	"Relaymesh-Agent-Android-Universal.apk", "relaymesh-agent-android-universal.APK",
	"relaymesh-agent-android-x86_64.apk", "relaymesh-agent-android-armeabi-v7a.apk", "relaymesh-agent-android-arm.apk",
	"relaymesh-agent-android-universal.aab", "relaymesh-agent-android-universal", "relaymesh-agent-android-.apk",
}

func putFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func assetNames(as []Asset) []string {
	out := make([]string, 0, len(as))
	for _, a := range as {
		out = append(out, a.Name)
	}
	return out
}

func TestAssetFamiliesNeverAcceptDangerousNames(t *testing.T) {
	for _, fam := range families {
		for _, n := range neverValidNames {
			if fam.valid(n) {
				t.Errorf("%s：不该放行 %q", fam.label, n)
			}
		}
		for _, n := range fam.names {
			if !fam.valid(n) {
				t.Errorf("%s：应放行 %q", fam.label, n)
			}
		}
		for _, n := range fam.other {
			if fam.valid(n) {
				t.Errorf("%s：不该放行别的类的文件 %q", fam.label, n)
			}
		}
	}
}

// 目录里混着各类文件、签名、杂物、空文件、目录与符号链接：每一类只看见自己的、普通的、非空的文件。
func TestAssetFamiliesOnlySeeTheirOwnRegularNonEmptyFiles(t *testing.T) {
	for _, fam := range families {
		fam := fam
		t.Run(fam.label, func(t *testing.T) {
			dir := t.TempDir()
			// 这一类的合法文件：写内容各不相同，校验和才能区分；最后一个名字写成空文件，它不该被分发。
			want := map[string]string{}
			emptyName := fam.names[len(fam.names)-1]
			for i, n := range fam.names {
				if n == emptyName {
					putFile(t, filepath.Join(dir, n), "")
					continue
				}
				content := fam.label + "-payload-" + string(rune('A'+i))
				putFile(t, filepath.Join(dir, n), content)
				want[n] = content
			}
			// 别的类的文件、元数据、签名与杂物。
			for _, n := range fam.other {
				putFile(t, filepath.Join(dir, n), "other-family")
			}
			for _, n := range []string{"VERSION", "REV", "notes.txt", "relaymesh-agent-linux-amd64.sig"} {
				putFile(t, filepath.Join(dir, n), "x")
			}
			for _, n := range fam.names {
				putFile(t, filepath.Join(dir, n+".sig"), "sig")
			}
			d := NewDist(dir)

			got := fam.list(d)
			names := assetNames(got)
			wantNames := make([]string, 0, len(want))
			for n := range want {
				wantNames = append(wantNames, n)
			}
			sort.Strings(wantNames)
			if strings.Join(names, ",") != strings.Join(wantNames, ",") {
				t.Fatalf("列出的文件不对：\n got  %v\n want %v", names, wantNames)
			}
			if !sort.StringsAreSorted(names) {
				t.Errorf("应按文件名排序：%v", names)
			}
			if !fam.available(d) {
				t.Error("有文件时 available 应为 true")
			}
			for _, a := range got {
				if a.Size != int64(len(want[a.Name])) || a.ModTime.IsZero() {
					t.Errorf("%s 的 Size / ModTime 不对：%+v", a.Name, a)
				}
			}

			// 打开：只能打开白名单里的名字，内容必须是对应文件。
			for n, content := range want {
				f, st, err := fam.open(d, n)
				if err != nil {
					t.Fatalf("打开 %s：%v", n, err)
				}
				b, _ := io.ReadAll(f)
				_ = f.Close()
				if string(b) != content || st.Size() != int64(len(content)) {
					t.Errorf("%s 的内容不对：%q", n, b)
				}
			}
			for _, n := range append(append([]string{emptyName}, neverValidNames...), fam.other...) {
				if f, _, err := fam.open(d, n); !errors.Is(err, ErrNotFound) || f != nil {
					t.Errorf("打开 %q 应得到 ErrNotFound（空文件、非法名字与别的类的文件都不给），got %v", n, err)
				}
			}
			if _, _, err := fam.open(d, fam.names[0]+"-missing"); !errors.Is(err, ErrNotFound) {
				t.Errorf("不存在的文件应得到 ErrNotFound，got %v", err)
			}

			// 校验和：只含这一类的文件，逐行是「<sha256>  <文件名>」，与真实哈希一致。
			sums, err := fam.checksums(d)
			if err != nil {
				t.Fatalf("校验和：%v", err)
			}
			lines := strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n")
			if len(lines) != len(want) {
				t.Fatalf("校验和行数 %d，应为 %d：\n%s", len(lines), len(want), sums)
			}
			for _, line := range lines {
				parts := strings.SplitN(line, "  ", 2)
				if len(parts) != 2 {
					t.Fatalf("校验和行格式不对：%q", line)
				}
				content, ok := want[parts[1]]
				if !ok {
					t.Errorf("校验和里不该出现 %q", parts[1])
					continue
				}
				if parts[0] != sha(content) {
					t.Errorf("%s 的 SHA-256 不对：%s", parts[1], parts[0])
				}
			}
			if !strings.HasSuffix(string(sums), "\n") {
				t.Error("校验文件应以换行结尾（sha256sum 格式）")
			}
		})
	}
}

func TestAssetFamiliesSkipDirectoriesAndNonRegularFiles(t *testing.T) {
	for _, fam := range families {
		fam := fam
		t.Run(fam.label, func(t *testing.T) {
			dir := t.TempDir()
			name := fam.names[0]
			// 与合法文件同名的目录。
			if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
				t.Fatal(err)
			}
			// 指向目录的符号链接（合法名字）。
			if len(fam.names) > 1 {
				if err := os.Symlink(dir, filepath.Join(dir, fam.names[1])); err != nil {
					t.Fatal(err)
				}
			}
			// 悬空符号链接。
			if len(fam.names) > 2 {
				if err := os.Symlink(filepath.Join(dir, "does-not-exist"), filepath.Join(dir, fam.names[2])); err != nil {
					t.Fatal(err)
				}
			}
			d := NewDist(dir)
			if got := fam.list(d); len(got) != 0 {
				t.Fatalf("目录 / 目录链接 / 悬空链接都不该被列出：%v", assetNames(got))
			}
			if fam.available(d) {
				t.Error("没有可用文件时 available 应为 false")
			}
			for _, n := range fam.names[:min(3, len(fam.names))] {
				if _, _, err := fam.open(d, n); !errors.Is(err, ErrNotFound) {
					t.Errorf("%s 不是普通文件，应得到 ErrNotFound，got %v", n, err)
				}
			}
			if _, err := fam.checksums(d); !errors.Is(err, ErrNotFound) {
				t.Errorf("没有任何可分发文件时应得到 ErrNotFound，got %v", err)
			}
		})
	}
}

// 指向普通文件的符号链接是合法用法（部署方把 agent-dist 里的文件做成链接），文件本身要被列出、能打开、能算校验和。
func TestAssetFamiliesFollowSymlinksToRegularFiles(t *testing.T) {
	for _, fam := range families {
		fam := fam
		t.Run(fam.label, func(t *testing.T) {
			dir := t.TempDir()
			real := filepath.Join(t.TempDir(), "real-binary")
			putFile(t, real, "linked-payload")
			name := fam.names[0]
			if err := os.Symlink(real, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			d := NewDist(dir)
			if got := assetNames(fam.list(d)); len(got) != 1 || got[0] != name {
				t.Fatalf("链接到普通文件应被列出：%v", got)
			}
			f, _, err := fam.open(d, name)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(f)
			_ = f.Close()
			if string(b) != "linked-payload" {
				t.Errorf("内容不对：%q", b)
			}
			sums, err := fam.checksums(d)
			if err != nil || !strings.HasPrefix(string(sums), sha("linked-payload")+"  "+name) {
				t.Errorf("校验和不对：%q %v", sums, err)
			}
		})
	}
}

func TestAssetFamiliesWithNoDirectory(t *testing.T) {
	for _, fam := range families {
		fam := fam
		t.Run(fam.label, func(t *testing.T) {
			for label, d := range map[string]*Dist{
				"nil":   nil,
				"空路径":   NewDist(""),
				"目录不存在": NewDist(filepath.Join(t.TempDir(), "nope")),
				"空目录":   NewDist(t.TempDir()),
			} {
				if got := fam.list(d); len(got) != 0 {
					t.Errorf("%s：不该列出任何文件：%v", label, got)
				}
				if fam.available(d) {
					t.Errorf("%s：available 应为 false", label)
				}
				if _, _, err := fam.open(d, fam.names[0]); !errors.Is(err, ErrNotFound) {
					t.Errorf("%s：打开应得到 ErrNotFound，got %v", label, err)
				}
				if _, err := fam.checksums(d); !errors.Is(err, ErrNotFound) {
					t.Errorf("%s：校验和应得到 ErrNotFound，got %v", label, err)
				}
			}
		})
	}
}

// 校验和按（大小, 修改时间）缓存：文件被部署方替换后（内容与时间都变）必须算出新哈希，
// 文件消失后该条目也要从校验文件里去掉。
func TestAssetFamilyChecksumsFollowReplacedAndRemovedFiles(t *testing.T) {
	for _, fam := range families {
		fam := fam
		t.Run(fam.label, func(t *testing.T) {
			dir := t.TempDir()
			name := fam.names[0]
			path := filepath.Join(dir, name)
			putFile(t, path, "version-one")
			d := NewDist(dir)
			sums, err := fam.checksums(d)
			if err != nil || !strings.Contains(string(sums), sha("version-one")+"  "+name) {
				t.Fatalf("初次校验和不对：%q %v", sums, err)
			}
			// 同一个 Dist 看到替换后的文件（长度不同、时间更晚）。
			putFile(t, path, "version-two-longer")
			later := time.Now().Add(2 * time.Second)
			if err := os.Chtimes(path, later, later); err != nil {
				t.Fatal(err)
			}
			sums, err = fam.checksums(d)
			if err != nil || !strings.Contains(string(sums), sha("version-two-longer")+"  "+name) || strings.Contains(string(sums), sha("version-one")) {
				t.Fatalf("文件被替换后应算出新哈希：%q %v", sums, err)
			}
			// 大小相同、只有时间变：也要重算，不能把旧哈希发出去。
			putFile(t, path, "version-TWO-longer")
			later = later.Add(2 * time.Second)
			if err := os.Chtimes(path, later, later); err != nil {
				t.Fatal(err)
			}
			sums, err = fam.checksums(d)
			if err != nil || !strings.Contains(string(sums), sha("version-TWO-longer")+"  "+name) {
				t.Fatalf("同大小替换也应算出新哈希：%q %v", sums, err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if _, err := fam.checksums(d); !errors.Is(err, ErrNotFound) {
				t.Errorf("文件被删后应得到 ErrNotFound，got %v", err)
			}
		})
	}
}
