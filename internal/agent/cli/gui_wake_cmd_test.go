package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/agent/guiwake"
)

func guiWake(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	code, env := runCLI(t, append([]string{"gui-wake"}, append(args, "--data-dir", dir)...), nil)
	return code, out(env), errOut(env)
}

// 维护档位 maintain（#320，实验，默认 off）只能由这台主机的所有者用 `gui-wake enable --maintain` 写进同意文件；
// 重新 enable 不带 --maintain 时沿用原值，写错的值一律拒绝。
func TestGuiWakeEnableMaintain(t *testing.T) {
	dir := t.TempDir()

	// 缺省 off：同意文件里不出现 maintain 键，输出里写明「off」
	code, stdout, stderr := guiWake(t, dir, "enable", "--allow", "probe")
	if code != 0 {
		t.Fatalf("enable code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "维护档位   : off") {
		t.Errorf("enable 的输出应当写明维护档位 off：%s", stdout)
	}
	if raw, _ := os.ReadFile(guiwake.ConsentPath(dir)); strings.Contains(string(raw), "maintain") {
		t.Errorf("没设 maintain 就不该写这个键：%s", raw)
	}

	// 打开 observe：同意文件里看得见，输出里有说明（读什么、不读什么）
	code, stdout, _ = guiWake(t, dir, "enable", "--allow", "probe", "--maintain", "observe")
	if code != 0 {
		t.Fatalf("enable --maintain observe code=%d：%s", code, stdout)
	}
	c, err := guiwake.ReadConsent(dir)
	if err != nil || c.Maintain != guiwake.MaintainObserve {
		t.Fatalf("同意文件 = %+v, %v", c, err)
	}
	for _, want := range []string{"维护档位   : observe", "不记录命令行", "--maintain off"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("enable 的输出缺少 %q：\n%s", want, stdout)
		}
	}

	// 重新 enable 不带 --maintain：沿用 observe（改 allow 不该悄悄关掉它）
	if code, stdout, _ = guiWake(t, dir, "enable", "--allow", "probe,resume"); code != 0 {
		t.Fatalf("重新 enable code=%d：%s", code, stdout)
	}
	if c, _ := guiwake.ReadConsent(dir); c.Maintain != guiwake.MaintainObserve {
		t.Errorf("重新 enable 应当沿用 maintain=observe：%+v", c)
	}

	// status 如实展示；--json 里是规范值
	code, stdout, _ = guiWake(t, dir, "status")
	if code != 0 || !strings.Contains(stdout, "维护档位   : observe") {
		t.Errorf("status = %d：%s", code, stdout)
	}
	code, stdout, _ = guiWake(t, dir, "status", "--json")
	var rep struct {
		State    string `json:"state"`
		Maintain string `json:"maintain"`
	}
	if code != 0 || json.Unmarshal([]byte(stdout), &rep) != nil || rep.State != "on" || rep.Maintain != guiwake.MaintainObserve {
		t.Errorf("status --json = %d：%s", code, stdout)
	}

	// 明确关掉
	if code, stdout, _ = guiWake(t, dir, "enable", "--allow", "probe,resume", "--maintain", "off"); code != 0 {
		t.Fatalf("enable --maintain off code=%d：%s", code, stdout)
	}
	if c, _ := guiwake.ReadConsent(dir); c.Maintain != guiwake.MaintainOff {
		t.Errorf("--maintain off 之后 = %+v", c)
	}
	if r, err := guiwake.LoadConsent(dir); err != nil || r.Observes() {
		t.Errorf("--maintain off 之后不该再采样：%+v, %v", r, err)
	}
}

func TestGuiWakeEnableMaintainRejectsBadValues(t *testing.T) {
	dir := t.TempDir()
	if code, _, stderr := guiWake(t, dir, "enable", "--allow", "probe", "--maintain", "observe"); code != 0 {
		t.Fatalf("准备：code=%d %s", code, stderr)
	}
	before, _ := os.ReadFile(guiwake.ConsentPath(dir))
	for _, bad := range []string{"act", "Observe", "on", "true", "", "observe,act"} {
		code, _, stderr := guiWake(t, dir, "enable", "--allow", "probe", "--maintain", bad)
		if code != 2 || !strings.Contains(stderr, "--maintain") {
			t.Errorf("--maintain %q：code=%d stderr=%q，想要 2 与提示", bad, code, stderr)
		}
	}
	if after, _ := os.ReadFile(guiwake.ConsentPath(dir)); string(after) != string(before) {
		t.Errorf("被拒绝的命令不该动同意文件：\n前 %s\n后 %s", before, after)
	}

	// --maintain 只属于 enable
	for _, action := range []string{"status", "disable", "probe"} {
		code, _, stderr := guiWake(t, dir, action, "--maintain", "observe")
		if code != 2 || !strings.Contains(stderr, "不用于 gui-wake "+action) {
			t.Errorf("%s --maintain：code=%d stderr=%q", action, code, stderr)
		}
	}
}

// 已有同意文件里的 maintain 写坏了（手改错）：重新 enable 时给出提醒并重置为 off，而不是带着坏值失败或悄悄变成别的意思。
func TestGuiWakeEnableResetsAnInvalidExistingMaintain(t *testing.T) {
	dir := t.TempDir()
	raw := `{"enabled":true,"endpoint":"http://127.0.0.1:9222","maintain":"obsrve"}`
	if err := os.WriteFile(guiwake.ConsentPath(dir), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	// 写坏的文件按「未开启」处理，status 如实说明
	if code, stdout, _ := guiWake(t, dir, "status"); code != 0 || !strings.Contains(stdout, "无效") || !strings.Contains(stdout, "maintain") {
		t.Errorf("status = %d：%s", code, stdout)
	}
	code, stdout, stderr := guiWake(t, dir, "enable", "--allow", "probe")
	if code != 0 {
		t.Fatalf("enable code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "不合法") || !strings.Contains(stdout, "off") {
		t.Errorf("应当提醒 maintain 不合法并已重置：%s", stdout)
	}
	if r, err := guiwake.LoadConsent(dir); err != nil || r.Observes() || r.Maintain != guiwake.MaintainOff {
		t.Errorf("重置后 = %+v, %v", r, err)
	}
}
