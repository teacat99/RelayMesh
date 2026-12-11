package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「记录与保留」里可以在界面上改的服务端策略（#363 第一步，只涉及 Hub，不改 Agent、不改协议）：
//   - 终端记录保留天数（下发给各主机，只会让主机本机的配置更严）；
//   - 模型运行记录保留天数（Hub 库里的记录，改短时会让较老的已结束记录进入清理范围）；
//   - 记录加密开关（运行期切换，不用改环境变量、不用重启）；
//   - 手动清理 Hub 库里已结束的模型运行记录（先预览、带着预览结果确认）。
//
// 它们都会让数据被丢弃或让保护范围变化，所以都放在需要刚刚解锁的路由组里、写审计；真的有变化才写审计、才下发。
// 删除一律「先预览、再带着预览的条数确认」，服务端在事务里复核条数，复核不过一条都不删。

const (
	// maxPruneDays 是手动清理「多少天前」的上限（与保留天数的上限一致）。
	maxPruneDays = store.MaxRunDays
	// pruneCutoffSkew 容许确认请求里的截止时间比服务端时钟晚一点（两次请求之间的时钟误差）。
	pruneCutoffSkew = time.Minute
)

// recordRetentionDays 是当前生效的终端记录保留天数上限：界面上设置的优先，否则沿用环境变量；0 表示不额外限制。
func (h *Hub) recordRetentionDays(ctx context.Context) int {
	if p := h.termPrefs(ctx); p.RecordDays != nil {
		return *p.RecordDays
	}
	return h.opts.RecordRetentionDays
}

// runRetentionDays 是当前生效的模型运行记录保留天数：界面上设置的优先，否则内置默认。
func (h *Hub) runRetentionDays(ctx context.Context) int {
	if p := h.termPrefs(ctx); p.RunDays != nil {
		return *p.RunDays
	}
	return store.DefaultRunDays
}

// optInt 是请求里的三态整数：没写（不改）、null（恢复默认）、具体的值。
type optInt struct {
	Present bool
	Reset   bool
	Val     int
}

// parseOptInt 解析三态整数；raw 是 json.RawMessage（没写时为空）。
func parseOptInt(raw json.RawMessage) (optInt, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return optInt{}, nil
	}
	if bytes.Equal(raw, []byte("null")) {
		return optInt{Present: true, Reset: true}, nil
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return optInt{}, errors.New("应是整数或 null")
	}
	return optInt{Present: true, Val: v}, nil
}

// apply 把三态整数落到可空偏好上（换一个新指针，从不改旧指针指向的值）。
func (o optInt) apply(dst **int) {
	switch {
	case !o.Present:
	case o.Reset:
		*dst = nil
	default:
		*dst = store.IntPtr(o.Val)
	}
}

func intPtrEqual(a, b *int) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func boolPtrEqual(a, b *bool) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// daysLabel 是审计详情里的天数：具体的数字，或 default（恢复默认）。
func daysLabel(v *int) string {
	if v == nil {
		return "default"
	}
	return strconv.Itoa(*v)
}

func (h *Hub) badPrefs(c *gin.Context, msg string) {
	c.JSON(http.StatusBadRequest, gin.H{"error": msg, "code": "bad_prefs"})
}

