package bridgeinst

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func smallConfig() Config {
	c := Config{MaxUnpacked: 1 << 20}.withDefaults()
	return c
}

func okEntries(exe []byte) []tent {
	return []tent{
		{name: "bin/cursor-sdk-bridge", data: exe, mode: 0o755},
		{name: "manifest.json", data: manifestJSON(HostPlatform(), "9.9.9", nil)},
	}
}

func TestUnpackGood(t *testing.T) {
	exe := []byte("#!/bin/sh\necho fake bridge\n")
	arch := makeTGZ(t, append(okEntries(exe),
		tent{name: "proto/sdk/v1/a.proto", data: []byte("x")},
		tent{name: "proto/sdk/v1/b.proto", data: []byte("y")},
	))
	dst := t.TempDir()
	up, err := smallConfig().unpack(writeTemp(t, arch), dst, HostPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if up.ExeSHA256 != sha256Hex(exe) || up.ExeSize != int64(len(exe)) {
		t.Errorf("可执行文件的哈希 / 大小不对：%+v", up)
	}
	if up.Manifest.SDKVersion != "9.9.9" || up.Manifest.BridgeVersion != "1.0.0" || up.ManifestSHA256 == "" {
		t.Errorf("manifest 没解对：%+v", up)
	}
	st, err := os.Stat(filepath.Join(dst, ExeName))
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("可执行文件应当是 0755：%v %v", st, err)
	}
	if st, err := os.Stat(filepath.Join(dst, manifestFileName)); err != nil || st.Mode().Perm() != 0o644 {
		t.Errorf("manifest.json 应当是 0644：%v %v", st, err)
	}
	ents, _ := os.ReadDir(dst)
	if len(ents) != 2 {
		t.Errorf("只该解出两个文件，实际 %d 个：%v", len(ents), ents)
	}
}

func TestUnpackIgnoresModeBitsInArchive(t *testing.T) {
	// 包里把可执行文件标成 0777 + setuid：落盘一律 0755。
	arch := makeTGZ(t, []tent{
		{name: "bin/cursor-sdk-bridge", data: []byte("x"), mode: 0o4777},
		{name: "manifest.json", data: manifestJSON(HostPlatform(), "9.9.9", nil), mode: 0o666},
	})
	dst := t.TempDir()
	if _, err := smallConfig().unpack(writeTemp(t, arch), dst, HostPlatform()); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(dst, ExeName)); st.Mode() != 0o755 {
		t.Errorf("权限应当强制为 0755，得到 %v", st.Mode())
	}
	if st, _ := os.Stat(filepath.Join(dst, manifestFileName)); st.Mode() != 0o644 {
		t.Errorf("权限应当强制为 0644，得到 %v", st.Mode())
	}
}

func TestUnpackRejectsUnsafeEntries(t *testing.T) {
	good := okEntries([]byte("x"))
	cases := map[string][]tent{
		"路径穿越":         {{name: "../evil", data: []byte("x")}},
		"深层穿越":         {{name: "bin/../../evil", data: []byte("x")}},
		"绝对路径":         {{name: "/etc/cron.d/evil", data: []byte("x")}},
		"反斜杠":          {{name: `bin\cursor-sdk-bridge`, data: []byte("x")}},
		"符号链接":         {{name: "proto/link", typ: tar.TypeSymlink, link: "/etc/passwd"}},
		"符号链接冒充入口":     {{name: "bin/cursor-sdk-bridge", typ: tar.TypeSymlink, link: "/bin/sh"}},
		"硬链接":          {{name: "proto/hard", typ: tar.TypeLink, link: "bin/cursor-sdk-bridge"}},
		"字符设备":         {{name: "proto/null", typ: tar.TypeChar}},
		"块设备":          {{name: "proto/disk", typ: tar.TypeBlock}},
		"管道":           {{name: "proto/fifo", typ: tar.TypeFifo}},
		"重复的入口":        {{name: "bin/cursor-sdk-bridge", data: []byte("y")}},
		"重复的 manifest": {{name: "manifest.json", data: manifestJSON(HostPlatform(), "9.9.9", nil)}},
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			arch := makeTGZ(t, append(append([]tent{}, good...), extra...))
			dst := t.TempDir()
			_, err := smallConfig().unpack(writeTemp(t, arch), dst, HostPlatform())
			if CodeOf(err) != CodeUnpackUnsafe {
				t.Fatalf("应当 unpack_unsafe，得到 %v", err)
			}
		})
	}
	// 即使危险条目排在合法入口之前，也要整包拒绝。
	arch := makeTGZ(t, append([]tent{{name: "../evil", data: []byte("x")}}, good...))
	if _, err := smallConfig().unpack(writeTemp(t, arch), t.TempDir(), HostPlatform()); CodeOf(err) != CodeUnpackUnsafe {
		t.Errorf("危险条目在前也该拒绝：%v", err)
	}
}

