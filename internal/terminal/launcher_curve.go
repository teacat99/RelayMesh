package terminal

import (
	"log"
	"math"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 资源曲线的读取（#401，#407 起 CLI 预设开了「记录资源占用」也有）：GET /api/v1/terminal/launchers/:id/curve?view=3h|24h|7d。
// 数据怎么采、怎么存见 run_curve.go 与 store/sdk_curve.go；这里只负责把分钟桶按视图聚合成不超过固定点数的曲线。

// curveViewSpec 是一个视图：窗口多长、每个点代表多少分钟。点数上限 = 窗口 / 步长（180 / 288 / 336）。
type curveViewSpec struct {
	Name    string
	Window  int // 分钟
	StepMin int
}

var curveViews = map[string]curveViewSpec{
	"3h":  {Name: "3h", Window: 3 * 60, StepMin: 1},
	"24h": {Name: "24h", Window: 24 * 60, StepMin: 5},
	"7d":  {Name: "7d", Window: 7 * 24 * 60, StepMin: 30},
}

// CurvePoint 是曲线上的一个点：它代表的那一段时间里（1 / 5 / 30 分钟）内存的峰值与平均、进程数的峰值、CPU 的平均与峰值。
// 判断桥有没有逼近内存上限，看 PeakMB（平均会把短暂的尖峰抹平）。
type CurvePoint struct {
	T       int64   `json:"t"`       // 这一段的起点（Unix 毫秒）
	PeakMB  int64   `json:"peak_mb"` // 内存峰值（MB）
	AvgMB   float64 `json:"avg_mb"`  // 各分钟内存平均值的平均（一位小数）
	Procs   int     `json:"procs"`   // 进程数峰值
	CPUAvg  float64 `json:"cpu_avg"` // CPU 占用（一个核满载 = 100）平均（一位小数）
	CPUPeak float64 `json:"cpu_peak"`
	// Filled 为真表示这个点全部来自「补齐」的分钟（采样方这几分钟没有写新行，Hub 按上一行补的），不是真实采样。
	Filled bool `json:"filled,omitempty"`
}

// CurveRun 标出曲线上「新的一次运行从这里开始」（续跑、重启、再次运行都会换运行编号）：界面画一条竖线。
type CurveRun struct {
	T     int64  `json:"t"` // 这次运行在这个窗口里第一个桶的时间（Unix 毫秒）
	RunID string `json:"run_id"`
}

// CurveView 是读取接口的返回。
type CurveView struct {
	LauncherID string `json:"launcher_id"`
	View       string `json:"view"`
	StepMin    int    `json:"step_min"`
	From       int64  `json:"from"` // 窗口起点（Unix 毫秒）
	To         int64  `json:"to"`   // 窗口终点（Unix 毫秒，= 读取的这一刻）
	// Engine 是有曲线的预设的引擎：sdk，或开了「记录资源占用」的 cli（#407）；其余预设返回空曲线（界面不给入口）。
	Engine string `json:"engine,omitempty"`
	// LimitMB 是预设里的桥内存上限（MB）；0 = 不限（或不是 SDK 预设：CLI 没有内存上限的概念，恒为 0）。界面把它画成一条水平虚线。
	LimitMB int          `json:"limit_mb"`
	Points  []CurvePoint `json:"points"`
	Runs    []CurveRun   `json:"runs"`
	// GapMinutes 是窗口内「同一次运行里」缺失的分钟数（主机日志被丢、拉取失败又没补上）；两次运行之间的空档不算。
	// 它是「要不要给垫片加自留历史（方案 B）」的依据：长期是 0 就不用做。
	GapMinutes    int `json:"gap_minutes"`
	RetentionDays int `json:"retention_days"`
}

func alignDown(m int64, step int) int64 { return m - ((m%int64(step))+int64(step))%int64(step) }

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// curveWindow 返回视图在 now 这一刻的起止分钟（含）：终点是「现在」所在的那个点的最后一分钟，起点往前数满 Window/StepMin 个点。
func curveWindow(spec curveViewSpec, now time.Time) (fromMin, toMin int64) {
	nowMin := now.Unix() / 60
	last := alignDown(nowMin, spec.StepMin)
	n := int64(spec.Window / spec.StepMin)
	return last - (n-1)*int64(spec.StepMin), last + int64(spec.StepMin) - 1
}

// buildCurveView 把分钟桶（按分钟升序）聚合成视图。纯函数，没有 IO。
func buildCurveView(launcherID string, spec curveViewSpec, now time.Time, rows []model.SDKCurveBucket, limitMB int, engine string) CurveView {
	fromMin, toMin := curveWindow(spec, now)
	v := CurveView{
		LauncherID: launcherID, View: spec.Name, StepMin: spec.StepMin,
		From: fromMin * 60000, To: now.UnixMilli(), Engine: engine, LimitMB: limitMB,
		Points: []CurvePoint{}, Runs: []CurveRun{}, RetentionDays: store.SDKCurveRetentionMinutes / (24 * 60),
	}
	type acc struct {
		start          int64
		peak           int64
		sumAvg, sumCPU float64
		n              int
		procs          int
		cpuPeak        float64
		real           bool
	}
	var cur *acc
	flush := func() {
		if cur == nil {
			return
		}
		v.Points = append(v.Points, CurvePoint{
			T: cur.start * 60000, PeakMB: cur.peak, AvgMB: round1(cur.sumAvg / float64(cur.n)), Procs: cur.procs,
			CPUAvg: round1(cur.sumCPU / float64(cur.n)), CPUPeak: round1(cur.cpuPeak), Filled: !cur.real,
		})
		cur = nil
	}
	var prev *model.SDKCurveBucket
	for i := range rows {
		b := &rows[i]
		if b.Minute < fromMin || b.Minute > toMin {
			continue
		}
		start := alignDown(b.Minute, spec.StepMin)
		if cur == nil || cur.start != start {
			flush()
			cur = &acc{start: start}
		}
		cur.peak = max(cur.peak, b.RSSMaxMB)
		cur.sumAvg += b.AvgRSSMB()
		cur.sumCPU += b.AvgCPU()
		cur.n++
		cur.procs = max(cur.procs, b.ProcsMax)
		cur.cpuPeak = max(cur.cpuPeak, b.CPUMax)
		if b.Samples > 0 {
			cur.real = true
		}
		if prev != nil {
			if b.RunID != prev.RunID {
				v.Runs = append(v.Runs, CurveRun{T: b.Minute * 60000, RunID: b.RunID})
			} else if d := b.Minute - prev.Minute - 1; d > 0 {
				v.GapMinutes += int(d)
			}
		}
		prev = b
	}
	flush()
	return v
}

// handleLauncherCurve 返回一个预设的资源曲线（只读，登录即可）。预设不存在 404；既不是 SDK 预设、也没开「记录资源占用」的 CLI 预设返回空曲线。
func (h *Hub) handleLauncherCurve(c *gin.Context) {
	ctx, now := c.Request.Context(), h.now()
	id := c.Param("id")
	spec, ok := curveViews[c.DefaultQuery("view", "3h")]
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "view 只能是 3h、24h 或 7d", "code": "bad_view"})
		return
	}
	list, err := h.store.ListTerminalLaunchers(ctx)
	if err != nil {
		log.Printf("[terminal] 读取预设列表失败（资源曲线）: %v", err)
		h.fail(c, err)
		return
	}
	var l *store.TerminalLauncher
	for i := range list {
		if list[i].ID == id {
			l = &list[i]
			break
		}
	}
	if l == nil {
		h.failLauncher(c, store.ErrLauncherNotFound)
		return
	}
	engine, limit := "", 0
	if l.IsHeadless() && l.Run != nil {
		switch {
		case l.Run.IsSDK():
			engine, limit = store.HeadlessEngineSDK, l.Run.EffectiveSDK().EffectiveRSSLimitMB()
		case l.Run.WantsResourceStats():
			engine = store.HeadlessEngineCLI // #407：CLI 预设开了「记录资源占用」；CLI 没有内存上限的概念，limit 恒为 0（不画上限线）
		}
	}
	var rows []model.SDKCurveBucket
	if engine != "" {
		from, to := curveWindow(spec, now)
		if rows, err = h.store.SDKCurveRows(ctx, id, from, to); err != nil {
			log.Printf("[terminal] 读取预设 %s 的资源曲线失败: %v", id, err)
			h.fail(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, buildCurveView(id, spec, now, rows, limit, engine))
}

// maybePruneCurve 每小时清理一次资源曲线：超过 7 日的桶，以及预设已经不存在的桶（兜底）。由每秒一次的 maintain 调用，
// 没到时间就立刻返回；清理失败只记日志，下个小时再来（旁路数据）。
func (h *Hub) maybePruneCurve(now time.Time) {
	last := h.curvePrunedAt.Load()
	if last != 0 && now.Unix()-last < int64(curvePruneEvery/time.Second) {
		return
	}
	if !h.curvePrunedAt.CompareAndSwap(last, now.Unix()) {
		return
	}
	n1, err := h.store.PruneSDKCurve(h.bgCtx, now.Unix()/60-store.SDKCurveRetentionMinutes)
	if err != nil {
		log.Printf("[terminal] 清理超过 7 日的资源曲线失败: %v", err)
	}
	n2, err := h.store.PruneOrphanSDKCurve(h.bgCtx)
	if err != nil {
		log.Printf("[terminal] 清理已删除预设的资源曲线失败: %v", err)
	}
	if n1+n2 > 0 {
		log.Printf("[terminal] 资源曲线清理：超过 7 日 %d 个桶，预设已不存在 %d 个桶", n1, n2)
	}
}
