package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
)

// `bridge` 子命令（#384 二期）：核对、安装、更新、回退官方 SDK Bridge。实现在 internal/sdkbridge/bridgeinst，这里只做命令行与输出。
//
//	bridge status   [--json] [--quick] [--state-dir D] [--bridge-bin P]   不联网、不启动桥：垫片 / 桥 / Key / 资源 / 隐患
//	bridge check    [--json] [--probe] [--state-dir D] [--mirror 名字=前缀]…
//	bridge install  [--json] [--version latest|X.Y.Z] [--source auto|github|<镜像名>] [--force] [--archive-sha256 H] [--mirror …]…
//	bridge rollback [--json] [--state-dir D]
//
// --json 时每行一个对象：{"event":"phase|progress|probe|trust|warning|done|error",…}，最后一行必是 done 或 error（带稳定的 code）。
// 退出码：0 成功（已经是最新也算 0，最后一行仍是 error/already_latest）；1 失败；2 参数错误；130 被取消。

// shimCapabilities 是垫片声明的能力（bridge status --json 的 capabilities）：Hub 据此判断这台主机的垫片能做什么。只增不改名。
var shimCapabilities = []string{"bridge-install-v1", "key-ticket-v1", "agents-list-v1"}

type bridgeOptions struct {
	sub        string
	help       bool
	json       bool
	quick      bool
	force      bool
	probe      bool
	stateDir   string
	bridgeBin  string // --bridge-bin
	mirrors    []string
	source     string
	version    string
	archiveSHA string
}

// bridgeFlags 是 bridge 子命令认识的参数；每个子命令只接受其中的一部分（见 bridgeAllowed）。
var bridgeFlags = map[string]flagKind{
	"--json": kindBool, "--quick": kindBool, "--force": kindBool, "-f": kindBool, "--probe": kindBool,
	"--help": kindBool, "-h": kindBool,
	"--state-dir": kindValue, "--bridge-bin": kindValue, "--mirror": kindValue, "--source": kindValue,
	"--version": kindValue, "--archive-sha256": kindValue,
}

var bridgeAllowed = map[string]map[string]bool{
	"status":   {"--json": true, "--quick": true, "--state-dir": true, "--bridge-bin": true},
	"check":    {"--json": true, "--probe": true, "--state-dir": true, "--mirror": true},
	"install":  {"--json": true, "--state-dir": true, "--mirror": true, "--source": true, "--version": true, "--force": true, "-f": true, "--archive-sha256": true},
	"rollback": {"--json": true, "--state-dir": true},
}

func parseBridgeArgs(args []string, getenv func(string) string) (*bridgeOptions, error) {
	o := &bridgeOptions{
		stateDir:   strings.TrimSpace(getenv("RELAYMESH_SDK_STATE_DIR")),
		archiveSHA: strings.TrimSpace(getenv("RELAYMESH_SDK_BRIDGE_ARCHIVE_SHA256")),
	}
	if len(args) == 0 {
		return nil, argErrorf("bridge 缺少子命令：status / check / install / rollback（bridge --help 看用法）")
	}
	switch args[0] {
	case "status", "check", "install", "rollback":
		o.sub = args[0]
	case "help", "--help", "-h":
		o.help = true
		return o, nil
	default:
		return nil, argErrorf("bridge 不认识的子命令 %q：可用 status / check / install / rollback", args[0])
	}
	allowed := bridgeAllowed[o.sub]
	for i := 1; i < len(args); i++ {
		a := args[i]
		name, val, hasVal := strings.Cut(a, "=")
		kind, known := bridgeFlags[name]
		if name == "--help" || name == "-h" {
			o.help = true
			return o, nil
		}
		if !known || !allowed[name] {
			return nil, argErrorf("bridge %s 不接受参数 %q（bridge --help 看用法）", o.sub, clipArg(a))
		}
		if kind == kindValue {
			if !hasVal {
				if i+1 >= len(args) {
					return nil, argErrorf("参数 %s 缺少值", name)
				}
				i++
				val = args[i]
			}
		} else if hasVal {
			return nil, argErrorf("参数 %s 不接受值", name)
		}
		switch name {
		case "--json":
			o.json = true
		case "--quick":
			o.quick = true
		case "--force", "-f":
			o.force = true
		case "--probe":
			o.probe = true
		case "--state-dir":
			o.stateDir = strings.TrimSpace(val)
		case "--bridge-bin":
			o.bridgeBin = strings.TrimSpace(val)
		case "--mirror":
			o.mirrors = append(o.mirrors, val)
		case "--source":
			o.source = strings.TrimSpace(val)
		case "--version":
			o.version = strings.TrimSpace(val)
		case "--archive-sha256":
			o.archiveSHA = strings.TrimSpace(val)
		}
	}
	return o, nil
}

