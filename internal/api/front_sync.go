package api

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/front"
)

// 升级前置门（#341，internal/front）与 Hub 之间只有一个小文件的联系：Hub 把设置页里的「升级期间请求最多等待」秒数原子写进
// <前置门配置目录>/config.json，前置门每 2 秒读一次。Hub 不在（正在升级）时文件照样躺在磁盘上，所以等待时长不依赖 Hub 在线。

const frontConfigName = "config.json"

// errBadUpgradeHold 是 upgradeHoldSeconds 校验失败时给用户看的原因。
var errBadUpgradeHold = errors.New("upgradeHoldSeconds 应为 0～120 的整数（秒；-1 或 null 表示恢复默认）")

// ResolveFrontDir 返回升级前置门的配置目录，空串表示这个安装没有启用前置门：
//   - RELAYMESH_FRONT_DIR 显式指定：就用它（目录不存在时写入会创建）；
//   - 否则看数据库所在目录下的 front 子目录：已经存在才算启用（部署前置门时由 compose 挂载或手工创建），
//     没部署前置门的安装不会因为这个功能凭空多出目录与文件。
func ResolveFrontDir(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if d := strings.TrimSpace(cfg.FrontDir); d != "" {
		return d
	}
	db := strings.TrimSpace(cfg.DBPath)
	// 内存库 / SQLite URI 没有「数据库所在目录」可言（filepath.Dir(":memory:") 会得到当前目录），一律视为没启用。
	if db == "" || db == ":memory:" || strings.HasPrefix(db, "file:") {
		return ""
	}
	d := filepath.Join(filepath.Dir(db), "front")
	if fi, err := os.Stat(d); err == nil && fi.IsDir() {
		return d
	}
	return ""
}

// parseUpgradeHold 校验设置里的 upgradeHoldSeconds：0～120 的整数；-1 与 null 都表示「没设过」，统一落成 -1。
func parseUpgradeHold(raw any) (int, error) {
	if raw == nil {
		return -1, nil
	}
	f, ok := raw.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, errBadUpgradeHold
	}
	if f == -1 {
		return -1, nil
	}
	// 先比大小再转 int：超大的浮点数直接转 int 的结果没有保证。
	if f < 0 || f > float64(front.MaxHoldSeconds) {
		return 0, errBadUpgradeHold
	}
	return int(f), nil
}

// keepUpgradeHold 在保存请求没带 upgradeHoldSeconds 时，把库里现有的值带进 payload（库里没设过就什么都不加）。
func (h *APIHandler) keepUpgradeHold(ctx context.Context, payload map[string]any) {
	cur, err := h.store.GetSettings(ctx)
	if err != nil {
		return
	}
	if v, ok := cur["upgradeHoldSeconds"]; ok {
		payload["upgradeHoldSeconds"] = v
	}
}

// frontHoldSetting 返回设置里存的值（-1 = 没设过）与前置门实际会用的值。
func (h *APIHandler) frontHoldSetting(ctx context.Context) (configured, effective int, err error) {
	gs, err := h.store.GetGlobalAppSettings(ctx)
	if err != nil {
		return 0, 0, err
	}
	return gs.UpgradeHoldSeconds, front.NormalizeHold(gs.UpgradeHoldSeconds), nil
}

// SyncFrontConfig 把设置里的等待时长写进前置门读取的小文件，返回「这个安装是否启用了前置门」。文件里已经是同一个值就不重写。
// 写失败只返回错误、由调用方记日志：设置本身已经保存，不能因为这里失败让保存失败；下一次启动或下一次保存会再同步。
func (h *APIHandler) SyncFrontConfig(ctx context.Context) (bool, error) {
	dir := ResolveFrontDir(h.cfg)
	if dir == "" {
		return false, nil
	}
	_, eff, err := h.frontHoldSetting(ctx)
	if err != nil {
		return true, err
	}
	path := filepath.Join(dir, frontConfigName)
	if cur, err := front.ReadConfig(path); err == nil && cur.HoldSeconds == eff {
		return true, nil
	}
	if err := front.WriteConfig(path, front.Config{HoldSeconds: eff, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		return true, err
	}
	return true, nil
}

// syncFrontConfigLogged 是 SyncFrontConfig 的「只记日志」版本，供启动与保存设置后调用。
func (h *APIHandler) syncFrontConfigLogged(ctx context.Context) {
	if _, err := h.SyncFrontConfig(ctx); err != nil {
		log.Printf("升级前置门：同步等待时长配置失败（设置已保存，下次启动或保存时重试）：%v", err)
	}
}

// upgradeFrontView 是 GET /api/v1/upgrade-front 的返回：网页据此告诉用户「这个设置现在有没有生效的对象」。
type upgradeFrontView struct {
	Enabled           bool `json:"enabled"`                 // 这个安装是否部署了前置门（配置目录存在或显式指定）
	HoldSeconds       int  `json:"hold_seconds"`            // 前置门实际会用的等待秒数
	ConfiguredSeconds int  `json:"configured_hold_seconds"` // 设置里存的值，-1 = 没设过（用默认）
	DefaultSeconds    int  `json:"default_hold_seconds"`
	MaxSeconds        int  `json:"max_hold_seconds"`
	Synced            bool `json:"synced"` // 配置文件里的值与设置一致（只在 enabled 时有意义）
}

// GetUpgradeFront 返回升级前置门的状态与当前生效的等待时长。
func (h *APIHandler) GetUpgradeFront(c *gin.Context) {
	cfgd, eff, err := h.frontHoldSetting(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	v := upgradeFrontView{
		HoldSeconds:       eff,
		ConfiguredSeconds: cfgd,
		DefaultSeconds:    front.DefaultHoldSeconds,
		MaxSeconds:        front.MaxHoldSeconds,
	}
	if dir := ResolveFrontDir(h.cfg); dir != "" {
		v.Enabled = true
		if cur, err := front.ReadConfig(filepath.Join(dir, frontConfigName)); err == nil && cur.HoldSeconds == eff {
			v.Synced = true
		}
	}
	c.JSON(http.StatusOK, v)
}
