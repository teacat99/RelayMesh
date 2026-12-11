package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/front"
)

const frontUsage = `RelayMesh 升级前置门（relaymesh front）

坐在外部反代与 Hub 之间的常驻薄代理。Hub 升级重启的那十来秒里，不让请求撞上 502：
请求先被「按住」，每 0.2 秒试一次连接 Hub，连上就原样转发；等了设置里的时长仍没起来，才回一条
「升级中，约 N 秒后再试（本次调用未执行）」。升级只重启 Hub，前置门自己常驻不动。

用法：
  relaymesh front [选项]            启动前置门
  relaymesh front healthcheck [--listen ADDR]
                                    本机探测前置门的监听端口是否可连（给容器 healthcheck 用，退出码 0 / 1）

选项（命令行优先于环境变量，环境变量优先于默认值）：
  --listen ADDR        监听地址（环境变量 RELAYMESH_FRONT_LISTEN，默认 :18775）
  --upstream HOST:PORT Hub 地址，写容器网络里的名字与端口，不要经宿主端口映射
                       （RELAYMESH_FRONT_UPSTREAM，默认 relaymesh:18775）
  --config PATH        Hub 写的动态配置文件，里面有设置页里的等待时长
                       （RELAYMESH_FRONT_CONFIG，默认 /front/config.json；请以「目录」挂载，不要挂单个文件）
  --default-hold SEC   配置文件缺失 / 损坏时请求最多被按住的秒数，0～120
                       （RELAYMESH_FRONT_DEFAULT_HOLD，默认 30）
  --allow-offlink      允许上游名字解析到「不在本机直连网络里」的地址。默认不允许：Hub 容器停掉后，
                       容器网络里的名字会被转发给外部 DNS，个别网络（运营商劫持、代理软件的 fake-IP）会为
                       任何名字返回一个连得上的假地址，前置门去连它就既不按住、又让请求被掐断。
                       上游写成 IP 地址时不做这个检查。（RELAYMESH_FRONT_ALLOW_OFFLINK=1）
`

// frontSettings 是 `relaymesh front` 解析好的运行参数。
type frontSettings struct {
	listen string
	opts   front.Options
}

// parseFrontFlags 解析命令行与环境变量（getenv 可注入，便于测试）。
func parseFrontFlags(args []string, getenv func(string) string) (frontSettings, error) {
	envOr := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	defHold := front.DefaultHoldSeconds
	if v := strings.TrimSpace(getenv("RELAYMESH_FRONT_DEFAULT_HOLD")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return frontSettings{}, fmt.Errorf("环境变量 RELAYMESH_FRONT_DEFAULT_HOLD=%q 不是整数", v)
		}
		defHold = n
	}
	defAllowOff := false
	if v := strings.TrimSpace(getenv("RELAYMESH_FRONT_ALLOW_OFFLINK")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return frontSettings{}, fmt.Errorf("环境变量 RELAYMESH_FRONT_ALLOW_OFFLINK=%q 不是布尔值（1 / 0 / true / false）", v)
		}
		defAllowOff = b
	}

	fs := flag.NewFlagSet("relaymesh front", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprint(os.Stderr, frontUsage) }
	listen := fs.String("listen", envOr("RELAYMESH_FRONT_LISTEN", ":18775"), "监听地址")
	upstream := fs.String("upstream", envOr("RELAYMESH_FRONT_UPSTREAM", "relaymesh:18775"), "Hub 地址 host:port")
	cfgPath := fs.String("config", envOr("RELAYMESH_FRONT_CONFIG", "/front/config.json"), "动态配置文件路径")
	hold := fs.Int("default-hold", defHold, "配置文件缺失 / 损坏时的等待秒数")
	allowOff := fs.Bool("allow-offlink", defAllowOff, "允许上游名字解析到不在直连网络里的地址")
	if err := fs.Parse(args); err != nil {
		return frontSettings{}, err
	}
	if fs.NArg() > 0 {
		return frontSettings{}, fmt.Errorf("多余的参数：%s", strings.Join(fs.Args(), " "))
	}
	if *hold < 0 || *hold > front.MaxHoldSeconds {
		return frontSettings{}, fmt.Errorf("--default-hold 必须在 0～%d 之间，实际 %d", front.MaxHoldSeconds, *hold)
	}
	if _, _, err := net.SplitHostPort(*upstream); err != nil {
		return frontSettings{}, fmt.Errorf("--upstream 必须是 host:port：%v", err)
	}
	if _, _, err := net.SplitHostPort(*listen); err != nil {
		return frontSettings{}, fmt.Errorf("--listen 必须是 [host]:port：%v", err)
	}
	return frontSettings{
		listen: *listen,
		opts: front.Options{
			Upstream:     *upstream,
			ConfigPath:   *cfgPath,
			DefaultHold:  time.Duration(*hold) * time.Second,
			AllowOfflink: *allowOff,
		},
	}, nil
}

// runFront 实现 `relaymesh front`，返回进程退出码。
func runFront(args []string) int {
	if len(args) > 0 && args[0] == "healthcheck" {
		return runFrontHealthcheck(args[1:], os.Getenv)
	}
	st, err := parseFrontFlags(args, os.Getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 2
	}
	f, err := front.New(st.opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	defer f.Close()

	ln, err := net.Listen("tcp", st.listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: 无法监听 %s：%v\n", st.listen, err)
		return 1
	}
	log.Printf("[front] 升级前置门已启动：监听 %s → 上游 %s，配置文件 %s，默认等待 %s（版本 %s）",
		ln.Addr(), st.opts.Upstream, st.opts.ConfigPath, st.opts.DefaultHold, version)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serveFront(ctx, ln, f); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	log.Printf("[front] 已退出")
	return 0
}

// serveFront 在 ln 上提供前置门，直到 ctx 结束；退出时先让在途请求有几秒收尾，再强制关闭。
func serveFront(ctx context.Context, ln net.Listener, f *front.Front) error {
	srv := &http.Server{
		Handler: f,
		// 只限制「把请求头发完」的时间；读写不设上限——MCP 的长等待与 SSE 实时流本来就可以很久。
		ReadHeaderTimeout: 20 * time.Second,
		ErrorLog:          log.New(discardWriter{}, "", 0),
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		_ = srv.Close()
	}
	return nil
}

// discardWriter 丢掉 http.Server 自己的错误日志：它会把请求相关的细节（含路径）写出来，而 MCP 令牌可能就在路径里。
type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// runFrontHealthcheck 实现 `relaymesh front healthcheck`：连一下前置门自己的监听端口。
func runFrontHealthcheck(args []string, getenv func(string) string) int {
	fs := flag.NewFlagSet("relaymesh front healthcheck", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	def := ":18775"
	if v := strings.TrimSpace(getenv("RELAYMESH_FRONT_LISTEN")); v != "" {
		def = v
	}
	listen := fs.String("listen", def, "前置门的监听地址")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	host, port, err := net.SplitHostPort(*listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: --listen 必须是 [host]:port：%v\n", err)
		return 2
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 2*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "前置门不可连：%v\n", err)
		return 1
	}
	_ = c.Close()
	return 0
}