// clipArg 把出错的参数截短（镜像前缀可能带令牌：只留等号之前的部分）。
func clipArg(a string) string {
	if i := strings.Index(a, "="); i >= 0 {
		return a[:i] + "=…"
	}
	if len(a) > 40 {
		return a[:40] + "…"
	}
	return a
}

func wantsJSON(args []string) bool {
	for _, a := range args {
		if a == "--json" {
			return true
		}
	}
	return false
}

// bridgeMain 是 bridge 子命令的入口：参数、环境与输出都由调用方给。
func bridgeMain(ctx context.Context, args []string, env []string, stdout, stderr io.Writer) int {
	getenv := envLookup(env)
	o, err := parseBridgeArgs(args, getenv)
	if err != nil {
		if wantsJSON(args) {
			em := bridgeinst.NewEmitter(stdout, true, nil)
			em.Fail("bridge", &bridgeinst.Error{Code: bridgeinst.CodeInvalidArgument, Message: err.Error()})
		} else {
			fmt.Fprintln(stderr, "[relaymesh-sdk-agent] bridge 用法错误："+err.Error())
		}
		return sdkbridge.ExitUsage
	}
	if o.help {
		fmt.Fprint(stdout, bridgeUsage)
		return sdkbridge.ExitOK
	}

	home := getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	stateDir := o.stateDir
	if stateDir == "" {
		stateDir = defaultStateDir(getenv, home)
	}
	if stateDir == "" {
		fmt.Fprintln(stderr, "[relaymesh-sdk-agent] 取不到状态目录：用 --state-dir 或 RELAYMESH_SDK_STATE_DIR 指定")
		return sdkbridge.ExitUsage
	}
	if abs, err := filepath.Abs(stateDir); err == nil {
		stateDir = abs
	}

	red := bridgeinst.NewRedactor()
	em := bridgeinst.NewEmitter(stdout, o.json, red)
	var mirrors []bridgeinst.Mirror
	for _, spec := range o.mirrors {
		m, err := bridgeinst.ParseMirror(spec, false)
		if err != nil {
			em.Fail(o.sub, err)
			return sdkbridge.ExitUsage
		}
		mirrors = append(mirrors, m)
	}
	cfg := bridgeinst.Config{
		StateDir:      stateDir,
		Out:           em,
		Mirrors:       mirrors,
		ArchiveSHA256: o.archiveSHA,
		UserAgent:     "relaymesh-sdk-agent/" + sdkbridge.ShimVersion,
		Env:           env,
	}

	switch o.sub {
	case "status":
		return bridgeStatus(o, cfg, em, getenv, home, stdout)
	case "check":
		res, err := cfg.Check(ctx, o.probe)
		return finishBridge(ctx, em, "check", res, err, checkText(res))
	case "install":
		res, err := cfg.Install(ctx, bridgeinst.InstallOptions{Version: o.version, Source: o.source, Force: o.force})
		return finishBridge(ctx, em, "install", res, err, installText(res))
	default: // rollback
		res, err := cfg.Rollback(ctx)
		return finishBridge(ctx, em, "rollback", res, err, rollbackText(res))
	}
}

// finishBridge 写最后一行（done 或 error）并给出退出码。
func finishBridge(ctx context.Context, em *bridgeinst.Emitter, action string, result any, err error, text string) int {
	if err == nil {
		em.Done(action, result, text)
		return sdkbridge.ExitOK
	}
	if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
		em.Fail(action, &bridgeinst.Error{Code: bridgeinst.CodeCancelled, Message: "已取消", Err: err})
		return sdkbridge.ExitCancelled
	}
	em.Fail(action, err)
	switch bridgeinst.CodeOf(err) {
	case bridgeinst.CodeAlreadyLatest:
		return sdkbridge.ExitOK // 没做事、也不是故障
	case bridgeinst.CodeInvalidArgument:
		return sdkbridge.ExitUsage
	}
	return sdkbridge.ExitFailure
}

// ---- status ----