// retentionResponse 是这几个接口共用的返回：一次带回偏好、生效的保留策略与存储与保护概况，界面不必再读一遍状态。
func (h *Hub) retentionResponse(ctx context.Context, extra gin.H) gin.H {
	out := gin.H{"prefs": h.prefsView(ctx), "retention": h.retentionView(ctx), "run_storage": h.runStorageView(ctx)}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

type retentionDaysRequest struct {
	// 两个字段：没写 = 不改；null = 恢复默认；整数 = 设置。用 json.RawMessage 区分「没写」与「写了 null」。
	RecordDays json.RawMessage `json:"record_days"`
	RunDays    json.RawMessage `json:"run_days"`
	// ConfirmPrune 是界面上看到并确认过的「改短之后会被清理的已结束运行记录条数」；与服务端现算的不一致就要求重新确认。
	ConfirmPrune int64 `json:"confirm_prune"`
}

// handlePrefsRetentionDays 修改终端记录与模型运行记录的保留天数（需要刚刚解锁）。
//   - 终端记录保留天数变化：写审计 record_policy（record_days=N / default），立刻下发给所有在线主机；
//   - 模型运行记录保留天数改短、并且会让现有的已结束记录进入清理范围：必须带着服务端现算的条数确认
//     （confirm_prune），否则 409 prune_confirm_required（不写任何东西，把条数与时间范围带回去给界面展示）；
//     确认通过后保存新天数，并立刻按它清理一次（只删已结束的，事务里复核条数）。
func (h *Hub) handlePrefsRetentionDays(c *gin.Context) {
	var req retentionDaysRequest
	if !bindJSON(c, &req) {
		return
	}
	rd, err := parseOptInt(req.RecordDays)
	if err != nil {
		h.badPrefs(c, "record_days "+err.Error())
		return
	}
	nd, err := parseOptInt(req.RunDays)
	if err != nil {
		h.badPrefs(c, "run_days "+err.Error())
		return
	}
	if !rd.Present && !nd.Present {
		h.badPrefs(c, "没有要修改的项（record_days / run_days 至少给一项；null 表示恢复默认）")
		return
	}

	ctx := c.Request.Context()
	before := h.termPrefs(ctx)
	next := before
	rd.apply(&next.RecordDays)
	nd.apply(&next.RunDays)
	if err := next.Validate(); err != nil {
		h.failPrefs(c, err)
		return
	}

	// 模型运行记录改短：先数一遍会进入清理范围的条数，必须带着这个数确认。
	var (
		prune   store.RunPrunePreview
		cutoff  time.Time
		pruning bool
	)
	if nd.Present {
		newDays := store.DefaultRunDays
		if next.RunDays != nil {
			newDays = *next.RunDays
		}
		if oldDays := h.runRetentionDays(ctx); newDays < oldDays {
			cutoff = h.now().Add(-time.Duration(newDays) * 24 * time.Hour)
			prune, err = h.store.PreviewPruneTerminalRuns(ctx, cutoff)
			if err != nil {
				log.Printf("[terminal] 预览运行记录清理范围失败: %v", err)
				h.fail(c, err)
				return
			}
			if prune.Count > 0 {
				if req.ConfirmPrune != prune.Count {
					c.JSON(http.StatusConflict, gin.H{
						"code":         "prune_confirm_required",
						"error":        fmt.Sprintf("改成 %d 天后，现有 %d 条已结束的运行记录会被永久删除；请先确认这个条数", newDays, prune.Count),
						"run_days":     newDays,
						"would_delete": prune.Count,
						"sealed":       prune.Sealed,
						"oldest":       prune.Oldest,
						"newest":       prune.Newest,
						"cutoff":       cutoff.UTC().Format(time.RFC3339Nano),
					})
					return
				}
				pruning = true
			}
		}
	}

	p, err := h.store.UpdateTerminalPrefs(ctx, func(p *store.TerminalPrefs) {
		rd.apply(&p.RecordDays)
		nd.apply(&p.RunDays)
	})
	if err != nil {
		h.failPrefs(c, err)
		return
	}
	h.cachePrefs(p)

	if !intPtrEqual(before.RecordDays, p.RecordDays) {
		h.audit.record(ctx, auditEvent{
			Event: EvRecordPolicy, Actor: subjectOf(c), IP: c.ClientIP(),
			Detail: "record_days=" + daysLabel(p.RecordDays),
		})
		h.pushPolicyToAll(ctx)
	}
	if !intPtrEqual(before.RunDays, p.RunDays) {
		h.audit.record(ctx, auditEvent{
			Event: EvRunRetention, Actor: subjectOf(c), IP: c.ClientIP(),
			Detail: fmt.Sprintf("run_days=%s would_prune=%d", daysLabel(p.RunDays), prune.Count),
		})
	}

	extra := gin.H{}
	if pruning {
		// 已经确认过条数：按同一个截止时间、同一个条数清理。复核失败（预览之后又有记录结束）不算错——
		// 新天数已经保存，剩下的由每天一次的定时清理处理。
		n, perr := h.store.PruneTerminalRunsExpect(ctx, cutoff, prune.Count)
		var changed *store.RunPruneChangedError
		switch {
		case perr == nil:
			extra["pruned"] = n
			h.auditPrune(c, cutoff, n, "via=retention")
		case errors.As(perr, &changed):
			extra["pruned"] = int64(0)
			extra["prune_deferred"] = true
		default:
			log.Printf("[terminal] 改保留天数后清理运行记录失败（新天数已保存，留给定时清理）: %v", perr)
			extra["pruned"] = int64(0)
			extra["prune_deferred"] = true
		}
		h.runUsage.reset()
	}
	c.JSON(http.StatusOK, h.retentionResponse(ctx, extra))
}

type recordEncryptRequest struct {
	// Enabled：true 开启、false 关闭、null 恢复为环境变量的默认；没写是错误（一个空请求体不该悄悄改动开关）。
	Enabled json.RawMessage `json:"enabled"`
}

// handlePrefsRecordEncrypt 在运行期开启 / 关闭 / 恢复默认「记录加密」开关（需要刚刚解锁）。
//   - 开启时先把密钥准备好（环境变量里有就用，没有就在数据目录里创建；沿用「永不覆盖已有文件」）；
//     准备不好就 409 key_unavailable、不保存也不生效——不保存一个根本不会生效的开关；
//   - 关闭只是不再要求新写入的记录加密：密钥还在，已加密的旧记录照样读得出来；
//   - 有变化才写审计（只记新状态与密钥是否可用，绝不含密钥）、才下发（让主机拿到或撤掉 Hub 的公钥）。
func (h *Hub) handlePrefsRecordEncrypt(c *gin.Context) {
	var req recordEncryptRequest
	if !bindJSON(c, &req) {
		return
	}
	raw := bytes.TrimSpace(req.Enabled)
	var want *bool
	switch {
	case len(raw) == 0:
		h.badPrefs(c, "缺少 enabled（true 开启、false 关闭、null 恢复默认）")
		return
	case bytes.Equal(raw, []byte("null")):
	default:
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			h.badPrefs(c, "enabled 应是 true、false 或 null")
			return
		}
		want = &b
	}

	ctx := c.Request.Context()
	keeper := h.opts.RecordKeeper
	before := h.termPrefs(ctx)

	keeper.Override(want)
	if want != nil && *want {
		keeper.Prepare()
		if st := keeper.Status(); st.State != recordkey.StateActive {
			keeper.Override(before.RecordEncrypt)
			c.JSON(http.StatusConflict, gin.H{
				"code":       "key_unavailable",
				"error":      "开启记录加密需要一把可用的密钥：" + st.Error,
				"encryption": keeper.Status(),
			})
			return
		}
	} else if keeper.Switch() {
		// 恢复默认且环境变量是开着的：同样把密钥准备好（失败不阻断，状态里如实写 no_key / key_error）。
		keeper.Prepare()
	}

	p, err := h.store.UpdateTerminalPrefs(ctx, func(p *store.TerminalPrefs) { p.RecordEncrypt = want })
	if err != nil {
		keeper.Override(before.RecordEncrypt)
		h.failPrefs(c, err)
		return
	}
	h.cachePrefs(p)
	h.runUsage.reset()

	if !boolPtrEqual(before.RecordEncrypt, p.RecordEncrypt) {
		label := "default"
		if p.RecordEncrypt != nil {
			label = strconv.FormatBool(*p.RecordEncrypt)
		}
		h.audit.record(ctx, auditEvent{
			Event: EvRecordEncrypt, Actor: subjectOf(c), IP: c.ClientIP(),
			Detail: fmt.Sprintf("enabled=%s state=%s", label, keeper.Status().State),
		})
		h.pushPolicyToAll(ctx)
	}
	c.JSON(http.StatusOK, h.retentionResponse(ctx, nil))
}