func TestUnpackNeverWritesOutsideDst(t *testing.T) {
	base := t.TempDir()
	dst := filepath.Join(base, "dst")
	if err := os.Mkdir(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	arch := makeTGZ(t, append([]tent{{name: "../escaped.txt", data: []byte("pwned")}}, okEntries([]byte("x"))...))
	_, _ = smallConfig().unpack(writeTemp(t, arch), dst, HostPlatform())
	if _, err := os.Stat(filepath.Join(base, "escaped.txt")); err == nil {
		t.Fatal("解包写到了目标目录之外")
	}
}

func TestUnpackStructureErrors(t *testing.T) {
	c := smallConfig()
	exe := []byte("x")
	missingManifest := makeTGZ(t, okEntries(exe)[:1])
	missingExe := makeTGZ(t, okEntries(exe)[1:])
	for name, data := range map[string][]byte{
		"缺 manifest": missingManifest,
		"缺入口":        missingExe,
		"不是 gzip":    []byte("this is not gzip data at all"),
		"空文件":        {},
	} {
		if _, err := c.unpack(writeTemp(t, data), t.TempDir(), HostPlatform()); CodeOf(err) != CodeBadPackage {
			t.Errorf("%s：应当 bad_package，得到 %v", name, err)
		}
	}
	// 截断的 gzip。
	whole := makeTGZ(t, okEntries(bytes.Repeat([]byte("abcdefgh"), 4096)))
	if _, err := c.unpack(writeTemp(t, whole[:len(whole)/2]), t.TempDir(), HostPlatform()); CodeOf(err) != CodeBadPackage {
		t.Errorf("截断的包应当 bad_package，得到 %v", err)
	}
	if _, err := c.unpack(filepath.Join(t.TempDir(), "nope"), t.TempDir(), HostPlatform()); CodeOf(err) != CodeLocalIO {
		t.Errorf("文件不存在应当 local_io_error，得到 %v", err)
	}
	// 零字节的入口不合理。
	zero := makeTGZ(t, []tent{{name: "bin/cursor-sdk-bridge", data: nil, mode: 0o755}, okEntries(exe)[1]})
	if _, err := c.unpack(writeTemp(t, zero), t.TempDir(), HostPlatform()); err == nil {
		t.Error("零字节的可执行文件应当拒绝")
	}
}

func TestUnpackSizeLimits(t *testing.T) {
	c := smallConfig() // 上限 1 MB
	big := bytes.Repeat([]byte{0}, 2<<20)
	// 入口自己超限。
	arch := makeTGZ(t, okEntries(big))
	if _, err := c.unpack(writeTemp(t, arch), t.TempDir(), HostPlatform()); CodeOf(err) != CodeTooLarge {
		t.Errorf("入口超限应当 too_large，得到 %v", err)
	}
	// 压缩炸弹：被跳过的条目解开后很大（压缩后只有几 KB），总量照样要数。
	bomb := makeTGZ(t, append([]tent{{name: "proto/bomb.bin", data: big}}, okEntries([]byte("x"))...))
	if len(bomb) > 64<<10 {
		t.Fatalf("测试前提不成立：炸弹压缩后应当很小，实际 %d", len(bomb))
	}
	if _, err := c.unpack(writeTemp(t, bomb), t.TempDir(), HostPlatform()); CodeOf(err) != CodeTooLarge {
		t.Errorf("压缩炸弹应当 too_large，得到 %v", err)
	}
	// 多个小条目加起来超限。
	var many []tent
	for i := 0; i < 20; i++ {
		many = append(many, tent{name: "proto/p" + string(rune('a'+i)) + ".bin", data: bytes.Repeat([]byte{1}, 100<<10)})
	}
	if _, err := c.unpack(writeTemp(t, makeTGZ(t, append(many, okEntries([]byte("x"))...))), t.TempDir(), HostPlatform()); CodeOf(err) != CodeTooLarge {
		t.Errorf("总量超限应当 too_large，得到 %v", err)
	}
	// 超大 manifest。
	huge := makeTGZ(t, []tent{okEntries([]byte("x"))[0], {name: "manifest.json", data: bytes.Repeat([]byte("a"), maxManifestBytes+1)}})
	if _, err := c.unpack(writeTemp(t, huge), t.TempDir(), HostPlatform()); CodeOf(err) != CodeBadPackage {
		t.Errorf("超大 manifest 应当 bad_package，得到 %v", err)
	}
}

func TestUnpackManifestChecks(t *testing.T) {
	c := smallConfig()
	mk := func(mutate func(map[string]any)) []byte {
		return makeTGZ(t, []tent{okEntries([]byte("x"))[0], {name: "manifest.json", data: manifestJSON(HostPlatform(), "9.9.9", mutate)}})
	}
	cases := map[string]func(map[string]any){
		"平台不对":            func(m map[string]any) { m["os"] = "windows" },
		"架构不对":            func(m map[string]any) { m["arch"] = "riscv64" },
		"协议不对":            func(m map[string]any) { m["protocol"] = "sdk.v2" },
		"入口不对":            func(m map[string]any) { m["entrypoint"] = "bin/other" },
		"发行形态不对":          func(m map[string]any) { m["distribution"] = "npm" },
		"缺 bridgeVersion": func(m map[string]any) { delete(m, "bridgeVersion") },
	}
	for name, mutate := range cases {
		if _, err := c.unpack(writeTemp(t, mk(mutate)), t.TempDir(), HostPlatform()); CodeOf(err) != CodeBadPackage {
			t.Errorf("%s：应当 bad_package，得到 %v", name, err)
		}
	}
	bad := makeTGZ(t, []tent{okEntries([]byte("x"))[0], {name: "manifest.json", data: []byte("{not json")}})
	if _, err := c.unpack(writeTemp(t, bad), t.TempDir(), HostPlatform()); CodeOf(err) != CodeBadPackage {
		t.Errorf("manifest 不是 JSON 应当 bad_package，得到 %v", err)
	}
	// 平台是别的机器的：同一个包在另一个平台上就是「下错了」。
	if _, err := c.unpack(writeTemp(t, mk(nil)), t.TempDir(), Platform{"darwin", "arm64"}); HostPlatform() != (Platform{"darwin", "arm64"}) && CodeOf(err) != CodeBadPackage {
		t.Errorf("下错平台的包应当 bad_package，得到 %v", err)
	}
	// 未知字段不影响。
	extra := mk(func(m map[string]any) { m["futureField"] = "x" })
	if _, err := c.unpack(writeTemp(t, extra), t.TempDir(), HostPlatform()); err != nil {
		t.Errorf("manifest 多出未知字段不该失败：%v", err)
	}
}

func TestSafeEntryName(t *testing.T) {
	for in, want := range map[string]string{
		"bin/cursor-sdk-bridge": "bin/cursor-sdk-bridge", "./bin/cursor-sdk-bridge": "bin/cursor-sdk-bridge",
		"manifest.json": "manifest.json", "bin//cursor-sdk-bridge": "bin/cursor-sdk-bridge", "proto/sdk/v1/x.proto": "proto/sdk/v1/x.proto",
	} {
		got, ok := safeEntryName(in)
		if !ok || got != want {
			t.Errorf("safeEntryName(%q) = %q, %v；想要 %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "..", "../x", "a/../../x", "/abs", "a\\b", "a\x00b", "bin/..", strings.Repeat("../", 3) + "etc"} {
		if _, ok := safeEntryName(bad); ok {
			t.Errorf("safeEntryName(%q) 应当拒绝", bad)
		}
	}
}
