package terminal

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// ---------- SDK 桥管理的设置（#384 二期）----------
//
// 三项：下载镜像清单、自动检测开关、主机访问本 Hub 的地址。存在 system_settings（见 store/terminal_sdk.go），不新增表与列。
//
// 镜像前缀可能带令牌，所以**读接口从不回显前缀**：只给名字、域名（scheme://host）与「前缀里有路径」；
// 保存时某个镜像不写前缀，就是「保留这个名字原来的前缀」。

// EvSDKSettings 是保存 SDK 设置的审计事件：详情只写改了哪几项与各项的概况，**不写任何地址**。
const EvSDKSettings = "sdk_settings"

// Hub 地址的来源。
const (
	sdkHubFromSettings = "settings" // SDK 设置里填的地址
	sdkHubFromEnv      = "env"      // 环境变量 RELAYMESH_PUBLIC_URL
	sdkHubFromOAuth    = "oauth"    // 设置页的「对外地址」（OAuth 也用它）
	sdkHubFromNone     = "none"     // 都没有（或填的不合法）
)

// SDKHubAddr 说明「主机访问本 Hub 用哪个地址」：地址本身、来源，以及它能不能用来装垫片、取 Key 票据。
// 地址只来自配置（SDK 设置 > 环境变量 > 设置页的「对外地址」），**绝不按请求头（Host / X-Forwarded-*）推导**：
// 请求头是调用方可控的，指向别处就等于把垫片的下载地址与 Key 票据送给别人。
type SDKHubAddr struct {
	URL    string `json:"url,omitempty"`
	Source string `json:"source"`
	// InstallOK：地址合法，可以用来给主机装垫片（http 或 https）。
	InstallOK bool `json:"install_ok"`
	// TicketOK：可以用来送 Key 票据——https，或环回地址上的 http（垫片端是同一条规则，见 cmd/relaymesh-sdk-agent/keyticket.go）。
	TicketOK bool `json:"ticket_ok"`
	// Note 是一句人话：没配置、配错了、或者只能装垫片不能送 Key 时，说明原因与下一步。
	Note string `json:"note,omitempty"`
}

