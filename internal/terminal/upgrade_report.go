package terminal

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// POST /i/:ticket/report —— 升级进程汇报升级进度（#338 / M5）。
//
// Web 一键升级的最后一步由 Agent 进程树之外的升级进程完成（relaymesh-agent upgrade --auto-rollback）：替换程序、重启服务、
// 等新版本连上 Hub，连不上就还原。这段时间旧 Agent 已被重启，没有人再向 Hub 汇报；以前 Hub 只能干等新版本的握手或超时。
// 现在升级进程每前进一步就用 Agent 交接前留下的作业单（升级窗口票据）汇报一次，所以：
//   - 管理员能看到升级走到了哪一步（UpgradeJobView.Step）；
//   - 升级进程亲口说「已还原 / 失败 / 放弃」时请求立刻收成失败，不必等超时；
//   - 成功仍然只认新版本自己的握手：Hub 在握手时同时关闭升级窗口，此后票据即失效。
//
// 凭据与防护沿用 /i/:ticket/:name 的下载入口：
//   - 凭据是某台主机升级窗口的票据（发现窗口的票据不行）：128 位随机、只在内存里、窗口关闭 / 到期即失效、常量时间比较；
//   - 与下载共用来源地址限速（每地址每分钟 installRatePerMinute 次）与总闸；
//   - 所有失败（票据不对、窗口没开、总闸关闭、请求体不合规、作业对不上或已结束）都是同一个 404，无法借响应差异探测任何状态；
//     序号过旧的重放回 204（对汇报方是幂等成功），不泄漏任何信息；
//   - 请求体最多 MaxUpgradeReportBytes，全部字段净化后才使用；Hub 不据此改动主机上的任何东西，只更新自己对请求的记录。
func (h *Hub) handleUpgradeReport(c *gin.Context) {
	hdr := c.Writer.Header()
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("X-Content-Type-Options", "nosniff")
	notFound := func() { c.String(http.StatusNotFound, "not found") }

	ip := c.ClientIP()
	if !h.installLimit.allow(ip) {
		hdr.Set("Retry-After", "30")
		c.String(http.StatusTooManyRequests, "too many requests")
		return
	}

	now := h.now()
	code, ok := h.upgrades.ticketHost(c.Param("ticket"), now)
	if !ok {
		// 与下载入口相同：拒绝事件与成功事件使用不同的限流键，来路不明的探测不能把真正的记录挤掉。
		h.audit.recordLimited(h.ctx, "deny|"+ip, auditEvent{
			Event: EvInstallServe, Result: ResultDeny, Actor: "installer-client", IP: ip, Detail: "name=report",
		})
		notFound()
		return
	}
	if !h.gate.Evaluate(c.Request.Context()).Open {
		notFound()
		return
	}
	rep, ok := readUpgradeReport(c)
	if !ok {
		notFound()
		return
	}

	job, outcome := h.webUpgrades.report(code, rep, now)
	switch outcome {
	case reportRejected:
		notFound()
		return
	case reportStale:
		c.Status(http.StatusNoContent)
		return
	}

	// 管理员发起的升级逐步记审计（事后复盘「几点换上、几点重启、几点还原」）；静默自动升级只记开始与结果，不逐步记。
	if job.origin != UpgradeOriginAuto {
		detail := fmt.Sprintf("step id=%s step=%s seq=%d", job.id, rep.Step, rep.Seq)
		if rep.Detail != "" {
			detail += " " + rep.Detail
		}
		h.audit.record(h.ctx, auditEvent{Event: EvWebUpgrade, Actor: ActorSystem, MachineCode: code, IP: ip, Detail: detail})
	}
	if job.state == UpgradeJobFailed {
		h.finishUpgradeJob(job)
	}
	c.Status(http.StatusNoContent)
}

// readUpgradeReport 读取并净化请求体；任何不合规都返回 false。
func readUpgradeReport(c *gin.Context) (termproto.UpgradeReport, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, termproto.MaxUpgradeReportBytes))
	if err != nil {
		return termproto.UpgradeReport{}, false
	}
	var r termproto.UpgradeReport
	if json.Unmarshal(body, &r) != nil {
		return termproto.UpgradeReport{}, false
	}
	return r.Sanitized()
}
