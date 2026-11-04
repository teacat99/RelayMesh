package guiwake

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 命令行用的两个只读入口：ReadConsent（保留已有的选择器覆盖、如实展示无效的文件）与 RecentAudit（给所有者看最近做了什么）。

func TestReadConsent_ReturnsTheRawContentWithoutRequiringEnabledOrValidatingIt(t *testing.T) {
	if _, err := ReadConsent(""); !errors.Is(err, ErrConsentMissing) {
		t.Fatalf("数据目录为空：%v", err)
	}
	dir := t.TempDir()
	if _, err := ReadConsent(dir); !errors.Is(err, ErrConsentMissing) {
		t.Fatalf("没有文件：%v", err)
	}

	// enabled=false 的文件：LoadConsent 当作「关闭」，ReadConsent 仍把内容原样给出（重新开启时要保留里面的选择器覆盖）
	writeRaw(t, dir, `{"enabled":false,"endpoint":"`+goodEndpoint+`","allow":["resume"],"selectors":{"submit":"button.go"},"page":{"title":"X"}}`)
	c, err := ReadConsent(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled || c.Endpoint != goodEndpoint || len(c.Allow) != 1 || c.Allow[0] != "resume" || c.Selectors["submit"] != "button.go" || c.Page == nil || c.Page.Title != "X" {
		t.Fatalf("没有原样给出：%+v", c)
	}
	if _, err := LoadConsent(dir); !errors.Is(err, ErrConsentDisabled) {
		t.Fatalf("LoadConsent 仍应认为它是关闭的：%v", err)
	}

	// 端点不合规：ReadConsent 不展开校验（那是 Resolve 的事），LoadConsent 照旧拒绝
	writeRaw(t, dir, `{"enabled":true,"endpoint":"http://192.168.1.5:9222"}`)
	if c, err := ReadConsent(dir); err != nil || c.Endpoint != "http://192.168.1.5:9222" {
		t.Fatalf("原始读取不该校验端点：%+v %v", c, err)
	}
	if _, err := LoadConsent(dir); consentCode(t, err) != termproto.GuiErrBadEndpoint {
		t.Fatalf("LoadConsent 仍应拒绝不合规的端点：%v", err)
	}

	// 严格解析一样适用：未知字段、尾随内容、不是 JSON 都是 *ConsentError
	for _, body := range []string{`{"enabled":true,"alow":[]}`, `{"enabled":true} x`, `nope`, ``} {
		writeRaw(t, dir, body)
		if _, err := ReadConsent(dir); consentCode(t, err) != termproto.GuiErrDisabled {
			t.Fatalf("%q 应当是无效文件：%v", body, err)
		}
	}
}

func TestReadConsent_RejectsSymlinkAndOversizedFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("符号链接在 Windows 上需要特权")
	}
	dir := t.TempDir()
	real := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(real, []byte(`{"enabled":true,"endpoint":"`+goodEndpoint+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, ConsentPath(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConsent(dir); consentCode(t, err) != termproto.GuiErrDisabled {
		t.Fatalf("符号链接应被拒绝：%v", err)
	}
	dir2 := t.TempDir()
	writeRaw(t, dir2, `{"enabled":true,"endpoint":"`+goodEndpoint+`","pad":"`+strings.Repeat("a", maxConsentBytes)+`"}`)
	if _, err := ReadConsent(dir2); consentCode(t, err) != termproto.GuiErrDisabled {
		t.Fatalf("超大文件应被拒绝：%v", err)
	}
}

func writeAudit(t *testing.T, dir string, n int) {
	t.Helper()
	a := newAuditLog(dir)
	for i := 1; i <= n; i++ {
		if err := a.write(auditEntry{At: time.Date(2026, 10, 30, 12, 0, i%60, 0, time.UTC), Idem: fmt.Sprintf("k%04d", i), Op: "probe", Outcome: "read"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecentAudit_ReturnsTheLastLinesInOrder(t *testing.T) {
	dir := t.TempDir()
	if got := RecentAudit(dir, 5); got != nil {
		t.Fatalf("没有日志文件时应为空：%v", got)
	}
	writeAudit(t, dir, 7)
	got := RecentAudit(dir, 3)
	if len(got) != 3 || !strings.Contains(got[0], "idem=k0005") || !strings.Contains(got[1], "idem=k0006") || !strings.Contains(got[2], "idem=k0007") {
		t.Fatalf("应当是最后三行、按时间顺序：%v", got)
	}
	if all := RecentAudit(dir, 100); len(all) != 7 {
		t.Fatalf("要得比实际多时给出全部：%d 行", len(all))
	}
	if RecentAudit(dir, 0) != nil || RecentAudit(dir, -1) != nil || RecentAudit("", 3) != nil {
		t.Fatal("n<=0 或数据目录为空时应为空")
	}
}

func TestRecentAudit_ReadsOnlyTheTailAndDropsAPartialFirstLine(t *testing.T) {
	dir := t.TempDir()
	// 约 1000 行（每行百余字节），远超 64 KiB 的读取窗口
	writeAudit(t, dir, 1000)
	got := RecentAudit(dir, 5)
	if len(got) != 5 || !strings.Contains(got[4], "idem=k1000") {
		t.Fatalf("应当拿到文件末尾的 5 行：%v", got)
	}
	for _, l := range got {
		if !strings.Contains(l, " op=probe ") || !strings.Contains(l, " ms=") {
			t.Fatalf("每一行都应是完整的审计行：%q", l)
		}
	}
	// 要得很多：窗口里的第一行是半截，必须被丢掉（不能出现残缺的行）
	many := RecentAudit(dir, 5000)
	if len(many) == 0 || len(many) >= 1000 {
		t.Fatalf("只应读到窗口内的完整行：%d", len(many))
	}
	for _, l := range many {
		if !strings.HasPrefix(l, "20") || !strings.Contains(l, " idem=k") {
			t.Fatalf("出现了残缺的行：%q", l)
		}
	}
}

func TestRecentAudit_SanitizesWhatItShowsAndIgnoresNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, auditFileName)
	body := "line one\x1b[31mred\x07\r\nbad\xffbyte\n\n" + strings.Repeat("长", 500) + "\nlast\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := RecentAudit(dir, 10)
	if len(got) != 4 {
		t.Fatalf("空行应被丢掉：%q", got)
	}
	for _, l := range got {
		for _, r := range l {
			if r < 0x20 || r == 0x7f || r == 0xfffd {
				t.Fatalf("展示的行里不应有控制字符 / 非法字节：%q", l)
			}
		}
	}
	if !strings.Contains(got[0], "line one[31mred") || strings.Contains(got[0], "\x1b") {
		t.Fatalf("转义字符应被去掉：%q", got[0])
	}
	if got[1] != "badbyte" {
		t.Fatalf("非法字节应被去掉：%q", got[1])
	}
	if n := len([]rune(got[2])); n != maxAuditLineRunes {
		t.Fatalf("超长的行应截到 %d 个字符：%d", maxAuditLineRunes, n)
	}

	// 目录与符号链接都不读
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, auditFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := RecentAudit(dir2, 5); got != nil {
		t.Fatalf("目录不应被读：%v", got)
	}
	if runtime.GOOS != "windows" {
		dir3 := t.TempDir()
		secret := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(secret, []byte("do not show me\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, filepath.Join(dir3, auditFileName)); err != nil {
			t.Fatal(err)
		}
		if got := RecentAudit(dir3, 5); got != nil {
			t.Fatalf("符号链接不应被跟随：%v", got)
		}
	}
}
