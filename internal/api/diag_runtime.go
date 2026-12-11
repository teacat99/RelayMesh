package api

import (
	"database/sql"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 运行时压力的只读快照（#350）：重接口分道的统计与两个数据库连接池的等待情况。
// 下一个备份窗口 / 磁盘被占满的时段，拿它核对「慢是在排队等连接，还是连接上的查询本身慢」。

func laneState(enabled bool) string {
	if enabled {
		return "开启"
	}
	return "关闭"
}

func poolView(s sql.DBStats) gin.H {
	return gin.H{
		"max_open":   s.MaxOpenConnections,
		"open":       s.OpenConnections,
		"in_use":     s.InUse,
		"idle":       s.Idle,
		"wait_count": s.WaitCount,
		"wait_ms":    s.WaitDuration.Milliseconds(),
	}
}

// poolStatsLine 是日志里的一行连接池等待统计。
func poolStatsLine(ps store.PoolStats) string {
	w := ps.Write
	line := fmt.Sprintf("连接池等待：写 %d 次 / %.1f 秒（在用 %d / %d）", w.WaitCount, w.WaitDuration.Seconds(), w.InUse, w.MaxOpenConnections)
	if ps.ReadEnabled {
		r := ps.Read
		line += fmt.Sprintf("；读 %d 次 / %.1f 秒（在用 %d / %d）", r.WaitCount, r.WaitDuration.Seconds(), r.InUse, r.MaxOpenConnections)
	}
	return line
}

// GetDiagRuntime GET /api/v1/diag/runtime —— 重接口分道与连接池的统计（登录的人才能读；只读计数器，没有 I/O）。
func (h *APIHandler) GetDiagRuntime(c *gin.Context) {
	ps := h.store.PoolStats()
	pools := gin.H{"write": poolView(ps.Write)}
	if ps.ReadEnabled {
		pools["read"] = poolView(ps.Read)
	}
	c.JSON(http.StatusOK, gin.H{"lane": h.lane.Snapshot(), "pools": pools})
}