// parsePruneDays 解析手动清理的「多少天前」：0（现在之前所有已结束的）到 maxPruneDays。
func parsePruneDays(raw string) (int, bool) {
	if raw == "" {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > maxPruneDays {
		return 0, false
	}
	return n, true
}

// handleRunPrunePreview 预览「清理 N 天前已结束的模型运行记录」会删掉什么（只读，不改任何数据）。
// 返回的 cutoff 是服务端算出的截止时间，确认时原样带回——这样两次请求之间时间流逝，也不会让预览的集合与删除的集合不一致。
func (h *Hub) handleRunPrunePreview(c *gin.Context) {
	days, ok := parsePruneDays(c.Query("older_than_days"))
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("older_than_days 应是 0~%d 的整数", maxPruneDays), "code": "bad_request"})
		return
	}
	ctx := c.Request.Context()
	cutoff := h.now().Add(-time.Duration(days) * 24 * time.Hour)
	pv, err := h.store.PreviewPruneTerminalRuns(ctx, cutoff)
	if err != nil {
		log.Printf("[terminal] 预览运行记录清理失败: %v", err)
		h.fail(c, err)
		return
	}
	u, err := h.store.TerminalRunUsage(ctx)
	if err != nil {
		log.Printf("[terminal] 统计运行记录占用失败: %v", err)
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"older_than_days": days,
		"cutoff":          cutoff.UTC().Format(time.RFC3339Nano),
		"count":           pv.Count,
		"sealed":          pv.Sealed,
		"oldest":          pv.Oldest,
		"newest":          pv.Newest,
		"total":           u.Total,
		"active":          u.Active,
	})
}

