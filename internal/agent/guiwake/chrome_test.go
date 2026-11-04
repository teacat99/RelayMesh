//go:build linux

package guiwake

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// 集成测试台：整个测试进程共用一个无头 Chrome（随机调试端口、临时用户目录、只连回环），
// 每个用例新开一个页面加载 testdata/fake-agents.html。只杀自己启动的那个进程组，绝不按名字杀进程。
// 找不到 Chrome 时（RM_TEST_CHROME 或 PATH 里的 google-chrome / chromium）整组集成测试跳过。

type chromeEnv struct {
	cmd  *exec.Cmd
	dir  string
	port int
	srv  *httptest.Server
	srvU *url.URL
}

var (
	chromeOnce sync.Once
	chromeVal  *chromeEnv
	chromeSkip string // 非空 = 跳过的理由
	chromeFail error
)

func findChrome() string {
	if p := os.Getenv("RM_TEST_CHROME"); p != "" {
		return p
	}
	for _, n := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

func startChrome() (*chromeEnv, error) {
	bin := findChrome()
	if bin == "" {
		chromeSkip = "没有找到 Chrome（设 RM_TEST_CHROME 或把 google-chrome / chromium 放进 PATH）"
		return nil, nil
	}
	dir, err := os.MkdirTemp("", "rm-guiwake-chrome-")
	if err != nil {
		return nil, err
	}
	logf, _ := os.Create(filepath.Join(dir, "chrome.log"))
	cmd := exec.Command(bin,
		"--headless=new", "--remote-debugging-port=0", "--user-data-dir="+filepath.Join(dir, "profile"),
		"--no-first-run", "--no-default-browser-check", "--disable-gpu", "--disable-extensions",
		"--disable-background-networking", "--disable-sync", "--window-size=1000,700",
		"--no-sandbox", // 以 root 运行测试时 Chrome 要求；页面只加载本机回环上的测试页
		"about:blank")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	env := &chromeEnv{cmd: cmd, dir: dir}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		f, err := os.Open(filepath.Join(dir, "profile", "DevToolsActivePort"))
		if err == nil {
			line, _ := bufio.NewReader(f).ReadString('\n')
			_ = f.Close()
			if port, perr := strconv.Atoi(strings.TrimSpace(line)); perr == nil && port > 0 {
				env.port = port
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if env.port == 0 {
		env.stop()
		return nil, fmt.Errorf("Chrome 没有在 20 秒内给出调试端口（日志在 %s）", filepath.Join(dir, "chrome.log"))
	}
	page, err := os.ReadFile("testdata/fake-agents.html")
	if err != nil {
		env.stop()
		return nil, err
	}
	env.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/fake-agents.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	}))
	env.srvU, _ = url.Parse(env.srv.URL)
	return env, nil
}

func (e *chromeEnv) stop() {
	if e.srv != nil {
		e.srv.Close()
	}
	if e.cmd != nil && e.cmd.Process != nil {
		_ = syscall.Kill(-e.cmd.Process.Pid, syscall.SIGKILL) // 只杀自己启动的进程组
		_, _ = e.cmd.Process.Wait()
	}
	_ = os.RemoveAll(e.dir)
}

func TestMain(m *testing.M) {
	code := m.Run()
	if chromeVal != nil {
		chromeVal.stop()
	}
	os.Exit(code)
}

func sharedChrome(t *testing.T) *chromeEnv {
	t.Helper()
	chromeOnce.Do(func() { chromeVal, chromeFail = startChrome() })
	if chromeFail != nil {
		t.Fatalf("启动 Chrome 失败：%v", chromeFail)
	}
	if chromeVal == nil {
		t.Skip(chromeSkip)
	}
	return chromeVal
}

// ---- 一个用例的场景 ----

type fakeSent struct {
	Conv string `json:"conv"`
	Repo string `json:"repo"`
	Text string `json:"text"`
}

type fakeConv struct {
	ID      string `json:"id"`
	Repo    string `json:"repo"`
	State   string `json:"state"`
	Bubbles int    `json:"bubbles"`
}

type fakeState struct {
	// Inputs：页面收到的带内容的输入事件个数。点发送之前的拒绝只要不是输入阶段本身的问题，都应是 0——「根本没开始输入」。
	Inputs      int                    `json:"inputs"`
	Sent        []fakeSent             `json:"sent"`
	Selected    *string                `json:"selected"`
	NewComposer *struct{ Repo string } `json:"newComposer"`
	Drafts      map[string]string      `json:"drafts"`
	Convs       []fakeConv             `json:"convs"`
}

type scene struct {
	t      *testing.T
	env    *chromeEnv
	dir    string // Agent 数据目录
	pageID string
	ctl    *cdpConn // 测试自己的控制连接（设定页面状态、读取状态）
	ex     *Executor
	n      int
}

