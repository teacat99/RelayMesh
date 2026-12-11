//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
)

const sampleKey = "key_0123456789abcdefghij0123456789"

func writeKey(t *testing.T, dir, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil { // WriteFile 受 umask 影响，权限要显式设
		t.Fatal(err)
	}
	return p
}

func TestReadKeyFileAccepts(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		content string
		mode    os.FileMode
	}{
		"plain":        {sampleKey, 0o600},
		"newline":      {sampleKey + "\n", 0o600},
		"crlf":         {"  " + sampleKey + "\r\n", 0o600},
		"read-only":    {sampleKey, 0o400},
		"unicode-free": {sampleKey, 0o600},
	} {
		p := writeKey(t, dir, name, tc.content, tc.mode)
		got, err := readKeyFile(p)
		if err != nil || got != sampleKey {
			t.Errorf("%s：得到 %q, %v", name, got, err)
		}
	}
}

func TestReadKeyFileRejectsUnsafeOrBroken(t *testing.T) {
	dir := t.TempDir()
	good := writeKey(t, dir, "good", sampleKey, 0o600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "adir")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, path string
		contains   string
	}{
		{"组可读", writeKey(t, dir, "g", sampleKey, 0o640), "chmod 600"},
		{"别人可读", writeKey(t, dir, "o", sampleKey, 0o644), "chmod 600"},
		{"别人可写", writeKey(t, dir, "w", sampleKey, 0o602), "chmod 600"},
		{"符号链接", link, "符号链接"},
		{"目录", sub, ""},
		{"不存在", filepath.Join(dir, "missing"), "打不开"},
		{"空文件", writeKey(t, dir, "empty", " \n", 0o600), "是空的"},
		{"带 KEY= 前缀与空白", writeKey(t, dir, "prefixed", "CURSOR_API_KEY= "+sampleKey, 0o600), "空白或控制字符"},
		{"多行", writeKey(t, dir, "multi", sampleKey+"\nsecond-line", 0o600), "空白或控制字符"},
		{"过长", writeKey(t, dir, "huge", strings.Repeat("k", maxKeyBytes+10), 0o600), "太长"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readKeyFile(tc.path)
			if err == nil {
				t.Fatalf("应该拒绝，却读到了 %q", got)
			}
			if !errors.Is(err, sdkbridge.ErrKeyFile) {
				t.Errorf("应归类为 ErrKeyFile：%v", err)
			}
			if tc.contains != "" && !strings.Contains(err.Error(), tc.contains) {
				t.Errorf("错误 %q 应包含 %q", err.Error(), tc.contains)
			}
			// 错误文字里绝不能带出文件内容。
			if strings.Contains(err.Error(), sampleKey) || strings.Contains(err.Error(), "second-line") {
				t.Errorf("错误信息泄露了文件内容：%v", err)
			}
		})
	}
}

func TestReadKeyFileRejectsForeignOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("只有 root 能把文件 chown 给别人")
	}
	p := writeKey(t, t.TempDir(), "foreign", sampleKey, 0o600)
	if err := os.Chown(p, 65534, 65534); err != nil {
		t.Skipf("chown 不可用：%v", err)
	}
	if _, err := readKeyFile(p); err == nil || !strings.Contains(err.Error(), "属主不是当前用户") {
		t.Errorf("别的用户的文件应拒绝：%v", err)
	}
}

func TestResolveKeyPrecedence(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config", "relaymesh-sdk-agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{ // 长度不同，才能看出用了哪一把
		"flag": "key_FLAGFLAGFLAGFLAG0001",
		"env":  "key_ENVENVENVENVENVENVENV0002",
		"def":  "key_DEFAULTDEFAULTDEFAULTDEFAULT0003",
	}
	flagFile := writeKey(t, t.TempDir(), "flag-key", keys["flag"], 0o600)
	defFile := writeKey(t, filepath.Join(home, ".config", "relaymesh-sdk-agent"), "api-key", keys["def"], 0o600)
	if defFile != defaultKeyPath(home) {
		t.Fatalf("默认路径对不上：%s vs %s", defFile, defaultKeyPath(home))
	}

	cases := []struct {
		name    string
		keyFile string
		env     string
		want    string
	}{
		{"文件参数优先于环境变量与默认文件", flagFile, keys["env"], keys["flag"]},
		{"环境变量优先于默认文件", "", keys["env"], keys["env"]},
		{"只有默认文件", "", "", keys["def"]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveKey(tc.keyFile, envOf("CURSOR_API_KEY", tc.env), home)
			if err != nil || got != tc.want {
				t.Errorf("得到 %q, %v；想要 %q", got, err, tc.want)
			}
		})
	}

	// 显式指定的文件有问题时不能悄悄退回别的来源：用户以为在用 A，实际在用 B，比报错更糟。
	if _, err := resolveKey(filepath.Join(t.TempDir(), "missing"), envOf("CURSOR_API_KEY", keys["env"]), home); !errors.Is(err, sdkbridge.ErrKeyFile) {
		t.Errorf("显式的 Key 文件不存在应报错而不是退回环境变量：%v", err)
	}
	bad := writeKey(t, t.TempDir(), "loose", keys["flag"], 0o644)
	if _, err := resolveKey(bad, envOf("CURSOR_API_KEY", keys["env"]), home); !errors.Is(err, sdkbridge.ErrKeyFile) {
		t.Errorf("显式的 Key 文件权限不对应报错：%v", err)
	}
}

func TestResolveKeyNoSourceGivesGuidance(t *testing.T) {
	home := t.TempDir()
	_, err := resolveKey("", envOf(), home)
	if !errors.Is(err, sdkbridge.ErrNoKey) {
		t.Fatalf("应是 ErrNoKey：%v", err)
	}
	for _, want := range []string{"--key-file", "RELAYMESH_SDK_KEY_FILE", "CURSOR_API_KEY", defaultKeyPath(home)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("指引里应提到 %q：%v", want, err)
		}
	}
	// 环境变量里的值明显不是一把 Key：报错，且错误里不带这个值。
	_, err = resolveKey("", envOf("CURSOR_API_KEY", "two words secret-part"), home)
	if !errors.Is(err, sdkbridge.ErrNoKey) || strings.Contains(err.Error(), "secret-part") {
		t.Errorf("环境变量里带空白的值应拒绝且不回显：%v", err)
	}
}

func TestDefaultStateDirAndKeyPath(t *testing.T) {
	if got := defaultStateDir(envOf("XDG_STATE_HOME", "/xdg"), "/home/u"); got != "/xdg/relaymesh-sdk-agent" {
		t.Errorf("XDG_STATE_HOME 优先：%s", got)
	}
	if got := defaultStateDir(envOf("XDG_STATE_HOME", "relative"), "/home/u"); got != "/home/u/.local/state/relaymesh-sdk-agent" {
		t.Errorf("XDG_STATE_HOME 必须是绝对路径，否则忽略：%s", got)
	}
	if got := defaultStateDir(envOf(), ""); got != "" {
		t.Errorf("没有主目录也没有 XDG 时应返回空：%s", got)
	}
	if got := defaultKeyPath("/home/u"); got != "/home/u/.config/relaymesh-sdk-agent/api-key" {
		t.Errorf("默认 Key 文件路径：%s", got)
	}
}
