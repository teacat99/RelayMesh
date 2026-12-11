package fakebridge

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 环境变量：场景（内联 JSON 或文件路径）与请求日志路径。它们要靠垫片的 --pass-env（RELAYMESH_SDK_PASS_ENV）
// 才能穿过环境白名单传给桥——这正好验证了白名单与放行机制。
const (
	EnvScenario = "FAKEBRIDGE_SCENARIO"
	EnvLog      = "FAKEBRIDGE_LOG"
)

// Config 是假桥的启动参数。
type Config struct {
	Host      string
	Port      int
	Workspace string
	StateRoot string
	Scenario  Scenario
	LogPath   string
}

// parseArgs 严格解析桥的命令行：只认 --host / --port / --workspace / --state-root（空格或 = 两种写法）。
func parseArgs(args []string) (Config, error) {
	cfg := Config{Host: "127.0.0.1"}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, val, hasVal := strings.Cut(a, "=")
		take := func() (string, error) {
			if hasVal {
				return val, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("参数 %s 缺少取值", name)
			}
			i++
			return args[i], nil
		}
		var err error
		switch name {
		case "--host":
			cfg.Host, err = take()
		case "--port":
			var p string
			if p, err = take(); err == nil {
				cfg.Port, err = strconv.Atoi(p)
			}
		case "--workspace":
			cfg.Workspace, err = take()
		case "--state-root":
			cfg.StateRoot, err = take()
		default:
			err = fmt.Errorf("未知参数 %q", a)
		}
		if err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}

// Main 是假桥的进程入口，返回退出码。
func Main(args []string) int {
	cfg, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakebridge:", err)
		return 2
	}
	sc, err := LoadScenario(os.Getenv(EnvScenario))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	cfg.Scenario = sc
	cfg.LogPath = os.Getenv(EnvLog)
	return Run(cfg, os.Stderr)
}

// Run 跑一个假桥直到收到 Shutdown / 信号，返回退出码。
func Run(cfg Config, stderr io.Writer) int {
	sc := cfg.Scenario
	if sc.IgnoreSigterm {
		signal.Ignore(syscall.SIGTERM)
	}
	log, err := openLog(cfg.LogPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	defer log.close()

	// 只记环境变量的名字（不记值）与 CURSOR_API_KEY 的长度，供白名单断言。
	var names []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	wd, _ := os.Getwd()
	log.add("start", map[string]any{
		"args": os.Args[1:], "envNames": names, "cwd": wd,
		"keyInEnv": os.Getenv("CURSOR_API_KEY") != "", "keyLen": len(os.Getenv("CURSOR_API_KEY")),
		"workspace": cfg.Workspace, "stateRoot": cfg.StateRoot,
		"tmpdir": os.Getenv("TMPDIR"), "tmpEntries": tmpEntries(), // 垫片给桥的私有 TMPDIR 及启动时它里面已有的东西（应当是空的）
	})

	if e := sc.EarlyExit; e != nil {
		if e.Stderr != "" {
			fmt.Fprintln(stderr, e.Stderr)
		}
		return e.Code
	}

	if cfg.StateRoot == "" {
		cfg.StateRoot, err = os.MkdirTemp("", "fakebridge-state-")
		if err != nil {
			fmt.Fprintln(stderr, "fakebridge:", err)
			return 2
		}
	}
	if err := os.MkdirAll(cfg.StateRoot, 0o700); err != nil {
		fmt.Fprintln(stderr, "fakebridge: 建不了 state-root：", err)
		return 2
	}

	token := randHex(24)
	srv := newServer(sc, token, log, cfg.Workspace, cfg.StateRoot)
	srv.loadAgents()

	ln, err := net.Listen("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	if err != nil {
		fmt.Fprintln(stderr, "fakebridge: 监听失败：", err)
		return 2
	}
	port := ln.Addr().(*net.TCPAddr).Port

	ready, err := srv.readyJSON(cfg, port)
	if err != nil {
		fmt.Fprintln(stderr, "fakebridge:", err)
		return 2
	}

	httpSrv := &http.Server{Handler: srv}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpSrv.Serve(ln) }()

	if !sc.NoReady {
		if sc.ReadyDelayMs > 0 {
			time.Sleep(time.Duration(sc.ReadyDelayMs) * time.Millisecond)
		}
		fmt.Fprintf(stderr, "cursor-sdk-bridge ready %s\n", ready)
	}

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	reason := ""
	for reason == "" {
		select {
		case <-srv.shutdown:
			reason = "shutdown"
		case sig := <-sigCh:
			if sc.IgnoreSigterm && sig == syscall.SIGTERM {
				log.add("ignored-signal", map[string]any{"signal": sig.String()})
				continue
			}
			reason = sig.String()
		case err := <-serveErr:
			reason = "serve-error: " + fmt.Sprint(err)
		}
	}
	log.add("exit", map[string]any{"reason": reason})
	_ = httpSrv.Close()
	// 真桥正常退出会删掉自己的令牌目录（被 SIGKILL / 崩溃时删不了）；假桥照样学：正常路径删，Crash 路径（os.Exit）不删。
	if srv.tokenDir != "" {
		_ = os.RemoveAll(srv.tokenDir)
	}
	return 0
}

