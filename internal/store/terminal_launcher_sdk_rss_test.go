package store

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// SDK 桥的内存上限（#400，用户 #20749）：预设里可调；没设是默认（放得宽，先保证运行）；0 = 不限；与默认相同的值存盘时抹掉。

func TestSDKRSSLimitEffective(t *testing.T) {
	if DefaultSDKRSSLimitMB != 4096 {
		t.Fatalf("默认上限应是 4096 MB（改默认值要同时改命令的金样、垫片的默认与文档）：%d", DefaultSDKRSSLimitMB)
	}
	for _, tc := range []struct {
		name string
		sdk  HeadlessSDK
		want int
	}{
		{"没设就是默认", HeadlessSDK{}, DefaultSDKRSSLimitMB},
		{"设了就用设的", HeadlessSDK{RSSLimitMB: intp(8192)}, 8192},
		{"0 = 不限", HeadlessSDK{RSSLimitMB: intp(0)}, 0},
	} {
		if got := tc.sdk.EffectiveRSSLimitMB(); got != tc.want {
			t.Errorf("%s：%d，想要 %d", tc.name, got, tc.want)
		}
	}
	// 经 EffectiveSDK 补齐：总是有值（命令层据此明写 --rss-limit-mb），也不与预设共享内存。
	r := sdkRun(nil)
	got := r.EffectiveSDK()
	if got.RSSLimitMB == nil || *got.RSSLimitMB != DefaultSDKRSSLimitMB {
		t.Fatalf("EffectiveSDK 应补上默认上限：%+v", got.RSSLimitMB)
	}
	r.SDK = &HeadlessSDK{RSSLimitMB: intp(2048)}
	got = r.EffectiveSDK()
	if got.RSSLimitMB == nil || *got.RSSLimitMB != 2048 {
		t.Fatalf("设了的上限应原样生效：%+v", got.RSSLimitMB)
	}
	*got.RSSLimitMB = 1
	if *r.SDK.RSSLimitMB != 2048 {
		t.Fatal("EffectiveSDK 的结果不该与预设共享同一个 *int")
	}
	// 0 也要原样带出来（不是「没设」）。
	r.SDK = &HeadlessSDK{RSSLimitMB: intp(0)}
	if got := r.EffectiveSDK(); got.RSSLimitMB == nil || *got.RSSLimitMB != 0 {
		t.Fatalf("0 = 不限应原样带出：%+v", got.RSSLimitMB)
	}
	// CLI 引擎调用也得到默认值。
	if got := (HeadlessRun{WorkflowID: "w"}).EffectiveSDK(); got.RSSLimitMB == nil || *got.RSSLimitMB != DefaultSDKRSSLimitMB {
		t.Fatalf("CLI 引擎调用 EffectiveSDK 也应有默认上限：%+v", got.RSSLimitMB)
	}
}