// sdkLoopbackHost 与垫片的 isLoopbackHost（cmd/relaymesh-sdk-agent/keyticket.go）函数体逐字相同：
// localhost（含 *.localhost）或环回 IP 字面量。Hub 说「能送 Key」的地址，垫片必须也肯收；
// 两份代码是否一致由 TestSDKLoopbackHostStaysInStepWithTheShim 逐字对照（垫片是独立的 main 包，不能直接引用）。
func sdkLoopbackHost(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

// sdkTicketURLOK 表示这个（已规整的）Hub 地址可以用来送 Key 票据：https，或环回地址上的 http。
// 设置页的 ticket_ok 与运行命令里 --key-url 的检查共用它，两处口径不会分叉。
func sdkTicketURLOK(norm string) bool {
	u, err := url.Parse(norm)
	return err == nil && (u.Scheme == "https" || sdkLoopbackHost(u.Hostname()))
}

// sdkHubAddr 解析主机访问本 Hub 的地址。
func (h *Hub) sdkHubAddr(ctx context.Context, s store.TerminalSDKSettings) SDKHubAddr {
	raw, source := strings.TrimSpace(s.HubURL), sdkHubFromSettings
	if raw == "" && h.opts.PublicBase != nil {
		u, src := h.opts.PublicBase(ctx)
		raw, source = strings.TrimSpace(u), sdkHubFromEnv
		if src == sdkHubFromOAuth {
			source = sdkHubFromOAuth
		}
	}
	if raw == "" {
		return SDKHubAddr{
			Source: sdkHubFromNone,
			Note:   "还没有告诉 Hub 主机该用什么地址访问它：在「环境与设置」里填「Hub 对外地址」，或设置环境变量 RELAYMESH_PUBLIC_URL。",
		}
	}
	norm, err := store.NormalizeSDKHubURL(raw)
	if err != nil || norm == "" {
		return SDKHubAddr{
			Source: sdkHubFromNone,
			Note:   "配置的 Hub 对外地址不合法，已忽略：要写成 https://主机名[:端口][/路径]，不带账号、查询串与片段。",
		}
	}
	addr := SDKHubAddr{URL: norm, Source: source, InstallOK: true, TicketOK: sdkTicketURLOK(norm)}
	if !addr.TicketOK {
		addr.Note = "这个地址是 http：可以用来给主机装垫片，但 Hub 保管的 Key 只会通过 https 地址送达（环回地址除外）。"
	}
	return addr
}

// ---------- 视图 ----------

// sdkMirrorView 是设置页里的一个镜像：只有名字、域名与「前缀里有路径」，从不含前缀（可能带令牌）。
type sdkMirrorView struct {
	Name    string `json:"name"`
	Origin  string `json:"origin"`
	HasPath bool   `json:"has_path"`
}

// SDKSettingsView 是设置页看到的设置。
type SDKSettingsView struct {
	Mirrors []sdkMirrorView `json:"mirrors"`
	// Detect 是 auto（自动检测，默认）或 off。
	Detect string `json:"detect"`
	// HubURL 是 SDK 设置里填的主机访问地址（可空；空 = 用环境变量或设置页的「对外地址」）。
	HubURL string `json:"hub_url"`
}

func sdkSettingsViewOf(s store.TerminalSDKSettings) SDKSettingsView {
	v := SDKSettingsView{Mirrors: []sdkMirrorView{}, Detect: "auto", HubURL: s.HubURL}
	if s.Detect == store.SDKDetectOff {
		v.Detect = "off"
	}
	for _, m := range s.Mirrors {
		mv := sdkMirrorView{Name: m.Name}
		if u, err := url.Parse(m.Prefix); err == nil && u.Host != "" {
			mv.Origin = u.Scheme + "://" + u.Host
			mv.HasPath = strings.Trim(u.Path, "/") != ""
		}
		v.Mirrors = append(v.Mirrors, mv)
	}
	return v
}

// sdkSettingsBody 是设置页的统一内容：设置、生效的 Hub 地址（含来源）、上限，以及 Hub 保管的 Key 的状态（没有 Key 本身）。
func (h *Hub) sdkSettingsBody(ctx context.Context, s store.TerminalSDKSettings) (gin.H, error) {
	key, err := h.sdkKeyView(ctx)
	if err != nil {
		return nil, err
	}
	return gin.H{
		"settings": sdkSettingsViewOf(s),
		"hub":      h.sdkHubAddr(ctx, s),
		"limits":   gin.H{"max_mirrors": store.MaxSDKMirrors},
		"key":      key,
	}, nil
}

// respondSDKSettings 把给定的设置按设置页的统一格式写成响应。
func (h *Hub) respondSDKSettings(c *gin.Context, status int, s store.TerminalSDKSettings) {
	body, err := h.sdkSettingsBody(c.Request.Context(), s)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(status, body)
}

// writeSDKSettingsBody 读出当前设置并写成统一格式的响应（GET 与保存 / 清除 Key 共用）。
func (h *Hub) writeSDKSettingsBody(c *gin.Context, status int) {
	s, err := h.store.GetTerminalSDKSettings(c.Request.Context())
	if err != nil {
		h.fail(c, err)
		return
	}
	h.respondSDKSettings(c, status, s)
}

// handleSDKSettingsGet 返回设置、生效的 Hub 地址（含来源）、上限与 Key 状态。登录即可看；镜像前缀与 Key 都不回显。
func (h *Hub) handleSDKSettingsGet(c *gin.Context) {
	h.writeSDKSettingsBody(c, http.StatusOK)
}

// ---------- 保存 ----------

type sdkMirrorInput struct {
	Name string `json:"name"`
	// Prefix 省略（或空）= 保留这个名字原来保存的前缀；新镜像必须写。
	Prefix *string `json:"prefix"`
}

// sdkSettingsRequest 的每一项都可以省略：省略 = 这一项不动。
type sdkSettingsRequest struct {
	Mirrors *[]sdkMirrorInput `json:"mirrors"`
	Detect  *string           `json:"detect"`
	HubURL  *string           `json:"hub_url"`
}

// resolveSDKMirrors 把请求里的镜像清单换成要保存的清单：没写前缀的沿用库里同名镜像的前缀（名字不分大小写），
// 沿用不到就报错。格式、数量与重名由 store 的 Validate 把关。
func resolveSDKMirrors(cur []store.SDKMirror, in []sdkMirrorInput) ([]store.SDKMirror, error) {
	out := make([]store.SDKMirror, 0, len(in))
	for _, m := range in {
		name := strings.TrimSpace(m.Name)
		prefix := ""
		if m.Prefix != nil {
			prefix = strings.TrimSpace(*m.Prefix)
		}
		if prefix == "" && name != "" {
			for _, old := range cur {
				if strings.EqualFold(old.Name, name) {
					prefix = old.Prefix
					break
				}
			}
			if prefix == "" {
				return nil, fmt.Errorf("%w：镜像 %q 要写前缀（没有保存过同名的镜像可以沿用）", store.ErrInvalidSDKSettings, name)
			}
		}
		out = append(out, store.SDKMirror{Name: name, Prefix: prefix})
	}
	return out, nil
}

// handleSDKSettingsPut 保存设置（刚解锁 + 审计）。校验失败 400 且什么都不改；成功后返回与 GET 相同的内容。
func (h *Hub) handleSDKSettingsPut(c *gin.Context) {
	ctx := c.Request.Context()
	if !h.requireFresh(c, freshDenial{
		Message: "保存 SDK 设置（镜像、Hub 地址会进入主机上执行的命令）需要重新输入一次密码确认",
		Audit: func(actor, ip string) {
			h.audit.recordLimited(ctx, actor, auditEvent{
				Event: EvSDKSettings, Result: ResultDeny, Actor: actor, IP: ip, ActorKind: ActorHuman,
				Detail: "denied: unlock token not fresh",
			})
		},
	}) {
		return
	}
	var req sdkSettingsRequest
	if !bindJSON(c, &req) {
		return
	}
	if req.Mirrors == nil && req.Detect == nil && req.HubURL == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "没有要修改的内容", "code": "bad_request"})
		return
	}
	var changed []string
	saved, err := h.store.ChangeTerminalSDKSettings(ctx, func(cur *store.TerminalSDKSettings) error {
		changed = changed[:0]
		if req.Mirrors != nil {
			next, err := resolveSDKMirrors(cur.Mirrors, *req.Mirrors)
			if err != nil {
				return err
			}
			cur.Mirrors = next
			changed = append(changed, "mirrors")
		}
		if req.Detect != nil {
			cur.Detect = *req.Detect
			changed = append(changed, "detect")
		}
		if req.HubURL != nil {
			cur.HubURL = *req.HubURL
			changed = append(changed, "hub_url")
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrInvalidSDKSettings) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "bad_request"})
			return
		}
		h.fail(c, err)
		return
	}
	hubURL := "unset"
	if saved.HubURL != "" {
		hubURL = "set"
	}
	detect := "auto"
	if saved.Detect == store.SDKDetectOff {
		detect = "off"
	}
	h.audit.record(ctx, auditEvent{
		Event: EvSDKSettings, Actor: subjectOf(c), IP: c.ClientIP(), ActorKind: ActorHuman,
		Detail: fmt.Sprintf("changed=%s mirrors=%d detect=%s hub_url=%s", strings.Join(changed, ","), len(saved.Mirrors), detect, hubURL),
	})
	h.respondSDKSettings(c, http.StatusOK, saved)
}