// newScene 新开一个页面、写好同意文件（允许全部动作）、构造执行器。cfg 是页面的初始配置（见 fake-agents.html 开头的说明）。
func newScene(t *testing.T, cfg map[string]any) *scene {
	t.Helper()
	env := sharedChrome(t)
	s := &scene{t: t, env: env, dir: t.TempDir()}

	// 新开页面
	req, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("http://127.0.0.1:%d/json/new?%s/fake-agents.html", env.port, env.srv.URL), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("新开页面失败：%v", err)
	}
	var tg Target
	if err := json.NewDecoder(resp.Body).Decode(&tg); err != nil {
		t.Fatalf("解析新页面失败：%v", err)
	}
	_ = resp.Body.Close()
	s.pageID = tg.ID
	t.Cleanup(func() {
		if s.ctl != nil {
			s.ctl.close()
		}
		if r, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/close/%s", env.port, s.pageID)); err == nil {
			_ = r.Body.Close()
		}
	})
	ctx := context.Background()
	s.ctl, err = dialCDP(ctx, tg.WebSocketDebuggerURL, 5*time.Second)
	if err != nil {
		t.Fatalf("连接页面失败：%v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var ready bool
		if err := s.ctl.evaluate(ctx, `document.readyState === 'complete' && typeof window.__reset === 'function'`, &ready); err == nil && ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("测试页面没有就绪")
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.reset(cfg)

	s.writeConsent(Consent{Enabled: true, Allow: []string{termproto.GuiOpProbe, termproto.GuiOpResume, termproto.GuiOpNew}})
	s.ex = New(Options{DataDir: s.dir, Timing: fastTiming()})
	return s
}

// writeConsent 写同意文件：端点指向测试 Chrome，页面按测试页的地址匹配；其余字段取调用方给的。
func (s *scene) writeConsent(c Consent) {
	s.t.Helper()
	c.Endpoint = fmt.Sprintf("http://127.0.0.1:%d", s.env.port)
	if c.Page == nil {
		c.Page = &PageSpec{Title: "Cursor Agents", URLPattern: "^" + regexpQuote(s.env.srv.URL) + "/fake-agents\\.html"}
	}
	if err := WriteConsent(s.dir, c); err != nil {
		s.t.Fatalf("写同意文件失败：%v", err)
	}
}

func regexpQuote(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.+*?()|[]{}^$`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *scene) reset(cfg map[string]any) {
	s.t.Helper()
	raw, _ := json.Marshal(cfg)
	var ok bool
	if err := s.ctl.evaluate(context.Background(), "window.__blocker = false; window.__reset("+string(raw)+")", &ok); err != nil || !ok {
		s.t.Fatalf("设定页面状态失败：%v", err)
	}
}

func (s *scene) state() fakeState {
	s.t.Helper()
	var st fakeState
	if err := s.ctl.evaluate(context.Background(), "window.__state()", &st); err != nil {
		s.t.Fatalf("读取页面状态失败：%v", err)
	}
	return st
}

func (s *scene) eval(expr string, out any) {
	s.t.Helper()
	if err := s.ctl.evaluate(context.Background(), expr, out); err != nil {
		s.t.Fatalf("页面求值失败：%v", err)
	}
}

func (s *scene) idem() string {
	s.n++
	return fmt.Sprintf("idem-%s-%04d", strings.ReplaceAll(strings.ToLower(s.t.Name()), "/", "_")[:min(12, len(s.t.Name()))], s.n) + "-padding"
}

func (s *scene) do(req termproto.GuiReq) termproto.GuiRes {
	s.t.Helper()
	req.T = termproto.TGuiReq
	if req.Req == 0 {
		req.Req = uint32(s.n + 1)
	}
	return s.ex.Do(context.Background(), req)
}

func (s *scene) probe(conv string) termproto.GuiRes {
	return s.do(termproto.GuiReq{Op: termproto.GuiOpProbe, Conv: conv})
}

func (s *scene) resume(conv, text string) termproto.GuiRes {
	return s.do(termproto.GuiReq{Op: termproto.GuiOpResume, Idem: s.idem(), Conv: conv, Text: text})
}

func (s *scene) newConv(repo, text string) termproto.GuiRes {
	return s.do(termproto.GuiReq{Op: termproto.GuiOpNew, Idem: s.idem(), Repo: repo, Text: text})
}

// convsCfg 造 n 个已完成的会话配置。
func convsCfg(ids ...string) []map[string]any {
	var out []map[string]any
	for _, id := range ids {
		out = append(out, map[string]any{"id": id})
	}
	return out
}