type shimInfo struct {
	Version        string `json:"version"`
	Path           string `json:"path,omitempty"`
	OS             string `json:"os"`
	Arch           string `json:"arch"`
	Protocol       string `json:"protocol"`
	VerifiedBridge string `json:"verified_bridge"`
}

type keyInfo struct {
	Ready   bool   `json:"ready"`
	Source  string `json:"source"` // file（--key-file / RELAYMESH_SDK_KEY_FILE）| env（CURSOR_API_KEY）| default-file | none
	Path    string `json:"path,omitempty"`
	Problem string `json:"problem,omitempty"`
}

type resourceInfo struct {
	MaxRuns    int `json:"max_runs"`     // 0 = 不限
	SlotsInUse int `json:"slots_in_use"` // -1 = 不统计（不限并发 / 平台不支持）
	RSSLimitMB int `json:"rss_limit_mb"` // 0 = 不限
}

type statusResult struct {
	Shim         shimInfo                `json:"shim"`
	StateDir     string                  `json:"state_dir"`
	Bridge       bridgeinst.BridgeStatus `json:"bridge"`
	Key          keyInfo                 `json:"key"`
	Resources    resourceInfo            `json:"resources"`
	Hazards      []bridgeinst.Hazard     `json:"hazards"`
	Capabilities []string                `json:"capabilities"`
}

// lookPathEnv 在 getenv("PATH") 里找可执行文件：规则与 exec.LookPath 一样（普通文件、有执行位），但按调用方给的环境而不是本进程的环境
// （realMain 的环境是参数传进来的，测试可以隔离）；相对路径的 PATH 项一律跳过——不从当前目录里找桥。运行（buildRunConfig）与 status 共用它，
// 所以 status 说「会用哪个桥」与运行时实际用的永远是同一个。
func lookPathEnv(getenv func(string) string) func(string) (string, error) {
	return func(file string) (string, error) {
		notFound := &exec.Error{Name: file, Err: exec.ErrNotFound}
		if strings.ContainsRune(file, filepath.Separator) {
			if isExecutableFile(file) {
				return file, nil
			}
			return "", notFound
		}
		for _, dir := range filepath.SplitList(getenv("PATH")) {
			if dir == "" || !filepath.IsAbs(dir) {
				continue
			}
			if p := filepath.Join(dir, file); isExecutableFile(p) {
				return p, nil
			}
		}
		return "", notFound
	}
}

func isExecutableFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

// describeKey 判断 Key 是否就绪与来源。它与运行时走同一个 resolveKey（所以文件权限不对这里也会报），但**从不输出值**。
func describeKey(keyFile string, getenv func(string) string, home string) keyInfo {
	source, path := "none", ""
	switch {
	case keyFile != "":
		source, path = "file", keyFile
	case strings.TrimSpace(getenv(envKeyVariable)) != "":
		source = "env"
	default:
		if def := defaultKeyPath(home); def != "" {
			if _, err := os.Lstat(def); err == nil {
				source, path = "default-file", def
			}
		}
	}
	key, err := resolveKey(keyFile, getenv, home)
	_ = key // 只看有没有、对不对；值马上丢掉
	if err != nil {
		return keyInfo{Ready: false, Source: source, Path: path, Problem: err.Error()}
	}
	return keyInfo{Ready: true, Source: source, Path: path}
}

func bridgeStatus(o *bridgeOptions, cfg bridgeinst.Config, em *bridgeinst.Emitter, getenv func(string) string, home string, stdout io.Writer) int {
	l := bridgeinst.NewLayout(cfg.StateDir)
	plat := bridgeinst.HostPlatform()
	exe, _ := os.Executable()
	maxRuns, rssMB := defaultMaxRuns, defaultRSSLimitMB
	if n, err := intValue("RELAYMESH_SDK_MAX_RUNS", getenv("RELAYMESH_SDK_MAX_RUNS"), 0); err == nil && strings.TrimSpace(getenv("RELAYMESH_SDK_MAX_RUNS")) != "" {
		maxRuns = n
	}
	if n, err := intValue("RELAYMESH_SDK_RSS_LIMIT_MB", getenv("RELAYMESH_SDK_RSS_LIMIT_MB"), 0); err == nil && strings.TrimSpace(getenv("RELAYMESH_SDK_RSS_LIMIT_MB")) != "" {
		rssMB = n
	}
	keyFile := strings.TrimSpace(getenv("RELAYMESH_SDK_KEY_FILE"))
	res := statusResult{
		Shim: shimInfo{
			Version: sdkbridge.ShimVersion, Path: exe, OS: runtime.GOOS, Arch: runtime.GOARCH,
			Protocol: sdkbridge.ProtocolVersion, VerifiedBridge: sdkbridge.VerifiedBridgeVersion,
		},
		StateDir:     cfg.StateDir,
		Bridge:       bridgeinst.Inspect(l, plat, o.bridgeBin, strings.TrimSpace(getenv("RELAYMESH_SDK_BRIDGE_BIN")), lookPathEnv(getenv), !o.quick),
		Key:          describeKey(keyFile, getenv, home),
		Resources:    resourceInfo{MaxRuns: maxRuns, SlotsInUse: sdkbridge.SlotsInUse(filepath.Join(cfg.StateDir, "slots"), maxRuns), RSSLimitMB: rssMB},
		Hazards:      bridgeinst.Hazards(nil),
		Capabilities: shimCapabilities,
	}
	if res.Hazards == nil {
		res.Hazards = []bridgeinst.Hazard{}
	}
	em.Done("status", res, statusText(res))
	return sdkbridge.ExitOK
}

