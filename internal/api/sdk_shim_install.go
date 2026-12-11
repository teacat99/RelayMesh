package api

import (
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/installer"
	"github.com/teacat99/RelayMesh/v2/internal/sdkshimdist"
)

// Cursor SDK 垫片（cmd/relaymesh-sdk-agent）的下载入口，照 hook 的 /hooks/cursor/* 来：
// 公开只读、不含任何密钥（垫片本体是程序，不是凭据），让主机上一条 curl 就能装上；文件取自 agent-dist，
// 限流与 hook 共用同一个桶（同一个来源地址一分钟 120 次，装垫片与装 hook 加起来算）。
//
// 与 hook 的区别：垫片不进公开发行物，没有 GitHub Release 可以回退——Hub 没带垫片（部署里没有 agent-dist，
// 或目录里没有垫片文件）就是 404，安装脚本会据此明说「这个 Hub 没有垫片可分发」并给出自建镜像与本地构建两条路。

// ServeSDKShimInstallSh 提供垫片一键安装脚本。脚本是静态的（Hub 的地址由调用方经 RELAYMESH_SDK_INSTALL_BASE 传入）。
func (h *APIHandler) ServeSDKShimInstallSh(c *gin.Context) {
	if !hookLimiter.allow(c.ClientIP(), time.Now()) {
		c.Status(http.StatusTooManyRequests)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", sdkshimdist.InstallSh())
}

// ServeSDKShimBinary 提供垫片二进制与它们的 checksums.txt；名字必须先通过白名单（只有 linux / darwin × amd64 / arm64）。
func (h *APIHandler) ServeSDKShimBinary(c *gin.Context) {
	name := c.Param("name")
	if name == installer.ChecksumsName {
		h.serveSDKShimChecksums(c)
		return
	}
	if !installer.ValidSDKShimAssetName(name) {
		c.Status(http.StatusNotFound)
		return
	}
	if !hookLimiter.allow(c.ClientIP(), time.Now()) {
		c.Status(http.StatusTooManyRequests)
		return
	}
	f, st, err := h.hookDist().OpenSDKShim(name)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	defer f.Close()
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Length", strconv.FormatInt(st.Size(), 10))
	c.Header("Content-Type", "application/octet-stream")
	_, _ = io.Copy(c.Writer, f)
}

func (h *APIHandler) serveSDKShimChecksums(c *gin.Context) {
	if !hookLimiter.allow(c.ClientIP(), time.Now()) {
		c.Status(http.StatusTooManyRequests)
		return
	}
	b, err := h.hookDist().SDKShimChecksums()
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", b)
}