type runPruneRequest struct {
	// Cutoff 是预览返回的截止时间（原样带回）；ExpectCount 是预览返回的条数。两者都必须有。
	Cutoff      string `json:"cutoff"`
	ExpectCount *int64 `json:"expect_count"`
}

// handleRunPrune 带着预览结果确认清理：按预览时的截止时间删除已结束的运行记录，条数与预览不一致就一条都不删（409 prune_changed）。
func (h *Hub) handleRunPrune(c *gin.Context) {
	var req runPruneRequest
	if !bindJSON(c, &req) {
		return
	}
	if req.ExpectCount == nil || *req.ExpectCount < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 expect_count（预览返回的条数）", "code": "bad_request"})
		return
	}
	cutoff, err := time.Parse(time.RFC3339Nano, req.Cutoff)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cutoff 不是合法的时间（原样带回预览返回的值）", "code": "bad_cutoff"})
		return
	}
	now := h.now()
	if cutoff.After(now.Add(pruneCutoffSkew)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cutoff 不能晚于现在", "code": "bad_cutoff"})
		return
	}
	// 与库里其它时间一样按本地时区比较（预览时用的就是服务端本地时间）。
	cutoff = cutoff.In(now.Location())

	ctx := c.Request.Context()
	n, err := h.store.PruneTerminalRunsExpect(ctx, cutoff, *req.ExpectCount)
	var changed *store.RunPruneChangedError
	if errors.As(err, &changed) {
		c.JSON(http.StatusConflict, gin.H{"code": "prune_changed", "error": changed.Error(), "count": changed.Count})
		return
	}
	if err != nil {
		log.Printf("[terminal] 清理运行记录失败: %v", err)
		h.fail(c, err)
		return
	}
	h.auditPrune(c, cutoff, n, "via=manual")
	h.runUsage.reset()
	c.JSON(http.StatusOK, gin.H{"deleted": n, "run_storage": h.runStorageView(ctx)})
}

// auditPrune 记一条运行记录清理的审计：只记截止时间、条数与途径，不含任何记录内容。
func (h *Hub) auditPrune(c *gin.Context, cutoff time.Time, n int64, via string) {
	h.audit.record(c.Request.Context(), auditEvent{
		Event: EvRunPrune, Actor: subjectOf(c), IP: c.ClientIP(),
		Detail: fmt.Sprintf("cutoff=%s deleted=%d %s", cutoff.UTC().Format(time.RFC3339), n, via),
	})
}