func statusText(r statusResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "垫片 %s（%s/%s，协议 %s）\n", r.Shim.Version, r.Shim.OS, r.Shim.Arch, r.Shim.Protocol)
	br := r.Bridge
	switch {
	case !br.Found && br.Source == bridgeinst.SourceNone:
		b.WriteString("桥：没有找到（用 `bridge install` 安装官方桥，或用 --bridge-bin 指定）\n")
	case !br.Found:
		fmt.Fprintf(&b, "桥：%s 指向的文件不存在或不是普通文件：%s\n", sourceLabel(br.Source), br.Path)
	default:
		ver := ""
		if br.Version != "" {
			ver = " " + br.Version
		}
		fmt.Fprintf(&b, "桥：%s%s（来源：%s，%d MB%s）\n  路径：%s\n", "官方桥", ver, sourceLabel(br.Source), br.Size>>20, integrityLabel(br.Integrity), br.Path)
		if !br.Executable {
			b.WriteString("  注意：文件没有执行权限\n")
		}
	}
	if len(br.Installed) > 0 {
		var parts []string
		for _, in := range br.Installed {
			tag := ""
			switch {
			case in.Current:
				tag = "（current）"
			case in.Previous:
				tag = "（previous）"
			}
			parts = append(parts, in.Version+tag)
		}
		fmt.Fprintf(&b, "  垫片装过的版本：%s\n", strings.Join(parts, "、"))
	}
	if r.Key.Ready {
		fmt.Fprintf(&b, "Key：就绪（来源：%s）\n", keySourceLabel(r.Key.Source))
	} else {
		fmt.Fprintf(&b, "Key：没有就绪（%s）\n", r.Key.Problem)
	}
	slots := "不统计"
	if r.Resources.SlotsInUse >= 0 {
		slots = fmt.Sprintf("%d 个在用", r.Resources.SlotsInUse)
	}
	maxRuns := "不限"
	if r.Resources.MaxRuns > 0 {
		maxRuns = fmt.Sprint(r.Resources.MaxRuns)
	}
	fmt.Fprintf(&b, "资源：同时最多 %s 个运行（%s）；每个运行的桥内存上限 %d MB\n", maxRuns, slots, r.Resources.RSSLimitMB)
	if len(r.Hazards) == 0 {
		b.WriteString("隐患：无\n")
	}
	for _, h := range r.Hazards {
		fmt.Fprintf(&b, "隐患 [%s]：%s\n", h.Code, h.Message)
	}
	return strings.TrimRight(b.String(), "\n")
}

func sourceLabel(s string) string {
	switch s {
	case bridgeinst.SourceFlag:
		return "手工指定（--bridge-bin）"
	case bridgeinst.SourceEnv:
		return "手工指定（RELAYMESH_SDK_BRIDGE_BIN）"
	case bridgeinst.SourceInstalled:
		return "垫片安装"
	case bridgeinst.SourcePath:
		return "PATH 里的 cursor-sdk-bridge"
	}
	return s
}

func integrityLabel(i string) string {
	switch i {
	case "ok":
		return "，哈希与安装记录一致"
	case "mismatch":
		return "，⚠ 与安装记录不一致（文件被改动过？建议 `bridge install --force` 重装）"
	case "no_record":
		return "，没有安装记录"
	case "not_checked":
		return "，大小与安装记录一致（--quick 没算哈希）"
	}
	return ""
}

