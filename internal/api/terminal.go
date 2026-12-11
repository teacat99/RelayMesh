package api

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/installer"
	"github.com/teacat99/RelayMesh/v2/internal/oauth"
	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/store"
	"github.com/teacat99/RelayMesh/v2/internal/terminal"
)

// applyRecordEncryptPref 把设置页里保存过的「记录加密」开关套到密钥保管器上（#363）：保存过的值优先于环境变量
// RELAYMESH_RECORD_ENCRYPT，没保存过就沿用环境变量。必须在 Prepare 之前调用——Prepare 只在开关开着时才准备密钥。
// 读不到偏好时沿用环境变量并写一行日志：宁可按启动配置走，也不因为读库失败让终端功能整体起不来。
func applyRecordEncryptPref(ctx context.Context, st *store.Store, keeper *recordkey.Keeper) {
	prefs, err := st.GetTerminalPrefs(ctx)
	if err != nil {
		log.Printf("[record] 读取设置页里的记录加密开关失败，沿用环境变量: %v", err)
		return
	}
	keeper.Override(prefs.RecordEncrypt)
	if prefs.RecordEncrypt != nil {
		log.Printf("[record] 记录加密开关取设置页里保存的值（%t），优先于环境变量 RELAYMESH_RECORD_ENCRYPT", *prefs.RecordEncrypt)
	}
}

// newTerminalHub 按配置创建终端 Hub，并把它与登录体系接好：
//   - 终端总闸的「密码」条件读取 AuthHandler.EffectiveCredentials（唯一真源）；
//   - 登录凭据被修改 / 重置时，撤销全部解锁令牌、票据并断开浏览器终端连接。
//
// 解锁尝试使用独立的 RateLimiter，避免与登录防爆破的封禁名单互相污染。
// 初始化失败时返回 (nil, nil)：终端功能整体不可用，其余功能不受影响。
func newTerminalHub(cfg *config.Config, st *store.Store, auth *AuthHandler) (*terminal.Hub, *RateLimiter) {
	mode, warning := terminal.ResolveMode(cfg.TerminalMode)
	if warning != "" {
		log.Printf("[security] %s", warning)
	}
	always, warning := terminal.ResolveDiscovery(cfg.TerminalDiscovery)
	if warning != "" {
		log.Printf("[security] %s", warning)
	}

	recordOff, warning := terminal.ResolveRecord(cfg.TerminalRecord)
	if warning != "" {
		log.Printf("[security] %s", warning)
	}

	execOn, warning := terminal.ResolveExec(cfg.TerminalExec)
	if warning != "" {
		log.Printf("[security] %s", warning)
	}

	filesOn, warning := terminal.ResolveFiles(cfg.TerminalFiles)
	if warning != "" {
		log.Printf("[security] %s", warning)
	}
	if filesOn && !execOn {
		log.Printf("[security] RELAYMESH_TERMINAL_FILES=on 需要同时开启 RELAYMESH_TERMINAL_EXEC=on（文件能力复用模型执行的全部闸门），文件能力保持关闭")
		filesOn = false
	}

	distDir := installer.ResolveDir(cfg.AgentDistDir)

	// 模型运行记录文本列的保护（#329）：必须在 Hub 恢复进行中的运行之前装进 Store，之后所有读写都经它加解密。
	// 开关默认关：关着时不创建密钥文件、不加密，读写与此前逐字节一致（密钥还在时，已加密的旧记录照样能读）。
	keeper := recordkey.New(recordkey.Options{Enabled: cfg.RecordEncrypt, EnvKey: cfg.RecordKey, DataDir: st.DataDir()})
	applyRecordEncryptPref(context.Background(), st, keeper)
	keeper.Prepare()
	st.SetRunTextCrypto(keeper)

	limiter := NewRateLimiter()
	hub, err := terminal.NewHub(terminal.Options{
		Auth:            auth,
		Store:           st,
		Limiter:         limiter,
		JWTSecret:       cfg.JWTSecret,
		Mode:            mode,
		DiscoveryAlways: always,
		AllowedOrigins:  splitCSV(cfg.AllowedOrigins),
		AgentDistDir:    distDir,
		Version:         cfg.Version,
		ExecEnabled:     execOn,
		FilesEnabled:    filesOn,
		SSHSecretKey:    cfg.SSHSecretKey,

		// SDK 桥管理（#384 二期）：主机访问本 Hub 的地址只取配置出来的（环境变量 / 设置页的「对外地址」），
		// 不取按请求头推导出来的那种——请求头是调用方可控的，指向别处就等于把垫片的下载地址与 Key 票据送给别人。
		PublicBase: func(context.Context) (string, string) { return sdkPublicBase(cfg, st) },
		// Hub 保管的 Cursor API Key：密文进数据库，主密钥在数据目录的 master.key（与数据库分开；内存数据库没有数据目录，此时不可用）。
		KeyVault: terminal.NewSDKKeyVault(st.DataDir()),

		RecordOff:           recordOff,
		RecordRetentionDays: cfg.TerminalRecordDays,
		RecordSessionMB:     cfg.TerminalRecordSessionMB,
		RecordHostMB:        cfg.TerminalRecordHostMB,
		RunMax:              cfg.TerminalRunMax,
		RecordKeeper:        keeper,

		// 仅供实验与端到端测试缩短等待（生产不设）：自动续跑的检查间隔、自动续跑的退避与「续跑成功」的判定时长。
		GuardTickEvery:    time.Duration(max(cfg.TerminalGuardTickSec, 0)) * time.Second,
		AutoResumeBackoff: terminal.ParseAutoResumeBackoff(cfg.TerminalAutoResumeBackoffSec),
		AutoResumeOK:      time.Duration(max(cfg.TerminalAutoResumeOKSec, 0)) * time.Second,
	})
	if err != nil {
		limiter.Close()
		log.Printf("[terminal] 初始化失败，终端功能不可用: %v", err)
		return nil, nil
	}
	auth.SetCredentialsChangedHook(hub.CredentialsChanged)
	auth.SetCredentialRevealHook(hub.CredentialRevealed)

	discovery := "window"
	if always {
		discovery = "always"
	}
	logAgentDist(distDir)
	log.Printf("[terminal] 终端功能: mode=%s discovery=%s exec=%t files=%t（是否实际可用由总闸实时判定：需已设置 Web 密码且 JWT 密钥合格；exec 为模型执行的服务端总开关、files 为文件能力的服务端开关，默认都关闭）", mode, discovery, execOn, filesOn)
	return hub, limiter
}

