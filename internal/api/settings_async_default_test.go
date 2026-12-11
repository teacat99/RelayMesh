package api

import (
	"context"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 键名是 api 包里的字面量，必须与 store.GlobalAppSettings 的 JSON 标签一致：改名时两边漂开，保存规则会悄悄失效。
func TestAsyncDefaultSettingKeyMatchesStoreField(t *testing.T) {
	f, ok := reflect.TypeOf(store.GlobalAppSettings{}).FieldByName("AsyncDefaultNonBlocking")
	if !ok {
		t.Fatal("GlobalAppSettings 应有 AsyncDefaultNonBlocking 字段")
	}
	if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != asyncDefaultSettingKey {
		t.Fatalf("JSON 标签 %q 与保存规则里的键 %q 不一致", tag, asyncDefaultSettingKey)
	}
	if f.Type.Kind() != reflect.Bool {
		t.Fatalf("字段应是 bool，实际 %s", f.Type)
	}
}

func TestNormalizeAsyncDefault(t *testing.T) {
	t.Run("没带键", func(t *testing.T) {
		p := map[string]any{"hostName": "a"}
		present, err := normalizeAsyncDefault(p)
		if present || err != nil || len(p) != 1 {
			t.Fatalf("没带键应原样放过：present=%v err=%v payload=%v", present, err, p)
		}
	})
	for _, v := range []bool{true, false} {
		p := map[string]any{asyncDefaultSettingKey: v}
		present, err := normalizeAsyncDefault(p)
		if !present || err != nil || p[asyncDefaultSettingKey] != v {
			t.Fatalf("布尔 %v 应原样接受：present=%v err=%v payload=%v", v, present, err, p)
		}
	}
	t.Run("null 恢复默认：键被删掉", func(t *testing.T) {
		p := map[string]any{asyncDefaultSettingKey: nil, "hostName": "a"}
		present, err := normalizeAsyncDefault(p)
		if !present || err != nil {
			t.Fatalf("null 应接受：present=%v err=%v", present, err)
		}
		if _, has := p[asyncDefaultSettingKey]; has {
			t.Fatalf("null 应把键从 payload 里删掉（让读取方走默认值）：%v", p)
		}
	})
	for name, raw := range map[string]any{
		"字符串 false": "false", "字符串 true": "true", "空串": "", "数字 0": float64(0), "数字 1": float64(1),
		"NaN": math.NaN(), "数组": []any{true}, "对象": map[string]any{"v": true},
	} {
		raw := raw
		t.Run("拒绝/"+name, func(t *testing.T) {
			p := map[string]any{asyncDefaultSettingKey: raw}
			present, err := normalizeAsyncDefault(p)
			if !present || err == nil {
				t.Fatalf("%v 不是布尔，应报错：present=%v err=%v", raw, present, err)
			}
		})
	}
}

// 开关的保存规则：存的是什么就读到什么；设置是整份覆盖保存的，没带键的客户端（旧版网页缓存、第三方脚本）
// 保存别的设置时沿用库里的值，关掉的开关不会被悄悄丢回默认；null 才是恢复默认；类型错了拒绝且库里不变。
func TestSaveAsyncDefaultSwitch(t *testing.T) {
	srv, st := frontTestServer(t, nil)
	ctx := context.Background()

	stored := func() (any, bool) {
		cur, err := st.GetSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, ok := cur[asyncDefaultSettingKey]
		return v, ok
	}
	save := func(body map[string]any) map[string]any {
		t.Helper()
		code, out, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/settings", body)
		if code != http.StatusOK {
			t.Fatalf("PUT %v 应成功：%d %s", body, code, raw)
		}
		s, _ := out["settings"].(map[string]any)
		return s
	}

	// 从没设过：读到默认（开）；没带键的保存不会凭空造出这个键。
	if !st.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("没存过时应读到默认：开")
	}
	save(map[string]any{"hostName": "a"})
	if _, has := stored(); has {
		t.Fatal("从没设过时不应出现这个键")
	}

	// 关掉：库里是 false，响应里带回 false。
	if s := save(map[string]any{asyncDefaultSettingKey: false, "hostName": "b"}); s[asyncDefaultSettingKey] != false {
		t.Fatalf("响应应带回 false：%v", s)
	}
	if st.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("存了 false 应读到关")
	}

	// 没带键的整份覆盖保存（旧客户端）：沿用 false，不能被丢回默认；别的设置照常保存。
	for i, host := range []string{"c", "d"} {
		s := save(map[string]any{"hostName": host})
		if s[asyncDefaultSettingKey] != false {
			t.Fatalf("第 %d 次无键保存：响应里应带回沿用的 false：%v", i+1, s)
		}
		if v, ok := stored(); !ok || v != false {
			t.Fatalf("第 %d 次无键保存：库里应沿用 false：%v %v", i+1, v, ok)
		}
		if gs, _ := st.GetGlobalAppSettings(ctx); gs.AsyncDefaultNonBlocking || gs.HostName != host {
			t.Fatalf("第 %d 次无键保存：开关应仍是关、别的设置应保存：%+v", i+1, gs)
		}
	}

	// 类型错了：400，库里不变（它会让整份全局设置反序列化失败）。
	for _, bad := range []any{"false", "no", float64(0), []any{false}} {
		code, _, raw := ntfyCall(t, srv, http.MethodPut, "/api/v1/settings", map[string]any{asyncDefaultSettingKey: bad, "hostName": "bad"})
		if code != http.StatusBadRequest || !strings.Contains(raw, asyncDefaultSettingKey) {
			t.Fatalf("%v 应被拒绝并说明原因：%d %s", bad, code, raw)
		}
		if v, ok := stored(); !ok || v != false {
			t.Fatalf("被拒绝的保存不该改库：%v %v", v, ok)
		}
		if gs, _ := st.GetGlobalAppSettings(ctx); gs.HostName == "bad" {
			t.Fatal("被拒绝的保存连别的设置也不该写进去")
		}
	}

	// 再打开：true；没带键的保存沿用 true。
	if s := save(map[string]any{asyncDefaultSettingKey: true}); s[asyncDefaultSettingKey] != true {
		t.Fatalf("响应应带回 true：%v", s)
	}
	save(map[string]any{"hostName": "e"})
	if v, ok := stored(); !ok || v != true || !st.AsyncDefaultNonBlocking(ctx) {
		t.Fatalf("无键保存应沿用 true：%v %v", v, ok)
	}

	// null：恢复默认——键被删掉，之后的无键保存也不会把旧值带回来。
	if s := save(map[string]any{asyncDefaultSettingKey: false}); s[asyncDefaultSettingKey] != false {
		t.Fatalf("先关一次：%v", s)
	}
	s := save(map[string]any{asyncDefaultSettingKey: nil, "hostName": "f"})
	if _, has := s[asyncDefaultSettingKey]; has {
		t.Fatalf("null 的响应里不该再有这个键：%v", s)
	}
	if _, has := stored(); has {
		t.Fatal("null 应把键从库里去掉")
	}
	if !st.AsyncDefaultNonBlocking(ctx) {
		t.Fatal("恢复默认后应读到开")
	}
	save(map[string]any{"hostName": "g"})
	if _, has := stored(); has {
		t.Fatal("恢复默认后，无键保存不该把旧值带回来")
	}
}
