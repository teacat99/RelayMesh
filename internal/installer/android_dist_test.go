package installer

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Android 安装包只有两个固定的名字：通用包（arm64-v8a + x86_64）与 arm64 精简包。32 位 ARM、x86_64 单包、
// 带版本号的文件名、别的扩展名（aab、签名、备份）一律不放行——放行了就等于允许把目录里别的东西当 APK 发出去。
func TestAndroidWhitelistIsExactlyUniversalAndArm64(t *testing.T) {
	for _, n := range []string{AndroidUniversalAPK, AndroidArm64APK} {
		if !ValidAndroidAssetName(n) {
			t.Errorf("应放行 %q", n)
		}
	}
	for _, n := range []string{
		"relaymesh-agent-android-x86_64.apk", "relaymesh-agent-android-armeabi-v7a.apk", "relaymesh-agent-android-arm.apk",
		"relaymesh-agent-android-arm64-v8a.apk", "relaymesh-agent-android-universal-v2.2.0.apk", "relaymesh-agent-android.apk",
		"relaymesh-agent-android-universal.apk.sig", "relaymesh-agent-android-universal.aab", "relaymesh-agent-android-universal.APK",
		"relaymesh-agent-android-universal.apk ", " relaymesh-agent-android-universal.apk", "app-debug.apk", "app-release-unsigned.apk",
		"xrelaymesh-agent-android-universal.apk", "relaymesh-agent-android-universal.apk.zip",
	} {
		if ValidAndroidAssetName(n) {
			t.Errorf("不该放行 %q", n)
		}
	}
}

// Android 包与 Agent 二进制共用一个目录，但绝不串味：Agent 的白名单与列表看不见 APK，APK 的列表看不见 Agent。
func TestAndroidApkIsInvisibleToTheAgentFamily(t *testing.T) {
	for _, n := range []string{AndroidUniversalAPK, AndroidArm64APK} {
		if ValidAssetName(n) {
			t.Errorf("Agent 的白名单不该放行 APK %q", n)
		}
	}
	dir := t.TempDir()
	writeFile(t, dir, "relaymesh-agent-linux-amd64", "agent")
	writeFile(t, dir, AndroidUniversalAPK, "apk-universal")
	d := NewDist(dir)
	if got := assetNames(d.List()); len(got) != 1 || got[0] != "relaymesh-agent-linux-amd64" {
		t.Fatalf("Agent 列表被 APK 污染：%v", got)
	}
	sums, err := d.Checksums()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sums), "android") {
		t.Fatalf("Agent 的 checksums.txt 里不该有 APK（安装脚本按名字查，APK 的校验和另走 /status）：\n%s", sums)
	}
	if want := sha("agent") + "  relaymesh-agent-linux-amd64\n"; string(sums) != want {
		t.Fatalf("Agent 的校验文件应只含 Agent：\n%q\nwant %q", sums, want)
	}
	if got := assetNames(d.ListAndroid()); len(got) != 1 || got[0] != AndroidUniversalAPK {
		t.Fatalf("APK 列表被 Agent 污染：%v", got)
	}
}

func TestAndroidABIs(t *testing.T) {
	cases := map[string][]string{
		AndroidUniversalAPK:               {"arm64-v8a", "x86_64"},
		AndroidArm64APK:                   {"arm64-v8a"},
		"relaymesh-agent-android-arm.apk": nil,
		"":                                nil,
	}
	for name, want := range cases {
		if got := AndroidABIs(name); !reflect.DeepEqual(got, want) {
			t.Errorf("AndroidABIs(%q) = %v，想要 %v", name, got, want)
		}
	}
}

