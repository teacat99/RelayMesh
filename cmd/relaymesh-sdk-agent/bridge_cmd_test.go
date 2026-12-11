//go:build unix

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseBridgeArgsAcceptsEachSubcommandsFlags(t *testing.T) {
	cases := []struct {
		args []string
		want bridgeOptions
	}{
		{[]string{"status"}, bridgeOptions{sub: "status"}},
		{[]string{"status", "--json", "--quick", "--state-dir", "/s", "--bridge-bin=/b"}, bridgeOptions{sub: "status", json: true, quick: true, stateDir: "/s", bridgeBin: "/b"}},
		{[]string{"check", "--probe", "--mirror", "a=https://a.example/", "--mirror=b=https://b.example/"}, bridgeOptions{sub: "check", probe: true, mirrors: []string{"a=https://a.example/", "b=https://b.example/"}}},
		{[]string{"install"}, bridgeOptions{sub: "install"}},
		{[]string{"install", "--version", "1.5.5", "--source=fast", "-f", "--archive-sha256", " " + strings.Repeat("ab", 32) + " ", "--json"},
			bridgeOptions{sub: "install", version: "1.5.5", source: "fast", force: true, archiveSHA: strings.Repeat("ab", 32), json: true}},
		{[]string{"install", "--force"}, bridgeOptions{sub: "install", force: true}},
		{[]string{"rollback", "--json", "--state-dir=/x"}, bridgeOptions{sub: "rollback", json: true, stateDir: "/x"}},
	}
	for _, tc := range cases {
		got, err := parseBridgeArgs(tc.args, envMap(nil))
		if err != nil {
			t.Errorf("%v：%v", tc.args, err)
			continue
		}
		if !reflect.DeepEqual(*got, tc.want) {
			t.Errorf("%v：\n得到 %+v\n应为 %+v", tc.args, *got, tc.want)
		}
	}
}

func TestParseBridgeArgsEnvDefaultsAndFlagOverride(t *testing.T) {
	env := envMap(map[string]string{
		"RELAYMESH_SDK_STATE_DIR":             " /from/env ",
		"RELAYMESH_SDK_BRIDGE_ARCHIVE_SHA256": strings.Repeat("cd", 32),
	})
	o, err := parseBridgeArgs([]string{"install"}, env)
	if err != nil || o.stateDir != "/from/env" || o.archiveSHA != strings.Repeat("cd", 32) {
		t.Fatalf("环境变量默认值：%+v %v", o, err)
	}
	o, err = parseBridgeArgs([]string{"install", "--state-dir", "/from/flag", "--archive-sha256", strings.Repeat("ef", 32)}, env)
	if err != nil || o.stateDir != "/from/flag" || o.archiveSHA != strings.Repeat("ef", 32) {
		t.Fatalf("命令行应当盖过环境变量：%+v %v", o, err)
	}
}

func TestParseBridgeArgsHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"install", "--help"}, {"status", "-h"}, {"rollback", "--json", "--help"}} {
		o, err := parseBridgeArgs(args, envMap(nil))
		if err != nil || !o.help {
			t.Errorf("%v 应当是请求帮助：%+v %v", args, o, err)
		}
	}
}

func TestParseBridgeArgsRejections(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, "缺少子命令"},
		{[]string{"upgrade"}, "不认识的子命令"},
		{[]string{"status", "--bogus"}, "不接受参数"},
		{[]string{"status", "--mirror", "a=https://a.example/"}, "不接受参数"}, // 子命令各有各的白名单
		{[]string{"status", "--force"}, "不接受参数"},                          // status 没有 --force
		{[]string{"rollback", "--probe"}, "不接受参数"},                        // rollback 没有 --probe
		{[]string{"check", "--version", "1.0.0"}, "不接受参数"},                // check 不装东西
		{[]string{"install", "--state-dir"}, "缺少值"},                       // 取值参数没给值
		{[]string{"install", "--version"}, "缺少值"},                         // 同上
		{[]string{"install", "--force=yes"}, "不接受值"},                      // 开关不带值
		{[]string{"status", "--json=1"}, "不接受值"},                          // 同上
		{[]string{"install", "positional"}, "不接受参数"},                      // 不收位置参数
		{[]string{"install", "--archive-sha256"}, "缺少值"},
	}
	for _, tc := range cases {
		_, err := parseBridgeArgs(tc.args, envMap(nil))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v 应当报「%s」：%v", tc.args, tc.want, err)
		}
	}
}

