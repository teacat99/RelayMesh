package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// sdkSettingsCase 是 testdata/sdk_settings_cases.json 里的一条：Go 与前端读同一份。
//   - OK 是服务端（这里）的裁决，本文件逐条核对；
//   - Want 是规整之后的结果（只有 Go 核对）；
//   - Defer 只给前端用：前端对这条可以放行、留给服务端去拒绝。
type sdkSettingsCase struct {
	In    string  `json:"in"`
	OK    bool    `json:"ok"`
	Want  *string `json:"want"`
	Defer bool    `json:"defer"`
}

type sdkSettingsCases struct {
	MirrorNames    []sdkSettingsCase `json:"mirror_names"`
	MirrorPrefixes []sdkSettingsCase `json:"mirror_prefixes"`
	HubURLs        []sdkSettingsCase `json:"hub_urls"`
}

func loadSDKSettingsCases(t *testing.T) sdkSettingsCases {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "testdata", "sdk_settings_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cs sdkSettingsCases
	if err := json.Unmarshal(raw, &cs); err != nil {
		t.Fatal(err)
	}
	return cs
}

// TestSDKSettingsSharedCases 对着共用用例核对服务端的校验：前端（lib/terminal/sdkBridge.ts）读的是同一份文件，
// 并断言自己的判断是服务端的子集（服务端接受的它绝不拒绝；服务端拒绝的它也拒绝，标了 defer 的除外）。
// 这里钉住的是「文件里写的裁决就是服务端的裁决」：服务端的规则改了、文件没跟着改，这条测试先红，前端的对照才不会对着过期的答案过关。
func TestSDKSettingsSharedCases(t *testing.T) {
	cs := loadSDKSettingsCases(t)
	if len(cs.MirrorNames) < 15 || len(cs.MirrorPrefixes) < 30 || len(cs.HubURLs) < 30 {
		t.Fatalf("共用用例太少了：names=%d prefixes=%d hub_urls=%d", len(cs.MirrorNames), len(cs.MirrorPrefixes), len(cs.HubURLs))
	}
	for _, c := range cs.MirrorNames {
		_, err := NormalizeSDKMirror(SDKMirror{Name: c.In, Prefix: "https://mirror.example.com/"})
		if (err == nil) != c.OK {
			t.Errorf("镜像名 %q：服务端 ok=%v（err=%v），文件里写的是 %v", c.In, err == nil, err, c.OK)
		}
	}
	for _, c := range cs.MirrorPrefixes {
		got, err := NormalizeSDKMirror(SDKMirror{Name: "m1", Prefix: c.In})
		if (err == nil) != c.OK {
			t.Errorf("镜像前缀 %q：服务端 ok=%v（err=%v），文件里写的是 %v", c.In, err == nil, err, c.OK)
			continue
		}
		if c.OK && c.Want != nil && got.Prefix != *c.Want {
			t.Errorf("镜像前缀 %q 规整成 %q，文件里写的是 %q", c.In, got.Prefix, *c.Want)
		}
	}
	for _, c := range cs.HubURLs {
		got, err := NormalizeSDKHubURL(c.In)
		if (err == nil) != c.OK {
			t.Errorf("Hub 地址 %q：服务端 ok=%v（err=%v），文件里写的是 %v", c.In, err == nil, err, c.OK)
			continue
		}
		if c.OK && c.Want != nil && got != *c.Want {
			t.Errorf("Hub 地址 %q 规整成 %q，文件里写的是 %q", c.In, got, *c.Want)
		}
	}
}
