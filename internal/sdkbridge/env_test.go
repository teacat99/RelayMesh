package sdkbridge

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func envByName(env []string) map[string][]string {
	m := map[string][]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = append(m[k], v)
	}
	return m
}

func TestBuildBridgeEnvIsAWhitelist(t *testing.T) {
	base := []string{
		"PATH=/usr/bin", "HOME=/home/u", "LANG=C.UTF-8", "LC_ALL=C", "http_proxy=http://p:1", "NO_PROXY=x", "TMPDIR=/tmp/t",
		"AWS_SECRET_ACCESS_KEY=topsecret", "GITHUB_TOKEN=ghp_x", "MY_SERVICE_PASSWORD=pw",
		"CURSOR_API_KEY=key_from_parent_env_0123", "CURSOR_SDK_BRIDGE_PORT=1", "CURSOR_SDK_STORE_DIR=/x", "CURSOR_SDK_TOOL_X=1",
		"CURSOR_SDK_CLIENT_LANGUAGE=python", "BROKEN", "=novalue",
	}
	got := BuildBridgeEnv(base, "key_the_real_one_0123456789", false, nil)
	if !sort.StringsAreSorted(got) {
		t.Errorf("结果应该按名字排序：%v", got)
	}
	m := envByName(got)
	for _, want := range []string{"PATH", "HOME", "LANG", "LC_ALL", "http_proxy", "NO_PROXY", "TMPDIR"} {
		if len(m[want]) != 1 {
			t.Errorf("%s 应该放行：%v", want, got)
		}
	}
	for _, bad := range []string{"AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "MY_SERVICE_PASSWORD", "CURSOR_API_KEY", "CURSOR_SDK_BRIDGE_PORT",
		"CURSOR_SDK_STORE_DIR", "CURSOR_SDK_TOOL_X", "BROKEN", ""} {
		if _, ok := m[bad]; ok {
			t.Errorf("%q 不该传给桥：%v", bad, got)
		}
	}
	if v := m["CURSOR_SDK_CLIENT_LANGUAGE"]; len(v) != 1 || v[0] != "go" {
		t.Errorf("CURSOR_SDK_CLIENT_LANGUAGE 必须由我们定成 go（父环境里的 python 不能带过去）：%v", v)
	}
	if strings.Contains(strings.Join(got, "\n"), "key_the_real_one") || strings.Contains(strings.Join(got, "\n"), "key_from_parent_env") {
		t.Errorf("keyInEnv=false 时环境里不该有任何 Key：%v", got)
	}
}

func TestBuildBridgeEnvKeyHandling(t *testing.T) {
	base := []string{"PATH=/usr/bin", "CURSOR_API_KEY=key_from_parent_env_0123"}
	got := envByName(BuildBridgeEnv(base, "key_the_real_one_0123456789", true, nil))
	if v := got["CURSOR_API_KEY"]; len(v) != 1 || v[0] != "key_the_real_one_0123456789" {
		t.Errorf("keyInEnv=true 时应该只有我们给的 Key：%v", v)
	}
	if _, ok := envByName(BuildBridgeEnv(base, "", true, nil))["CURSOR_API_KEY"]; ok {
		t.Error("Key 为空时不该设 CURSOR_API_KEY（更不能带上父环境里的）")
	}
}

func TestBuildBridgeEnvPassList(t *testing.T) {
	base := []string{"PATH=/usr/bin", "MY_SERVICE_PASSWORD=pw", "GITHUB_TOKEN=ghp_x", "CURSOR_API_KEY=key_from_parent_env_0123",
		"CURSOR_SDK_BRIDGE_PORT=1", "Other=1"}
	got := envByName(BuildBridgeEnv(base, "", false, []string{"my_service_password", "GITHUB_TOKEN", "cursor_api_key", "CURSOR_SDK_BRIDGE_PORT"}))
	if len(got["MY_SERVICE_PASSWORD"]) != 1 || len(got["GITHUB_TOKEN"]) != 1 {
		t.Errorf("点名放行的变量应该带上（不分大小写）：%v", got)
	}
	if _, ok := got["CURSOR_API_KEY"]; ok {
		t.Error("CURSOR_API_KEY 即使被点名也不能原样透传")
	}
	if _, ok := got["CURSOR_SDK_BRIDGE_PORT"]; ok {
		t.Error("桥的配置变量即使被点名也不能透传")
	}
	if _, ok := got["Other"]; ok {
		t.Error("没点名的变量不该带上")
	}
}

func TestParsePassEnv(t *testing.T) {
	if got := ParsePassEnv(" A, B ,,C ,"); !reflect.DeepEqual(got, []string{"A", "B", "C"}) {
		t.Errorf("ParsePassEnv = %v", got)
	}
	if got := ParsePassEnv(""); got != nil {
		t.Errorf("空串应该得到 nil：%v", got)
	}
}

func TestSetEnvReplacesEveryEntryOfThatNameAndKeepsTheRestSorted(t *testing.T) {
	// 最后一项是一个只写了名字、没有等号的 "TMPDIR"：它不是赋值，只能原样留着（和 "BROKEN" 一样），不能被当成同名项去掉。
	base := []string{"PATH=/usr/bin", "TMPDIR=/tmp/a", "HOME=/h", "TMPDIR=/tmp/b", "TMPDIR_NOT=keep", "tmpdir=lower", "BROKEN", "TMPDIR"}
	got := SetEnv(base, "TMPDIR", "/private/x")
	if !sort.StringsAreSorted(got) {
		t.Errorf("结果应该按名字排序：%v", got)
	}
	var assigned []string
	bare := 0
	for _, kv := range got {
		switch {
		case kv == "TMPDIR":
			bare++
		case strings.HasPrefix(kv, "TMPDIR="):
			assigned = append(assigned, kv)
		}
	}
	if len(assigned) != 1 || assigned[0] != "TMPDIR=/private/x" {
		t.Errorf("TMPDIR 的赋值应只剩我们设的那一项：%v", got)
	}
	if bare != 1 {
		t.Errorf("没有等号的 TMPDIR 项不是赋值，应原样保留一份（实际 %d 份）：%v", bare, got)
	}
	m := envByName(got)
	for _, keep := range []string{"PATH", "HOME", "TMPDIR_NOT", "tmpdir", "BROKEN"} {
		if len(m[keep]) != 1 {
			t.Errorf("%s 不该被动（前缀相同或大小写不同的名字不是同一个变量，Linux 上变量名区分大小写）：%v", keep, got)
		}
	}
	if len(base) != 8 || base[1] != "TMPDIR=/tmp/a" {
		t.Errorf("不能改动入参：%v", base)
	}
	if got := SetEnv(nil, "A", "1"); !reflect.DeepEqual(got, []string{"A=1"}) {
		t.Errorf("空环境：%v", got)
	}
	if got := SetEnv([]string{"A=1"}, "B", ""); !reflect.DeepEqual(got, []string{"A=1", "B="}) {
		t.Errorf("值可以为空：%v", got)
	}
}