// tmpEntries 返回 TMPDIR 下现有条目的名字（最多 50 个，已排序）；TMPDIR 没设（落到系统的 /tmp）就不列，免得几千条。
func tmpEntries() []string {
	dir := os.Getenv("TMPDIR")
	if dir == "" {
		return nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if len(names) > 50 {
		names = names[:50]
	}
	return names
}

// readyJSON 生成 ready 行的 JSON，并按 TokenMode 准备令牌文件。
func (s *Server) readyJSON(cfg Config, port int) (string, error) {
	tokenFile := ""
	if s.sc.TokenMode != "inline" {
		dir, err := os.MkdirTemp("", "cursor-sdk-bridge-")
		if err != nil {
			return "", err
		}
		s.tokenDir = dir
		tokenFile = filepath.Join(dir, "token")
		switch s.sc.TokenMode {
		case "missing":
			// 不写文件
		case "empty":
			if err := os.WriteFile(tokenFile, nil, 0o600); err != nil {
				return "", err
			}
		case "loose":
			if err := os.WriteFile(tokenFile, []byte(s.token+"\n"), 0o600); err != nil {
				return "", err
			}
			if err := os.Chmod(tokenFile, 0o644); err != nil {
				return "", err
			}
		case "group":
			// 只有组可读（其他人没有权限）：也不安全。
			if err := os.WriteFile(tokenFile, []byte(s.token+"\n"), 0o600); err != nil {
				return "", err
			}
			if err := os.Chmod(tokenFile, 0o640); err != nil {
				return "", err
			}
		case "spaced":
			if err := os.WriteFile(tokenFile, []byte("abc def\n"), 0o600); err != nil {
				return "", err
			}
		case "huge":
			if err := os.WriteFile(tokenFile, []byte(strings.Repeat("a", 8192)+"\n"), 0o600); err != nil {
				return "", err
			}
		case "symlink":
			real := filepath.Join(dir, "real-token")
			if err := os.WriteFile(real, []byte(s.token+"\n"), 0o600); err != nil {
				return "", err
			}
			if err := os.Symlink(real, tokenFile); err != nil {
				return "", err
			}
		default:
			if err := os.WriteFile(tokenFile, []byte(s.token+"\n"), 0o600); err != nil {
				return "", err
			}
		}
	}
	m := map[string]any{
		"schemaVersion": 1, "serverVersion": s.sc.bridgeVersion(), "pid": os.Getpid(),
		"transport": "tcp", "protocol": "connect", "host": cfg.Host, "port": port,
		"url":          "http://" + net.JoinHostPort(cfg.Host, strconv.Itoa(port)),
		"workspaceRef": cfg.Workspace, "stateRoot": cfg.StateRoot,
		"maxConcurrentAgents": 8, "maxMessageBytes": 33554432,
	}
	if s.sc.TokenMode == "inline" {
		m["authToken"] = s.token
	} else {
		m["authTokenFile"] = tokenFile
	}
	for k, v := range s.sc.Ready {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
