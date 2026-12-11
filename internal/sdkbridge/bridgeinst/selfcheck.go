package bridgeinst

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
)

// SelfCheckResult 是握手自检拿到的信息。
type SelfCheckResult struct {
	BridgeVersion string   `json:"bridge_version"`
	Protocol      string   `json:"protocol"`
	Capabilities  []string `json:"capabilities,omitempty"`
	Millis        int64    `json:"start_ms"`
}

// selfCheck 用垫片平时启动桥的同一套机制（sdkbridge.Launch）启动 exe：私有的工作目录 / 状态目录 / HOME / TMPDIR、Ping + GetVersion、
// 协议版本与必需能力的闸，再 Shutdown。握手用的是桥自己生成的本地令牌，**不需要 Cursor 的 API Key，不花额度**；环境里也一个 Key 都不给。
// 失败报 selfcheck_failed（消息里带脱敏后的桥输出末尾几行）。
func (c Config) selfCheck(ctx context.Context, root string, exe string) (SelfCheckResult, error) {
	var res SelfCheckResult
	ctx, cancel := context.WithTimeout(ctx, c.SelfCheckTimeout)
	defer cancel()

	tmp, err := os.MkdirTemp(root, ".check-")
	if err != nil {
		return res, wrapf(CodeLocalIO, err, "建自检的临时目录失败：%v", err)
	}
	defer os.RemoveAll(tmp)
	dirs := map[string]string{}
	for _, n := range []string{"ws", "state", "home", "tmp"} {
		d := filepath.Join(tmp, n)
		if err := os.Mkdir(d, 0o700); err != nil {
			return res, wrapf(CodeLocalIO, err, "建自检的临时目录失败：%v", err)
		}
		dirs[n] = d
	}

	// 基础环境：本机环境，但 HOME / TMPDIR 换成私有目录，其余由 BuildBridgeEnv 的白名单挑选；CURSOR_API_KEY 一律不带。
	var base []string
	src := c.Env
	if src == nil {
		src = os.Environ()
	}
	for _, kv := range src {
		name, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(name) {
		case "HOME", "TMPDIR", "CURSOR_API_KEY", "USERPROFILE", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME":
			continue
		}
		base = append(base, kv)
	}
	base = append(base, "HOME="+dirs["home"], "TMPDIR="+dirs["tmp"])
	var pass []string
	for _, kv := range c.selfCheckEnv {
		base = append(base, kv)
		name, _, _ := strings.Cut(kv, "=")
		pass = append(pass, name)
	}

	start := c.now()
	startTimeout := 15 * time.Second
	if c.SelfCheckTimeout < startTimeout {
		startTimeout = c.SelfCheckTimeout
	}
	b, err := sdkbridge.Launch(ctx, sdkbridge.LaunchConfig{
		BinPath:       exe,
		Workspace:     dirs["ws"],
		StateRoot:     dirs["state"],
		Env:           sdkbridge.BuildBridgeEnv(base, "", false, pass),
		StartTimeout:  startTimeout,
		ShutdownGrace: 2 * time.Second,
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			return res, errf(CodeSelfcheckFailed, "握手自检超过 %d 秒仍没有完成", int(c.SelfCheckTimeout/time.Second))
		}
		if parent := ctx.Err(); parent != nil {
			return res, wrapf(CodeSelfcheckFailed, err, "握手自检被取消")
		}
		return res, wrapf(CodeSelfcheckFailed, err, "桥启动或握手失败：%s", clipText(c.Out.red.Scrub(err.Error()), 700))
	}
	res.Millis = c.now().Sub(start).Milliseconds()
	res.BridgeVersion, res.Protocol, res.Capabilities = b.Version.Bridge, b.Version.Protocol, b.Version.Capabilities
	_ = b.Close()
	return res, nil
}
