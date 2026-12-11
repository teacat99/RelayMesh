//go:build unix

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/fakebridge"
)

// 命令行这一层的 Max 核对开关：测试环境默认关了核对（不碰网络），这里专门验证「没人设就是严格核对」、
// off 才跳过、地址写错在启动桥之前就是用法错误——也就是 args 解析出来的两个设置真的到了运行入口。

type restSpy struct {
	mu   sync.Mutex
	auth []string
	path []string
	srv  *httptest.Server
}

func newRESTSpy(t *testing.T, body string) *restSpy {
	t.Helper()
	s := &restSpy{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.path = append(s.path, r.URL.Path)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *restSpy) hits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.auth)
}

func TestShimChecksMaxByDefault(t *testing.T) {
	spy := newRESTSpy(t, `{"items":[]}`)
	lab := newShimLab(t, fakebridge.Scenario{})
	// 覆盖成空串 = 删掉这个变量 = 命令行默认（strict）；地址指向本机的假目录。
	code, _, errText := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_MAX_CHECK": "", "RELAYMESH_SDK_BACKEND_URL": spy.srv.URL})
	if code != sdkbridge.ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, errText)
	}
	if spy.hits() != 1 {
		t.Fatalf("没有设 RELAYMESH_SDK_MAX_CHECK 时应当默认核对：公开目录被问了 %d 次", spy.hits())
	}
	if spy.auth[0] != "Bearer "+e2eKey || spy.path[0] != "/v1/models" {
		t.Errorf("请求不对：%q %q", spy.auth[0], spy.path[0])
	}
	if strings.Contains(errText, e2eKey) {
		t.Errorf("stderr 里出现了 Key")
	}
}

func TestShimMaxCheckOffNeverAsksTheCatalog(t *testing.T) {
	spy := newRESTSpy(t, `{"items":[]}`)
	lab := newShimLab(t, fakebridge.Scenario{})
	code, _, errText := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_MAX_CHECK": "off", "RELAYMESH_SDK_BACKEND_URL": spy.srv.URL})
	if code != sdkbridge.ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, errText)
	}
	if spy.hits() != 0 {
		t.Errorf("off 不该访问公开目录，实际 %d 次", spy.hits())
	}
	if !strings.Contains(errText, "没有核对 Max 状态") {
		t.Errorf("stderr 应说明没有核对：\n%s", errText)
	}
}

func TestShimUnsafeBackendURLIsAUsageErrorBeforeAnythingStarts(t *testing.T) {
	lab := newShimLab(t, fakebridge.Scenario{})
	// 非回环地址的 http：Key 会被明文发出去，必须在启动桥与发请求之前拒绝（退出码 2）。
	code, out, errText := lab.inproc(lab.hub("hi"), map[string]string{"RELAYMESH_SDK_MAX_CHECK": "", "RELAYMESH_SDK_BACKEND_URL": "http://backend.example.invalid"})
	if code != sdkbridge.ExitUsage {
		t.Fatalf("退出码 = %d，想要 %d（用法错误）\n%s", code, sdkbridge.ExitUsage, errText)
	}
	if !strings.Contains(errText, "RELAYMESH_SDK_BACKEND_URL") || !strings.Contains(errText, "https") {
		t.Errorf("stderr 应点名变量并说明要 https：\n%s", errText)
	}
	if strings.Contains(out, `"type":"system"`) {
		t.Errorf("还没开始运行，stdout 不该有 init 行：%q", out)
	}
	if recs := lab.records(); len(recs) != 0 {
		t.Errorf("不该启动桥（假桥日志里应为空），实际有 %d 条", len(recs))
	}
}