func keySourceLabel(s string) string {
	switch s {
	case "file":
		return "--key-file / RELAYMESH_SDK_KEY_FILE 指定的文件"
	case "env":
		return "环境变量 " + envKeyVariable
	case "default-file":
		return "默认文件 " + defaultKeyRel
	}
	return s
}

// ---- 各子命令的人话结尾 ----

func checkText(r bridgeinst.CheckResult) string {
	switch {
	case r.Installed == "":
		return fmt.Sprintf("官方最新版本是 %s；垫片还没有安装过桥（`bridge install` 安装）", r.Latest)
	case r.UpdateAvailable:
		return fmt.Sprintf("有新版本：已装 %s，官方最新 %s（`bridge install` 更新）", r.Installed, r.Latest)
	}
	return fmt.Sprintf("已是最新：%s", r.Installed)
}

func installText(r bridgeinst.InstallResult) string {
	prev := ""
	if r.Previous != "" {
		prev = "，上一个版本 " + r.Previous + " 留作回退"
	}
	ver := "（哈希由内置清单与官方来源交叉核对）"
	if !r.Verified {
		ver = "（哈希来自 " + strings.Join(r.HashSources, " + ") + "；这个版本不在垫片内置清单里）"
	}
	return fmt.Sprintf("已安装桥 %s（来源 %s，用时 %.1f 秒）%s%s", r.Version, r.Source, float64(r.ElapsedMS)/1000, prev, ver)
}

func rollbackText(r bridgeinst.RollbackResult) string {
	return fmt.Sprintf("已回退：current %s → %s（原来的版本留作 previous，可再回退回去）", orNone(r.From), r.To)
}

func orNone(s string) string {
	if s == "" {
		return "（无）"
	}
	return s
}

const bridgeUsage = `relaymesh-sdk-agent bridge —— 核对、安装、更新、回退官方 SDK Bridge（cursor/sdk-bridge 的独立可执行文件）

用法：
  relaymesh-sdk-agent bridge status   [--json] [--quick] [--state-dir D] [--bridge-bin P]
  relaymesh-sdk-agent bridge check    [--json] [--probe] [--state-dir D] [--mirror 名字=前缀]…
  relaymesh-sdk-agent bridge install  [--json] [--version latest|X.Y.Z] [--source auto|github|<镜像名>] [--force]
                                      [--archive-sha256 H] [--state-dir D] [--mirror 名字=前缀]…
  relaymesh-sdk-agent bridge rollback [--json] [--state-dir D]

  status    不联网、不启动桥：垫片版本、桥（版本 / 来源 / 完整性）、Key 是否就绪（只说有没有，不输出值）、并发与内存上限、已知隐患
  check     查官方最新版本并与已装的比较（--probe 再探测各下载源，不下载）
  install   解析版本 → 取可信哈希 → 择源下载 → 核对 → 安全解包 → 握手自检（不需要 Key、不花额度）→ 原子切换 current；任何一步失败都不动 current
  rollback  对调 current 与 previous（先对 previous 做握手自检）

桥装在 <状态目录>/bridge/（默认 ~/.local/state/relaymesh-sdk-agent/bridge/），只保留 current 与 previous 两个版本。
运行时桥的查找顺序：--bridge-bin → RELAYMESH_SDK_BRIDGE_BIN → <状态目录>/bridge/current → PATH 里的 cursor-sdk-bridge。

信任模型：压缩包的 SHA-256 只认可信来源（垫片内置的已核对清单、直连 api.github.com 的附件 digest、直连 github.com 的 SHA256SUMS.txt、
--archive-sha256 / RELAYMESH_SDK_BRIDGE_ARCHIVE_SHA256 手工钉的值）；多个来源不一致就拒绝，一个都没有也拒绝。下载镜像只影响速度，不影响信任。
镜像写法只有一种：「前缀 + 原始地址」，--mirror 名字=https://镜像域名/ （可重复；输出里只出现名字）。

--json 时每行一个对象：{"event":"phase|progress|probe|trust|warning|done|error",…}，最后一行必是 done 或 error（带稳定的 code）：
  no_network no_trusted_hash hash_conflict hash_mismatch too_large disk_space unpack_unsafe bad_package selfcheck_failed
  unsupported_platform already_latest busy no_previous invalid_argument version_not_found rate_limited local_io_error cancelled
退出码：0 成功（已经是最新也算 0）；1 失败；2 参数错误；130 被取消。
`