// AndroidAssets 给 /status 用：每个包带真实的大小与 SHA-256 与适用的架构，按文件名排序；空文件、杂物不出现；
// 文件被替换后下一次调用就是新哈希（与校验文件共用按大小 + 修改时间的缓存）。
func TestAndroidAssetsCarrySizeChecksumAndABIs(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, AndroidUniversalAPK, "universal-apk-bytes")
	writeFile(t, dir, AndroidArm64APK, "arm64-apk-bytes!")
	writeFile(t, dir, "relaymesh-agent-linux-amd64", "agent")
	writeFile(t, dir, AndroidUniversalAPK+".sig", "sig")
	writeFile(t, dir, "app-debug.apk", "not-served")
	d := NewDist(dir)

	got := d.AndroidAssets()
	if len(got) != 2 || got[0].Name != AndroidArm64APK || got[1].Name != AndroidUniversalAPK {
		t.Fatalf("应只有两个包且按名字排序：%+v", got)
	}
	if got[0].Size != int64(len("arm64-apk-bytes!")) || got[0].SHA256 != sha("arm64-apk-bytes!") || !reflect.DeepEqual(got[0].ABIs, []string{"arm64-v8a"}) {
		t.Errorf("arm64 包的信息不对：%+v", got[0])
	}
	if got[1].Size != int64(len("universal-apk-bytes")) || got[1].SHA256 != sha("universal-apk-bytes") || !reflect.DeepEqual(got[1].ABIs, []string{"arm64-v8a", "x86_64"}) {
		t.Errorf("通用包的信息不对：%+v", got[1])
	}
	if got[0].ModTime.IsZero() {
		t.Error("应带修改时间")
	}

	// 替换通用包（内容与时间都变）：下一次就是新哈希。
	path := filepath.Join(dir, AndroidUniversalAPK)
	writeFile(t, dir, AndroidUniversalAPK, "universal-apk-bytes-NEW-and-longer")
	later := time.Now().Add(3 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	got = d.AndroidAssets()
	if len(got) != 2 || got[1].SHA256 != sha("universal-apk-bytes-NEW-and-longer") || got[1].Size != int64(len("universal-apk-bytes-NEW-and-longer")) {
		t.Fatalf("替换之后应是新哈希与新大小：%+v", got)
	}

	// 通用包被删：只剩 arm64 包。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got = d.AndroidAssets(); len(got) != 1 || got[0].Name != AndroidArm64APK {
		t.Fatalf("文件被删后应只剩 arm64 包：%+v", got)
	}
}

func TestAndroidAssetsEmptyWhenNothingToServe(t *testing.T) {
	for label, d := range map[string]*Dist{
		"nil":      nil,
		"空路径":      NewDist(""),
		"目录不存在":    NewDist(filepath.Join(t.TempDir(), "nope")),
		"空目录":      NewDist(t.TempDir()),
		"只有 Agent": distWith(t, map[string]string{"relaymesh-agent-linux-amd64": "agent"}),
		"只有空 APK":  distWith(t, map[string]string{AndroidUniversalAPK: ""}),
	} {
		if got := d.AndroidAssets(); len(got) != 0 {
			t.Errorf("%s：不该有可分发的 APK：%+v", label, got)
		}
		if d.AndroidAvailable() {
			t.Errorf("%s：AndroidAvailable 应为 false", label)
		}
	}
}

func distWith(t *testing.T, files map[string]string) *Dist {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		writeFile(t, dir, name, content)
	}
	return NewDist(dir)
}

// APK 的响应类型是 Android 的包类型：手机上的浏览器 / 下载管理器靠它才会把文件交给系统的包安装器；
// Agent 二进制仍是字节流，脚本仍是纯文本。
func TestContentTypeForAndroidPackages(t *testing.T) {
	for _, n := range []string{AndroidUniversalAPK, AndroidArm64APK} {
		if got := ContentType(n); got != "application/vnd.android.package-archive" {
			t.Errorf("ContentType(%q) = %q", n, got)
		}
	}
	if got := ContentType("relaymesh-agent-linux-amd64"); got != "application/octet-stream" {
		t.Errorf("Agent 二进制应是字节流，实际 %q", got)
	}
	if got := ContentType(ScriptSh); !strings.HasPrefix(got, "text/plain") {
		t.Errorf("脚本应是纯文本，实际 %q", got)
	}
	// 只有白名单里的名字才得到 APK 类型：任意 .apk 不行（它们本来也发不出去，这里守住 ContentType 本身不放宽）。
	if got := ContentType("evil.apk"); got != "application/octet-stream" {
		t.Errorf("白名单之外的 .apk 不该得到 APK 类型，实际 %q", got)
	}
}