// sdkPublicBase 给 SDK 桥管理提供「主机访问本 Hub 的地址」：环境变量 RELAYMESH_PUBLIC_URL 或设置页的「对外地址」，
// 两处都没设就返回空串（oauth 包此时会按请求头推导一个地址，那个不能用，见 terminal.Options.PublicBase）。
// 第二个返回值是来源：env / oauth（设置页里存的、OAuth 也用的那个）。
func sdkPublicBase(cfg *config.Config, st *store.Store) (url, source string) {
	base, src := oauth.ResolvePublicBaseSource(cfg, st, nil)
	switch src {
	case oauth.PublicBaseFromEnv:
		return base, "env"
	case oauth.PublicBaseFromSettings:
		return base, "oauth"
	}
	return "", ""
}

// splitCSV 把逗号分隔的配置值拆成去空白、去空项的列表。
func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// logAgentDist 在启动日志里说明 Agent 安装源的状态：Web 生成的安装命令是否能直接从本服务端下载。
func logAgentDist(dir string) {
	platforms := installer.NewDist(dir).Platforms()
	switch {
	case len(platforms) > 0:
		log.Printf("[terminal] Agent 安装源: %s（%s）；发现窗口开启期间，Web 生成的安装命令直接从本服务端下载", dir, strings.Join(platforms, " "))
	case dir != "":
		log.Printf("[terminal] Agent 安装源: 目录 %s 里没有可分发的 relaymesh-agent-<系统>-<架构> 二进制，Web 将回退为 GitHub Release 来源的安装命令", dir)
	default:
		log.Printf("[terminal] Agent 安装源: 未找到 agent-dist 目录（可用 RELAYMESH_AGENT_DIST_DIR 指定），Web 将回退为 GitHub Release 来源的安装命令；Docker 镜像已内置")
	}
}
