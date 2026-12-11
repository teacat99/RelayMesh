package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/front"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseFrontFlagsDefaults(t *testing.T) {
	st, err := parseFrontFlags(nil, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if st.listen != ":18775" || st.opts.Upstream != "relaymesh:18775" || st.opts.ConfigPath != "/front/config.json" {
		t.Errorf("默认值不对: %+v", st)
	}
	if st.opts.DefaultHold != time.Duration(front.DefaultHoldSeconds)*time.Second {
		t.Errorf("默认等待时长不对: %s", st.opts.DefaultHold)
	}
	if st.opts.AllowOfflink {
		t.Error("默认不应放开「网络外地址」检查")
	}
}

func TestParseFrontFlagsAllowOfflink(t *testing.T) {
	st, err := parseFrontFlags([]string{"--allow-offlink"}, envMap(nil))
	if err != nil || !st.opts.AllowOfflink {
		t.Fatalf("--allow-offlink 应生效: %v %+v", err, st.opts)
	}
	st, err = parseFrontFlags(nil, envMap(map[string]string{"RELAYMESH_FRONT_ALLOW_OFFLINK": "1"}))
	if err != nil || !st.opts.AllowOfflink {
		t.Fatalf("环境变量 RELAYMESH_FRONT_ALLOW_OFFLINK=1 应生效: %v %+v", err, st.opts)
	}
	// 命令行显式关掉，优先于环境变量。
	st, err = parseFrontFlags([]string{"--allow-offlink=false"}, envMap(map[string]string{"RELAYMESH_FRONT_ALLOW_OFFLINK": "1"}))
	if err != nil || st.opts.AllowOfflink {
		t.Fatalf("命令行应优先于环境变量: %v %+v", err, st.opts)
	}
	if _, err = parseFrontFlags(nil, envMap(map[string]string{"RELAYMESH_FRONT_ALLOW_OFFLINK": "maybe"})); err == nil {
		t.Error("环境变量不是布尔值时应当报错")
	}
}

func TestParseFrontFlagsEnvAndPrecedence(t *testing.T) {
	env := envMap(map[string]string{
		"RELAYMESH_FRONT_LISTEN":       "127.0.0.1:9000",
		"RELAYMESH_FRONT_UPSTREAM":     "hub:1234",
		"RELAYMESH_FRONT_CONFIG":       "/etc/front/c.json",
		"RELAYMESH_FRONT_DEFAULT_HOLD": "12",
	})
	st, err := parseFrontFlags(nil, env)
	if err != nil {
		t.Fatal(err)
	}
	if st.listen != "127.0.0.1:9000" || st.opts.Upstream != "hub:1234" || st.opts.ConfigPath != "/etc/front/c.json" || st.opts.DefaultHold != 12*time.Second {
		t.Errorf("环境变量没有生效: %+v", st)
	}
	st, err = parseFrontFlags([]string{"--listen", ":7000", "--upstream", "other:1", "--config", "/x.json", "--default-hold", "0"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if st.listen != ":7000" || st.opts.Upstream != "other:1" || st.opts.ConfigPath != "/x.json" || st.opts.DefaultHold != 0 {
		t.Errorf("命令行应优先于环境变量（含 --default-hold 0）: %+v", st)
	}
}

func TestParseFrontFlagsRejectsBadInput(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{"等待时长超上限", []string{"--default-hold", "121"}, nil},
		{"等待时长为负", []string{"--default-hold", "-1"}, nil},
		{"环境变量里的等待时长不是整数", nil, map[string]string{"RELAYMESH_FRONT_DEFAULT_HOLD": "abc"}},
		{"上游缺端口", []string{"--upstream", "relaymesh"}, nil},
		{"监听缺端口", []string{"--listen", "localhost"}, nil},
		{"多余的位置参数", []string{"oops"}, nil},
		{"未知选项", []string{"--nope"}, nil},
	}
	for _, c := range cases {
		if _, err := parseFrontFlags(c.args, envMap(c.env)); err == nil {
			t.Errorf("%s：应当报错", c.name)
		}
	}
}

func TestServeFrontHoldsThenDeliversAndShutsDown(t *testing.T) {
	// 先占一个端口再释放，让「上游」晚点再起来。
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	upAddr := l.Addr().String()
	_ = l.Close()

	f, err := front.New(front.Options{
		Upstream:     upAddr,
		DefaultHold:  3 * time.Second,
		DialInterval: 10 * time.Millisecond,
		Logf:         func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveFront(ctx, ln, f) }()

	base := "http://" + ln.Addr().String()
	type res struct {
		body string
		code int
		err  error
	}
	got := make(chan res, 1)
	go func() {
		resp, err := http.Post(base+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if err != nil {
			got <- res{err: err}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		got <- res{string(b), resp.StatusCode, nil}
	}()

	time.Sleep(300 * time.Millisecond)
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "from-hub")
	}))
	var ul net.Listener
	for i := 0; i < 50; i++ {
		if ul, err = net.Listen("tcp", upAddr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("上游重新监听失败: %v", err)
	}
	up.Listener = ul
	up.Start()
	defer up.Close()

	select {
	case r := <-got:
		if r.err != nil || r.code != 200 || r.body != "from-hub" {
			t.Fatalf("被按住的请求应在上游起来后送达: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("等待超时")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("正常关闭不应返回错误: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("ctx 结束后 serveFront 应在几秒内返回")
	}
}

func TestFrontHealthcheck(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if code := runFrontHealthcheck([]string{"--listen", addr}, envMap(nil)); code != 0 {
		t.Errorf("端口可连时退出码应为 0，实际 %d", code)
	}
	if code := runFrontHealthcheck(nil, envMap(map[string]string{"RELAYMESH_FRONT_LISTEN": addr})); code != 0 {
		t.Errorf("环境变量里的监听地址应生效，实际 %d", code)
	}
	_ = ln.Close()
	if code := runFrontHealthcheck([]string{"--listen", addr}, envMap(nil)); code != 1 {
		t.Errorf("端口不可连时退出码应为 1，实际 %d", code)
	}
	if code := runFrontHealthcheck([]string{"--listen", "nocolon"}, envMap(nil)); code != 2 {
		t.Errorf("地址非法时退出码应为 2，实际 %d", code)
	}
}