func TestNormalizeSDKRSSLimit(t *testing.T) {
	// 与默认相同：抹掉；它是唯一的改动时整份 SDK 配置收成 nil。
	got, err := NormalizeHeadlessRun(sdkRun(&HeadlessSDK{RSSLimitMB: intp(DefaultSDKRSSLimitMB)}))
	if err != nil {
		t.Fatal(err)
	}
	if got.SDK != nil {
		t.Fatalf("上限与默认相同，SDK 配置应收成 nil：%+v", got.SDK)
	}
	// 与别的改动并存：只抹掉它，别的保留。
	got, err = NormalizeHeadlessRun(sdkRun(&HeadlessSDK{Mode: "plan", RSSLimitMB: intp(DefaultSDKRSSLimitMB)}))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(got.SDK); string(b) != `{"mode":"plan"}` {
		t.Fatalf("存档里不该留默认上限：%s", b)
	}
	// 非默认的值保留；0 = 不限也要保留（指向 0 的指针不能被 omitempty 吃掉）。
	for _, v := range []int{MinSDKRSSLimitMB, 2048, 8192, MaxSDKRSSLimitMB, 0} {
		got, err := NormalizeHeadlessRun(sdkRun(&HeadlessSDK{RSSLimitMB: intp(v)}))
		if err != nil {
			t.Fatalf("%d：%v", v, err)
		}
		if got.SDK == nil || got.SDK.RSSLimitMB == nil || *got.SDK.RSSLimitMB != v {
			t.Fatalf("%d：应原样保留：%+v", v, got.SDK)
		}
		b, _ := json.Marshal(got.SDK)
		want := `{"rss_limit_mb":` + strconv.Itoa(v) + `}`
		if string(b) != want {
			t.Fatalf("%d：存档形态 %s，想要 %s", v, b, want)
		}
		var back HeadlessSDK
		if err := json.Unmarshal(b, &back); err != nil || back.RSSLimitMB == nil || *back.RSSLimitMB != v {
			t.Fatalf("%d：存取不一致：%+v %v", v, back, err)
		}
	}
	// 规整不能改动调用方的指针，结果也不与它共享。
	in := &HeadlessSDK{RSSLimitMB: intp(2048)}
	got, err = NormalizeHeadlessRun(sdkRun(in))
	if err != nil {
		t.Fatal(err)
	}
	if got.SDK.RSSLimitMB == in.RSSLimitMB {
		t.Fatal("规整结果不该和调用方共用同一个 *int")
	}
	*in.RSSLimitMB = 1
	if *got.SDK.RSSLimitMB != 2048 {
		t.Fatal("改调用方的变量，规整结果不受影响")
	}
}

func TestValidateSDKRSSLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		v       int
		wantErr bool
	}{
		{"0 = 不限", 0, false},
		{"默认值", DefaultSDKRSSLimitMB, false},
		{"下限", MinSDKRSSLimitMB, false},
		{"上限", MaxSDKRSSLimitMB, false},
		{"负数", -1, true},
		{"1 MB 连桥都起不来", 1, true},
		{"比下限小 1", MinSDKRSSLimitMB - 1, true},
		{"比上限大 1", MaxSDKRSSLimitMB + 1, true},
		{"手滑多敲几个 0", MaxSDKRSSLimitMB * 4, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NormalizeHeadlessRun(sdkRun(&HeadlessSDK{RSSLimitMB: intp(tc.v)}))
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("应合法：%v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "桥内存上限") || !strings.Contains(err.Error(), "0（不限）") {
				t.Fatalf("应报「桥内存上限」要么 0 要么在范围内：%v", err)
			}
			if strings.Contains(err.Error(), ErrInvalidLauncher.Error()) {
				t.Fatalf("面向用户的错误不该带内部前缀：%v", err)
			}
		})
	}
	// 命令拼出之前还会再调用一次 Validate（第二道关）：不经规整直接校验也一样。
	if err := (HeadlessSDK{RSSLimitMB: intp(10)}).Validate(); err == nil {
		t.Fatal("直接 Validate 也应拒绝过小的上限")
	}
}

// 旧存档没有 rss_limit_mb：读出来就是默认；接口不带它也一样。
func TestSDKRSSLimitAbsentMeansDefault(t *testing.T) {
	var s HeadlessSDK
	if err := json.Unmarshal([]byte(`{"mode":"plan"}`), &s); err != nil {
		t.Fatal(err)
	}
	if s.RSSLimitMB != nil || s.EffectiveRSSLimitMB() != DefaultSDKRSSLimitMB {
		t.Fatalf("没写就是默认：%+v", s.RSSLimitMB)
	}
	for _, bad := range []string{`{"rss_limit_mb":"big"}`, `{"rss_limit_mb":1.5}`} {
		var x HeadlessSDK
		if err := json.Unmarshal([]byte(bad), &x); err == nil {
			t.Errorf("%s 应解析失败（接口层回 400）", bad)
		}
	}
}