// 出错信息里不能回显参数的取值（镜像前缀、哈希、路径里都可能有令牌）。
func TestParseBridgeArgsErrorsNeverEchoValues(t *testing.T) {
	for _, args := range [][]string{
		{"install", "--bogus=tok_SECRET_VALUE"},
		{"status", "--mirror=evil=https://m.example/tok_SECRET_VALUE/"},
		{"check", "--nope", "tok_SECRET_VALUE"},
		{"install", "--force=tok_SECRET_VALUE"},
	} {
		_, err := parseBridgeArgs(args, envMap(nil))
		if err == nil {
			t.Errorf("%v 应当出错", args)
			continue
		}
		if strings.Contains(err.Error(), "tok_SECRET_VALUE") {
			t.Errorf("%v 的错误信息回显了取值：%v", args, err)
		}
	}
	if got := clipArg("--x=" + strings.Repeat("a", 80)); strings.Contains(got, "aaaa") {
		t.Errorf("等号之后应当被截掉：%q", got)
	}
	if got := clipArg(strings.Repeat("b", 80)); len(got) > 50 {
		t.Errorf("过长的参数应当被截短：%q", got)
	}
}

func TestBridgeUsageErrorsExitWithUsageCode(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	code, out, errb := lab.inproc([]string{"bridge"}, nil)
	if code != sdkbridge.ExitUsage || !strings.Contains(errb, "缺少子命令") || out != "" {
		t.Errorf("无子命令：code=%d out=%q err=%q", code, out, errb)
	}
	code, out, errb = lab.inproc([]string{"bridge", "frobnicate"}, nil)
	if code != sdkbridge.ExitUsage || !strings.Contains(errb, "不认识的子命令") {
		t.Errorf("未知子命令：code=%d out=%q err=%q", code, out, errb)
	}
	// --json：错误也是一行 JSON（stdout），Hub 解析得了。
	code, out, errb = lab.inproc([]string{"bridge", "install", "--json", "--bogus=tok_SECRET_VALUE"}, nil)
	lines := jsonLines(t, out)
	if code != sdkbridge.ExitUsage || len(lines) != 1 || lines[0]["event"] != "error" || lines[0]["code"] != "invalid_argument" || errb != "" {
		t.Errorf("--json 用法错误：code=%d out=%q err=%q", code, out, errb)
	}
	if strings.Contains(out+errb, "tok_SECRET_VALUE") {
		t.Error("用法错误回显了参数取值")
	}
}

func TestBridgeHelp(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	for _, args := range [][]string{{"bridge", "--help"}, {"bridge", "install", "-h"}, {"bridge", "help"}} {
		code, out, errb := lab.inproc(args, nil)
		if code != sdkbridge.ExitOK || errb != "" {
			t.Errorf("%v：code=%d err=%q", args, code, errb)
		}
		for _, want := range []string{"bridge status", "bridge install", "bridge rollback", "--mirror", "no_trusted_hash", "RELAYMESH_SDK_BRIDGE_ARCHIVE_SHA256"} {
			if !strings.Contains(out, want) {
				t.Errorf("%v 的帮助里缺 %q", args, want)
			}
		}
	}
	// 总帮助里也要提到 bridge 子命令与新的查找顺序。
	for _, want := range []string{"bridge status|check|install|rollback", "bridge install 装在状态目录里的 current", "PATH 里找 cursor-sdk-bridge"} {
		if !strings.Contains(usageText, want) {
			t.Errorf("usageText 里没有 %q", want)
		}
	}
}

// 错误的参数在碰任何网络与磁盘之前就被拒绝：状态目录里不会出现 bridge/。
func TestBridgeInstallBadArgsTouchNothing(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	for _, args := range [][]string{
		{"bridge", "install", "--json", "--version", "../../etc/passwd"},
		{"bridge", "install", "--json", "--version", "1.2"},
		{"bridge", "install", "--json", "--source", "no-such-mirror"},
		{"bridge", "install", "--json", "--mirror", "evil=http://example.com/tok_SECRET_VALUE/"}, // 不是 https
		{"bridge", "install", "--json", "--mirror", "evil=https://127.0.0.1/tok_SECRET_VALUE/"},  // IP 地址
		{"bridge", "check", "--json", "--mirror", "github=https://m.example/tok_SECRET_VALUE/"},  // 保留名
		{"bridge", "check", "--json", "--mirror", "no-equals-sign"},
	} {
		code, out, errb := lab.inproc(args, nil)
		lines := jsonLines(t, out)
		if code != sdkbridge.ExitUsage || len(lines) == 0 {
			t.Errorf("%v：code=%d out=%q err=%q", args, code, out, errb)
			continue
		}
		last := lines[len(lines)-1]
		if last["event"] != "error" || last["code"] != "invalid_argument" {
			t.Errorf("%v 的最后一行应当是 invalid_argument：%v", args, last)
		}
		if strings.Contains(out+errb, "tok_SECRET_VALUE") {
			t.Errorf("%v 的输出回显了镜像前缀里的令牌：%s", args, out)
		}
		if _, err := os.Stat(filepath.Join(lab.state, "bridge")); err == nil {
			t.Errorf("%v 不该建 bridge/ 目录", args)
		}
	}
}

// ---------- status ----------

// layoutWithVersions 在状态目录里摆出若干「垫片装好的」版本：可执行文件是实验室的假桥脚本，记录与真安装一致。
func layoutWithVersions(t *testing.T, lab *shimLab, versions ...string) bridgeinst.Layout {
	t.Helper()
	script, err := os.ReadFile(lab.bridge)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(script)
	plat := bridgeinst.HostPlatform()
	platKey, err := plat.Key()
	if err != nil {
		t.Skipf("本机平台不在官方包的范围内：%v", err)
	}
	osName, arch := plat.ManifestOSArch()
	l := bridgeinst.NewLayout(lab.state)
	for _, v := range versions {
		dir := l.VersionDir(v)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(l.ExePath(v), script, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"bridgeVersion":"1.0.0-fake","sdkVersion":%q,"os":%q,"arch":%q,"entrypoint":"bin/cursor-sdk-bridge","protocol":"sdk.v1","distribution":"standalone"}`, v, osName, arch)
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := fmt.Sprintf(`{"version":%q,"platform":%q,"archive_sha256":%q,"archive_size":1234,"exe_sha256":%q,"exe_size":%d,"manifest_sha256":%q,`+
			`"source":"github","hash_sources":["api","sums"],"installed_at":"2026-12-08T00:00:00Z","shim_version":"test"}`,
			v, platKey, strings.Repeat("ab", 32), hex.EncodeToString(sum[:]), len(script), strings.Repeat("cd", 32))
		if err := os.WriteFile(filepath.Join(dir, ".rm-installed.json"), []byte(rec), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Switch(v); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

// noManualBridge 去掉实验室默认的 RELAYMESH_SDK_BRIDGE_BIN，让「垫片装的桥」参与查找。
var noManualBridge = map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": ""}

func lastDone(t *testing.T, out string) map[string]any {
	t.Helper()
	lines := jsonLines(t, out)
	if len(lines) == 0 {
		t.Fatalf("没有输出")
	}
	last := lines[len(lines)-1]
	if last["event"] != "done" {
		t.Fatalf("最后一行不是 done：%v", last)
	}
	return last
}

func TestBridgeStatusJSONForInstalledBridge(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	layoutWithVersions(t, lab, "1.5.4", "1.5.5")
	over := map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": "", "CURSOR_API_KEY": "key_FROM_ENV_SHOULD_NOT_APPEAR_123456"}
	code, out, errb := lab.inproc([]string{"bridge", "status", "--json"}, over)
	if code != sdkbridge.ExitOK || errb != "" {
		t.Fatalf("code=%d err=%q out=%s", code, errb, out)
	}
	if len(jsonLines(t, out)) != 1 {
		t.Errorf("status 只有一行输出：%s", out)
	}
	res := lastDone(t, out)["result"].(map[string]any)
	if res["state_dir"] != lab.state {
		t.Errorf("state_dir = %v", res["state_dir"])
	}
	shim := res["shim"].(map[string]any)
	if shim["version"] != sdkbridge.ShimVersion || shim["os"] != runtime.GOOS || shim["protocol"] != sdkbridge.ProtocolVersion || shim["verified_bridge"] != sdkbridge.VerifiedBridgeVersion {
		t.Errorf("shim 信息不对：%v", shim)
	}
	br := res["bridge"].(map[string]any)
	if br["found"] != true || br["source"] != "installed" || br["version"] != "1.5.5" || br["integrity"] != "ok" || br["manifest_ok"] != true || br["executable"] != true ||
		br["current"] != "1.5.5" || br["previous"] != "1.5.4" || br["current_state"] != "ok" || br["previous_state"] != "ok" {
		t.Errorf("桥的状态不对：%v", br)
	}
	inst := br["installed"].([]any)
	if len(inst) != 2 || inst[0].(map[string]any)["version"] != "1.5.5" || inst[0].(map[string]any)["current"] != true || inst[1].(map[string]any)["previous"] != true {
		t.Errorf("已装版本列表不对：%v", inst)
	}
	key := res["key"].(map[string]any)
	if key["ready"] != true || key["source"] != "file" || key["path"] != lab.keyFile {
		t.Errorf("Key 状态不对：%v", key)
	}
	caps := res["capabilities"].([]any)
	if len(caps) == 0 || caps[0] != "bridge-install-v1" {
		t.Errorf("capabilities = %v", caps)
	}
	if res["hazards"] == nil {
		t.Error("hazards 应当是数组（可以为空），不能是 null")
	}
	// 铁律：Key 的值（文件里的、环境变量里的）都不出现在输出里。
	for _, secret := range []string{e2eKey, "key_FROM_ENV_SHOULD_NOT_APPEAR_123456"} {
		if strings.Contains(out+errb, secret) {
			t.Errorf("status 的输出里出现了 Key 的值 %q", secret)
		}
	}
	// status 不启动桥。
	if recs := lab.records(); len(recs) != 0 {
		t.Errorf("status 不该启动桥：%v", recs)
	}
}

func TestBridgeStatusQuickAndTamper(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	l := layoutWithVersions(t, lab, "1.5.5")
	code, out, _ := lab.inproc([]string{"bridge", "status", "--json", "--quick"}, noManualBridge)
	br := lastDone(t, out)["result"].(map[string]any)["bridge"].(map[string]any)
	if code != 0 || br["integrity"] != "not_checked" {
		t.Errorf("--quick 只比大小：%v", br)
	}
	// 改动同样大小的内容：完整校验发现不一致。
	script, _ := os.ReadFile(l.ExePath("1.5.5"))
	tampered := append([]byte{}, script...)
	tampered[len(tampered)-2] ^= 0x01
	if err := os.WriteFile(l.ExePath("1.5.5"), tampered, 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, _ = lab.inproc([]string{"bridge", "status", "--json"}, noManualBridge)
	br = lastDone(t, out)["result"].(map[string]any)["bridge"].(map[string]any)
	if code != 0 || br["integrity"] != "mismatch" {
		t.Errorf("被改动的桥应当报 mismatch：%v", br)
	}
	// 文本模式把这件事讲清楚，并指向 install --force。
	_, text, _ := lab.inproc([]string{"bridge", "status"}, noManualBridge)
	if !strings.Contains(text, "不一致") || !strings.Contains(text, "install --force") {
		t.Errorf("文本模式应当提示重装：%s", text)
	}
}

func TestBridgeStatusWithoutBridgeOrKey(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	over := map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": "", "RELAYMESH_SDK_KEY_FILE": "", "PATH": "/nonexistent-bin-dir"}
	code, out, errb := lab.inproc([]string{"bridge", "status", "--json"}, over)
	if code != sdkbridge.ExitOK || errb != "" {
		t.Fatalf("code=%d err=%q out=%s", code, errb, out)
	}
	res := lastDone(t, out)["result"].(map[string]any)
	br, key := res["bridge"].(map[string]any), res["key"].(map[string]any)
	if br["found"] != false || br["source"] != "none" || br["integrity"] != "not_installed" {
		t.Errorf("没装桥：%v", br)
	}
	if key["ready"] != false || key["source"] != "none" || !strings.Contains(fmt.Sprint(key["problem"]), "--key-file") {
		t.Errorf("没有 Key 应当给出指引：%v", key)
	}
	// 文本模式：指向安装命令。
	code, text, _ := lab.inproc([]string{"bridge", "status"}, over)
	if code != 0 || !strings.Contains(text, "没有找到") || !strings.Contains(text, "bridge install") || !strings.Contains(text, "Key：没有就绪") {
		t.Errorf("文本模式：%s", text)
	}
}

func TestBridgeStatusKeySources(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	statusKey := func(over map[string]string) map[string]any {
		t.Helper()
		merged := map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": "", "RELAYMESH_SDK_KEY_FILE": ""}
		for k, v := range over {
			merged[k] = v
		}
		code, out, errb := lab.inproc([]string{"bridge", "status", "--json"}, merged)
		if code != sdkbridge.ExitOK {
			t.Fatalf("code=%d err=%q out=%s", code, errb, out)
		}
		for _, secret := range []string{sampleKey, e2eKey, "key_ENV_SECRET_0123456789"} {
			if strings.Contains(out, secret) {
				t.Fatalf("输出里出现了 Key 的值 %q", secret)
			}
		}
		return lastDone(t, out)["result"].(map[string]any)["key"].(map[string]any)
	}
	// 环境变量。
	if k := statusKey(map[string]string{"CURSOR_API_KEY": "key_ENV_SECRET_0123456789"}); k["ready"] != true || k["source"] != "env" {
		t.Errorf("环境变量：%v", k)
	}
	// 默认文件（$HOME/.config/relaymesh-sdk-agent/api-key）。
	def := filepath.Join(lab.home, ".config", "relaymesh-sdk-agent", "api-key")
	if err := os.MkdirAll(filepath.Dir(def), 0o700); err != nil {
		t.Fatal(err)
	}
	writeKey(t, filepath.Dir(def), "api-key", sampleKey, 0o600)
	if k := statusKey(nil); k["ready"] != true || k["source"] != "default-file" || k["path"] != def {
		t.Errorf("默认文件：%v", k)
	}
	// 文件权限太松：不就绪，说明原因，不输出内容。
	loose := writeKey(t, t.TempDir(), "loose", sampleKey, 0o644)
	k := statusKey(map[string]string{"RELAYMESH_SDK_KEY_FILE": loose})
	if k["ready"] != false || k["source"] != "file" || k["path"] != loose || fmt.Sprint(k["problem"]) == "" {
		t.Errorf("权限太松应当不就绪并说明原因：%v", k)
	}
	// 文件不存在。
	k = statusKey(map[string]string{"RELAYMESH_SDK_KEY_FILE": filepath.Join(lab.dir, "missing")})
	if k["ready"] != false || fmt.Sprint(k["problem"]) == "" {
		t.Errorf("文件不存在：%v", k)
	}
}

func TestBridgeStatusResourceSettings(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	over := map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": "", "RELAYMESH_SDK_MAX_RUNS": "3", "RELAYMESH_SDK_RSS_LIMIT_MB": "2048"}
	code, out, _ := lab.inproc([]string{"bridge", "status", "--json"}, over)
	res := lastDone(t, out)["result"].(map[string]any)["resources"].(map[string]any)
	if code != 0 || res["max_runs"] != float64(3) || res["rss_limit_mb"] != float64(2048) || res["slots_in_use"] != float64(0) {
		t.Errorf("资源设置：%v", res)
	}
	// 默认：不限并发，不统计在用槽位。
	_, out, _ = lab.inproc([]string{"bridge", "status", "--json"}, noManualBridge)
	res = lastDone(t, out)["result"].(map[string]any)["resources"].(map[string]any)
	if res["max_runs"] != float64(0) || res["slots_in_use"] != float64(-1) || res["rss_limit_mb"] != float64(defaultRSSLimitMB) {
		t.Errorf("默认资源设置：%v", res)
	}
}

func TestBridgeStatusTextShowsEverythingASysadminNeeds(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	layoutWithVersions(t, lab, "1.5.4", "1.5.5")
	code, text, errb := lab.inproc([]string{"bridge", "status"}, noManualBridge)
	if code != 0 || errb != "" {
		t.Fatalf("code=%d err=%q", code, errb)
	}
	for _, want := range []string{"垫片 " + sdkbridge.ShimVersion, "垫片安装", "1.5.5", "哈希与安装记录一致", "（current）", "（previous）", "Key：就绪", "资源：", "隐患"} {
		if !strings.Contains(text, want) {
			t.Errorf("文本输出里缺 %q：\n%s", want, text)
		}
	}
	if strings.Contains(text, e2eKey) {
		t.Error("文本输出里出现了 Key")
	}
	// 手工指定的桥优先，来源写明。
	_, text, _ = lab.inproc([]string{"bridge", "status", "--bridge-bin", lab.bridge}, nil)
	if !strings.Contains(text, "手工指定（--bridge-bin）") {
		t.Errorf("应当写明来源是 --bridge-bin：\n%s", text)
	}
}

func TestBridgeStateDirFlagBeatsEnvironment(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	layoutWithVersions(t, lab, "1.5.5")
	other := t.TempDir()
	// 环境变量指向别处，命令行指向装了桥的目录：以命令行为准。
	over := map[string]string{"RELAYMESH_SDK_BRIDGE_BIN": "", "RELAYMESH_SDK_STATE_DIR": other, "PATH": "/nonexistent-bin-dir"}
	_, out, _ := lab.inproc([]string{"bridge", "status", "--json", "--state-dir", lab.state}, over)
	res := lastDone(t, out)["result"].(map[string]any)
	if res["state_dir"] != lab.state || res["bridge"].(map[string]any)["version"] != "1.5.5" {
		t.Errorf("命令行应当盖过环境变量：%v", res["state_dir"])
	}
	_, out, _ = lab.inproc([]string{"bridge", "status", "--json"}, over)
	res = lastDone(t, out)["result"].(map[string]any)
	if res["state_dir"] != other || res["bridge"].(map[string]any)["found"] != false {
		t.Errorf("只有环境变量时用环境变量：%v", res["state_dir"])
	}
}

// ---------- rollback ----------

func TestBridgeRollbackSwapsAndSelfChecks(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	l := layoutWithVersions(t, lab, "1.5.4", "1.5.5")
	link := func(name string) string {
		target, _ := os.Readlink(filepath.Join(l.Root, name))
		return target
	}
	if link("current") != "1.5.5" || link("previous") != "1.5.4" {
		t.Fatalf("起始布局不对：current=%q previous=%q", link("current"), link("previous"))
	}
	code, out, errb := lab.inproc([]string{"bridge", "rollback", "--json"}, noManualBridge)
	if code != sdkbridge.ExitOK || errb != "" {
		t.Fatalf("code=%d err=%q out=%s", code, errb, out)
	}
	done := lastDone(t, out)
	res := done["result"].(map[string]any)
	sc := res["selfcheck"].(map[string]any)
	if done["action"] != "rollback" || res["from"] != "1.5.5" || res["to"] != "1.5.4" || sc["protocol"] != "sdk.v1" || len(sc["capabilities"].([]any)) != 12 {
		t.Errorf("回退结果不对：%v", done)
	}
	if link("current") != "1.5.4" || link("previous") != "1.5.5" {
		t.Errorf("回退后链接不对：current=%q previous=%q", link("current"), link("previous"))
	}
	// 自检启动过一次假桥（用的是 current 的目标，不是环境里的别的桥），且没拿到 Key。
	starts := 0
	for _, r := range lab.records() {
		if r["kind"] == "start" {
			starts++
			if r["keyInEnv"] != false {
				t.Error("回退的自检不该带 Key")
			}
		}
	}
	if starts != 1 {
		t.Errorf("自检应当恰好启动一次桥：%d", starts)
	}
	lab.bridgesGone()
	// 再回退一次：换回来。
	code, out, _ = lab.inproc([]string{"bridge", "rollback", "--json"}, noManualBridge)
	res = lastDone(t, out)["result"].(map[string]any)
	if code != 0 || res["from"] != "1.5.4" || res["to"] != "1.5.5" || link("current") != "1.5.5" {
		t.Errorf("再回退应当换回来：%v current=%q", res, link("current"))
	}
	// 文本模式的结尾句。
	_, text, _ := lab.inproc([]string{"bridge", "rollback"}, noManualBridge)
	if !strings.Contains(text, "已回退") || !strings.Contains(text, "1.5.5 → 1.5.4") {
		t.Errorf("文本模式：%s", text)
	}
}

func TestBridgeRollbackWithoutPreviousIsAnErrorWithCode(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	layoutWithVersions(t, lab, "1.5.5")
	code, out, _ := lab.inproc([]string{"bridge", "rollback", "--json"}, noManualBridge)
	lines := jsonLines(t, out)
	last := lines[len(lines)-1]
	if code != sdkbridge.ExitFailure || last["event"] != "error" || last["code"] != "no_previous" || last["action"] != "rollback" {
		t.Errorf("code=%d last=%v", code, last)
	}
	// 文本模式：同一件事，人话。
	code, text, _ := lab.inproc([]string{"bridge", "rollback"}, noManualBridge)
	if code != sdkbridge.ExitFailure || !strings.Contains(text, "no_previous") {
		t.Errorf("文本模式：code=%d %s", code, text)
	}
}

func TestBridgeRollbackRefusesABrokenPrevious(t *testing.T) {
	// previous 起不来：不切换，退出码 1，错误码 selfcheck_failed；current 原封不动。
	lab := newShimLab(t, fakebridge.Scenario{})
	l := layoutWithVersions(t, lab, "1.5.4", "1.5.5")
	broken := "#!/bin/sh\necho 'boom: previous bridge is broken' >&2\nexit 3\n"
	if err := os.WriteFile(l.ExePath("1.5.4"), []byte(broken), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, _ := lab.inproc([]string{"bridge", "rollback", "--json"}, noManualBridge)
	lines := jsonLines(t, out)
	last := lines[len(lines)-1]
	if code != sdkbridge.ExitFailure || last["code"] != "selfcheck_failed" || !strings.Contains(fmt.Sprint(last["message"]), "没有切换") || !strings.Contains(fmt.Sprint(last["message"]), "boom") {
		t.Errorf("code=%d last=%v", code, last)
	}
	if target, _ := os.Readlink(filepath.Join(l.Root, "current")); target != "1.5.5" {
		t.Errorf("current 不该被动：%q", target)
	}
}

// 真正的进程边界：退出码、stdout 全是 JSON 行、stderr 为空。
func TestBridgeStatusAsSubprocess(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	layoutWithVersions(t, lab, "1.5.5")
	p := lab.spawn([]string{"bridge", "status", "--json"}, noManualBridge)
	if code := p.wait(t, time.Minute); code != 0 {
		t.Fatalf("退出码 %d\nstdout:\n%s\nstderr:\n%s", code, p.out.String(), p.errb.String())
	}
	if p.errb.String() != "" {
		t.Errorf("--json 时 stderr 应当为空：%q", p.errb.String())
	}
	res := lastDone(t, p.out.String())["result"].(map[string]any)
	if res["bridge"].(map[string]any)["version"] != "1.5.5" {
		t.Errorf("子进程里 status 的结果不对：%v", res["bridge"])
	}
	p = lab.spawn([]string{"bridge", "install", "--version", "nope"}, nil)
	if code := p.wait(t, time.Minute); code != sdkbridge.ExitUsage {
		t.Errorf("参数错误的退出码应当是 2：%d\nstdout:\n%s\nstderr:\n%s", code, p.out.String(), p.errb.String())
	}
}

// ---------- 小函数 ----------

func TestDescribeKeyNeverReturnsTheValue(t *testing.T) {
	dir := t.TempDir()
	good := writeKey(t, dir, "good", sampleKey, 0o600)
	cases := []struct {
		name    string
		keyFile string
		env     map[string]string
		ready   bool
		source  string
	}{
		{"文件", good, nil, true, "file"},
		{"文件优先于环境变量", good, map[string]string{"CURSOR_API_KEY": "key_other_value_0123456789"}, true, "file"},
		{"环境变量", "", map[string]string{"CURSOR_API_KEY": sampleKey}, true, "env"},
		{"什么都没有", "", nil, false, "none"},
		{"文件不存在", filepath.Join(dir, "missing"), nil, false, "file"},
		{"文件权限太松", writeKey(t, dir, "loose", sampleKey, 0o644), nil, false, "file"},
	}
	for _, tc := range cases {
		got := describeKey(tc.keyFile, envMap(tc.env), dir)
		if got.Ready != tc.ready || got.Source != tc.source {
			t.Errorf("%s：%+v", tc.name, got)
		}
		blob := fmt.Sprintf("%+v", got)
		for _, secret := range []string{sampleKey, "key_other_value_0123456789"} {
			if strings.Contains(blob, secret) {
				t.Errorf("%s：describeKey 的结果里出现了 Key 的值", tc.name)
			}
		}
		if !tc.ready && got.Problem == "" {
			t.Errorf("%s：不就绪应当说明原因", tc.name)
		}
	}
}

func TestStatusTextBranches(t *testing.T) {
	base := statusResult{
		Shim:      shimInfo{Version: "9.9.9", OS: "linux", Arch: "amd64", Protocol: "sdk.v1"},
		Key:       keyInfo{Ready: true, Source: "env"},
		Resources: resourceInfo{MaxRuns: 2, SlotsInUse: 1, RSSLimitMB: 4096},
	}
	// 没找到。
	r := base
	r.Bridge = bridgeinst.BridgeStatus{Source: bridgeinst.SourceNone}
	if s := statusText(r); !strings.Contains(s, "没有找到") || !strings.Contains(s, "隐患：无") || !strings.Contains(s, "同时最多 2 个运行（1 个在用）") {
		t.Errorf("没找到：\n%s", s)
	}
	// 指向的文件不存在。
	r.Bridge = bridgeinst.BridgeStatus{Source: bridgeinst.SourceEnv, Path: "/opt/gone"}
	if s := statusText(r); !strings.Contains(s, "不存在") || !strings.Contains(s, "/opt/gone") || !strings.Contains(s, "RELAYMESH_SDK_BRIDGE_BIN") {
		t.Errorf("文件不存在：\n%s", s)
	}
	// 没有执行权限 + PATH 里的桥 + 隐患。
	r.Bridge = bridgeinst.BridgeStatus{Found: true, Source: bridgeinst.SourcePath, Path: "/usr/bin/cursor-sdk-bridge", Size: 5 << 20, Integrity: "not_installed"}
	r.Hazards = []bridgeinst.Hazard{{Code: "write_guard_unresolved_parent", Message: "示例隐患"}}
	r.Resources = resourceInfo{MaxRuns: 0, SlotsInUse: -1, RSSLimitMB: 0}
	s := statusText(r)
	for _, want := range []string{"PATH 里的 cursor-sdk-bridge", "没有执行权限", "隐患 [write_guard_unresolved_parent]：示例隐患", "同时最多 不限 个运行（不统计）"} {
		if !strings.Contains(s, want) {
			t.Errorf("缺 %q：\n%s", want, s)
		}
	}
	// Key 没就绪：说明原因。
	r.Key = keyInfo{Ready: false, Source: "file", Problem: "权限太松"}
	if s := statusText(r); !strings.Contains(s, "Key：没有就绪（权限太松）") {
		t.Errorf("Key 没就绪：\n%s", s)
	}
	for _, in := range []string{"ok", "mismatch", "no_record", "not_checked", "other"} {
		_ = integrityLabel(in)
	}
	if !strings.Contains(integrityLabel("mismatch"), "install --force") {
		t.Error("mismatch 应当指向 install --force")
	}
}

func TestInstallAndCheckTextSentences(t *testing.T) {
	if s := checkText(bridgeinst.CheckResult{Latest: "1.5.5"}); !strings.Contains(s, "还没有安装过桥") {
		t.Errorf("没装过：%s", s)
	}
	if s := checkText(bridgeinst.CheckResult{Latest: "1.5.6", Installed: "1.5.5", UpdateAvailable: true}); !strings.Contains(s, "有新版本") {
		t.Errorf("有更新：%s", s)
	}
	if s := checkText(bridgeinst.CheckResult{Latest: "1.5.5", Installed: "1.5.5"}); !strings.Contains(s, "已是最新") {
		t.Errorf("最新：%s", s)
	}
	verified := installText(bridgeinst.InstallResult{Version: "1.5.5", Source: "github", ElapsedMS: 1500, Verified: true, Previous: "1.5.4"})
	if !strings.Contains(verified, "交叉核对") || !strings.Contains(verified, "1.5.4") || !strings.Contains(verified, "1.5 秒") {
		t.Errorf("已核验：%s", verified)
	}
	unverified := installText(bridgeinst.InstallResult{Version: "9.9.9", Source: "fast", HashSources: []string{"api", "sums"}})
	if !strings.Contains(unverified, "不在垫片内置清单里") || !strings.Contains(unverified, "api + sums") {
		t.Errorf("未核验：%s", unverified)
	}
	if s := rollbackText(bridgeinst.RollbackResult{To: "1.5.4"}); !strings.Contains(s, "（无）") {
		t.Errorf("没有 from：%s", s)
	}
}

// lookPathEnv 按调用方给的 PATH 找桥：只认绝对目录里有执行位的普通文件；相对目录、空项、不可执行的文件、同名的目录都不算。
// status 说「会用哪个桥」与运行时实际用的共用这一个函数，所以这里的规则要钉死。
func TestLookPathEnv(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string, mode os.FileMode) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := mk("good/cursor-sdk-bridge", 0o755)
	mk("noexec/cursor-sdk-bridge", 0o644)
	mk("rel/cursor-sdk-bridge", 0o755) // 当前目录下的相对目录里的可执行文件：不该被采信
	if err := os.MkdirAll(filepath.Join(root, "dir/cursor-sdk-bridge"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	look := func(path string) (string, error) {
		return lookPathEnv(func(k string) string {
			if k == "PATH" {
				return path
			}
			return ""
		})("cursor-sdk-bridge")
	}
	sep := string(os.PathListSeparator)

	if got, err := look(strings.Join([]string{filepath.Join(root, "noexec"), filepath.Join(root, "dir"), filepath.Join(root, "good")}, sep)); err != nil || got != good {
		t.Errorf("应当跳过没有执行位的文件与同名目录，找到 %s：got=%q err=%v", good, got, err)
	}
	for name, path := range map[string]string{
		"相对目录":   "rel",
		"点号":     ".",
		"空项与相对项": sep + "rel" + sep + "./rel",
		"不存在的目录": "/nonexistent-dir-for-test",
		"空 PATH": "",
	} {
		if got, err := look(path); err == nil || !errors.Is(err, exec.ErrNotFound) || got != "" {
			t.Errorf("%s：不该找到桥：got=%q err=%v", name, got, err)
		}
	}
	// 相对项排在绝对项前面也不影响结果：照样取绝对目录里的那个。
	if got, err := look("rel" + sep + filepath.Join(root, "good")); err != nil || got != good {
		t.Errorf("相对项应被跳过而不是中止查找：got=%q err=%v", got, err)
	}
	// 带路径分隔符的名字不查 PATH，直接按文件判断。
	byPath := lookPathEnv(func(string) string { return "" })
	if got, err := byPath(good); err != nil || got != good {
		t.Errorf("带路径的可执行文件应当直接采用：got=%q err=%v", got, err)
	}
	if _, err := byPath(filepath.Join(root, "noexec/cursor-sdk-bridge")); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("带路径但没有执行位：应当找不到：%v", err)
	}
}

// 每次运行开头给每个隐患写一行 stderr 提醒（Q338 c）：只提示，不改变行为与退出码；没有隐患时 stderr 里没有这一行；models 不提示。
func TestRunNotesHazardsOnStderrButNeverChangesTheRun(t *testing.T) {
	hazard := bridgeinst.Hazard{Code: "write_guard_unresolved_parent", Message: "对 /private/etc/ssl 没有访问权限（EACCES）：桥的 Write 工具会整个失效"}
	set := func(hs ...bridgeinst.Hazard) {
		old := hazardCheck
		hazardCheck = func() []bridgeinst.Hazard { return hs }
		t.Cleanup(func() { hazardCheck = old })
	}
	count := func(s string) int { return strings.Count(s, "提示（write_guard_unresolved_parent）") }

	t.Run("有隐患：运行照常成功，stderr 里恰好一行提示", func(t *testing.T) {
		set(hazard)
		lab := newShimLab(t, fakebridge.Scenario{})
		code, out, errs := lab.inproc(lab.hub("hi"), nil)
		if code != 0 {
			t.Fatalf("隐患只提示，不该影响退出码：code=%d\n%s", code, errs)
		}
		if count(errs) != 1 || !strings.Contains(errs, "[relaymesh-sdk-agent] 提示（write_guard_unresolved_parent）：对 /private/etc/ssl") {
			t.Errorf("stderr 应当恰有一行隐患提示：\n%s", errs)
		}
		if strings.Contains(out, "write_guard") {
			t.Errorf("提示只写 stderr，不进 stdout（stdout 是给 Hub 解析的 stream-json）：\n%s", out)
		}
		// 提示在运行开头：是 stderr 的第一行，先于桥的任何输出。
		if !strings.HasPrefix(errs, "[relaymesh-sdk-agent] 提示（write_guard_unresolved_parent）") {
			t.Errorf("提示应当是 stderr 的第一行：\n%s", errs)
		}
	})
	t.Run("没有隐患：没有这一行", func(t *testing.T) {
		set()
		lab := newShimLab(t, fakebridge.Scenario{})
		code, _, errs := lab.inproc(lab.hub("hi"), nil)
		if code != 0 || count(errs) != 0 || strings.Contains(errs, "提示（") {
			t.Errorf("code=%d\n%s", code, errs)
		}
	})
	t.Run("多个隐患每个一行", func(t *testing.T) {
		set(hazard, bridgeinst.Hazard{Code: "other_hazard", Message: "另一个"})
		lab := newShimLab(t, fakebridge.Scenario{})
		_, _, errs := lab.inproc(lab.hub("hi"), nil)
		if count(errs) != 1 || strings.Count(errs, "提示（other_hazard）：另一个") != 1 {
			t.Errorf("每个隐患一行：\n%s", errs)
		}
	})
	t.Run("models 不写隐患提示", func(t *testing.T) {
		set(hazard)
		lab := newShimLab(t, fakebridge.Scenario{})
		_, _, errs := lab.inproc([]string{"models"}, nil)
		if count(errs) != 0 {
			t.Errorf("models 没有写文件的风险，不该提示：\n%s", errs)
		}
	})
}
