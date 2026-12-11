package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// async_ask：不阻塞的确认项（Q12）。智能体提一个问题就继续干活，用户在 Web 的「待确认」区作答，
// 答复经收件箱（kind=answer）回到智能体。
//
// 风险档（#217，用户在 Q68 批准方案 A）：
//   - L0 / L1 是可回滚的决定，可以带 default_option，智能体先按它推进可回滚的部分；
//   - L2 是不可逆 / 高风险的决定（部署、推送远端、删数据、改凭据、不可逆迁移、发布）。异步对话里它的默认做法也是
//     发确认卡、不阻塞其余工作，但「批准前绝不执行这一步，没有答复就是不批准」。服务端对 L2 守住这几条（INV-3）：
//     不能带 default_option（默认就是不做）、不进批量、不能一键采用推荐、没有自动过期；批准只可能来自用户
//     ——智能体没有任何作答确认项的工具。「批准前不执行」本身仍靠智能体守约（动手的是它），这点与阻塞式
//     interactive_feedback 相同。同步模式的阻塞确认不变。

type asyncAskArgs struct {
	Action        string                `json:"action,omitempty"`
	WorkflowID    string                `json:"workflow_id"`
	Title         string                `json:"title,omitempty"`
	Body          string                `json:"body,omitempty"`
	Options       []model.ConfirmOption `json:"options,omitempty"`
	Multi         bool                  `json:"multi,omitempty"`
	AllowNote     *bool                 `json:"allow_note,omitempty"` // 指针才分得清「没写」与「写了 false」：备注默认允许（#342，Q251 b），只有显式写 false 才关
	DefaultOption string                `json:"default_option,omitempty"`
	Risk          string                `json:"risk,omitempty"`
	Kind          string                `json:"kind,omitempty"`
	TaskID        looseInt              `json:"task_id,omitempty"`
	DocPath       string                `json:"doc_path,omitempty"`
	Anchor        string                `json:"anchor,omitempty"`
	Ref           string                `json:"ref,omitempty"`
	Status        string                `json:"status,omitempty"`
}

// asyncAskL2NoDefault：L2 确认项不能带 default_option。default_option 的意思是「我等待期间先按它推进」，
// 对不可逆的决定这句话本身就是错的——默认只能是「不做」。
const asyncAskL2NoDefault = "risk=L2 的确认项不能带 default_option：不可逆或高风险的决定没有「先按默认值做」，" +
	"用户明确批准之前一律不执行；去掉 default_option 再提交，并先做不依赖它的事。"

// asyncAskL2Notice 是 L2 确认项创建成功后随结果返回的提醒（l2_notice）。ref 是刚建好的 Q 编号。
func asyncAskL2Notice(ref string) string {
	return "这是 L2（不可逆 / 高风险）确认项：用户明确批准之前绝不执行这一步，没有答复就是不批准；它没有默认值、不进批量、不会自动过期。" +
		"先做不依赖它的事，不要为它停下来等；到收尾还没批准，就把依赖它的任务置「评审」并写明在等 " + ref + "（评审不挡收尾，但会一直被点名，直到有答复）。"
}

func (s *Server) handleAsyncAsk(ctx context.Context, args json.RawMessage) (any, error) {
	var a asyncAskArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, fmt.Errorf("参数无效: %w", err)
	}
	a.WorkflowID = strings.TrimSpace(a.WorkflowID)
	if a.WorkflowID == "" {
		return nil, fmt.Errorf("workflow_id 必填（用回执头里的 workflow_id）")
	}
	switch action := strings.TrimSpace(a.Action); action {
	case "", "create":
		return s.asyncAskCreate(ctx, a)
	case "get":
		return s.asyncAskGet(ctx, a)
	case "list":
		return s.asyncAskList(ctx, a)
	case "withdraw":
		return s.asyncAskWithdraw(ctx, a)
	default:
		return nil, fmt.Errorf("未知 action：%s（可用 create / get / list / withdraw）", action)
	}
}

// assignOptionIDs 给没写 id 的选项按位置补 a、b、c……（智能体常常只写文案）。
func assignOptionIDs(in []model.ConfirmOption) []model.ConfirmOption {
	out := make([]model.ConfirmOption, len(in))
	copy(out, in)
	for i := range out {
		if strings.TrimSpace(out[i].ID) == "" && i < 26 {
			out[i].ID = string(rune('a' + i))
		}
	}
	return out
}

func asyncAskUsageHint() string {
	return "答复会作为收件箱消息（确认项答复）送达：回执末尾出现 inbox: 提示行或 hook 提醒时，调用 workflow_context(action:\"inbox\") 读取；" +
		"也可以随时 async_ask get / list 查询。default_option 只是你等待期间的工作假设，不是用户的答复。"
}

// asyncAskUsageHintL2 是 L2 确认项的用法提示：同样讲清答复怎么读，但没有 default_option 那一句，
// 换成「没有明确批准就不执行」——选项文案由智能体自己写，批不批准以用户读到的那一项为准。
func asyncAskUsageHintL2() string {
	return "答复会作为收件箱消息（确认项答复）送达：回执末尾出现 inbox: 提示行或 hook 提醒时，调用 workflow_context(action:\"inbox\") 读取；" +
		"也可以随时 async_ask get / list 查询。只有答复里明确选了「批准」那一类的选项才算批准；没有答复、答复含糊或选了别的，都按未批准处理。"
}

func (s *Server) asyncAskCreate(ctx context.Context, a asyncAskArgs) (any, error) {
	// 没写 risk 默认按 L1（中间档）处理；写了的话只接受 L0 / L1 / L2。
	risk := model.ConfirmRiskL1
	if r := strings.ToUpper(strings.TrimSpace(a.Risk)); r != "" {
		if r != model.ConfirmRiskL0 && r != model.ConfirmRiskL1 && r != model.ConfirmRiskL2 {
			return nil, fmt.Errorf("risk 只能是 L0、L1 或 L2")
		}
		risk = r
	}
	// INV-3：L2 没有默认值。这一条先于其余校验，让智能体一次看到「不是补全参数就行，而是不能带默认值」。
	if risk == model.ConfirmRiskL2 && strings.TrimSpace(a.DefaultOption) != "" {
		return nil, errors.New(asyncAskL2NoDefault)
	}
	kind := strings.TrimSpace(a.Kind)
	if kind == "" {
		kind = model.ConfirmKindAsk
	}
	if kind != model.ConfirmKindAsk && kind != model.ConfirmKindPlan {
		return nil, fmt.Errorf("kind 只能是 ask 或 plan")
	}
	var docID uint
	if p := strings.TrimSpace(a.DocPath); p != "" {
		doc, err := s.store.GetProjectDocByRef(ctx, a.WorkflowID, p)
		if err != nil {
			return nil, fmt.Errorf("doc_path 无效：%w", err)
		}
		docID = doc.ID
	}
	// 备注默认允许：没写 allow_note、或写 true，都给用户备注框；只有显式写 false 才没有（此前默认不允许，
	// 没带 allow_note:true 的卡网页上没有备注框、服务端还拒绝备注，用户看到的就是「有的提问卡有备注、有的没有」）。
	allowNote := a.AllowNote == nil || *a.AllowNote
	item, created, err := s.store.CreateConfirmItem(ctx, store.ConfirmCreateInput{
		WorkflowID: a.WorkflowID, Kind: kind, Title: a.Title, Body: a.Body,
		Options: assignOptionIDs(a.Options), Multi: a.Multi, AllowNote: allowNote,
		DefaultOption: a.DefaultOption, Risk: risk, TaskSeq: int(a.TaskID),
		DocID: docID, Anchor: strings.TrimSpace(a.Anchor), CreatedBy: model.ConfirmCreatedByAgent,
	})
	if err != nil {
		return nil, err
	}
	if created {
		s.notifyConfirmUpdated(item)
		if parent := model.ConfirmAddresseeMainOf(item.Addressee); parent != "" {
			// 分支里的请示先送主会话定夺（#236 P2）：不打扰用户，改为提醒主会话读收件箱；转交 / 超时升级时才按新请示通知用户。
			s.notifyInbox(parent)
		} else {
			s.notifyAsk(item) // 通知闸：ask_card，受免打扰与会话静音约束
		}
	}
	pending, _ := s.store.CountPendingConfirms(ctx, a.WorkflowID)
	out := map[string]any{
		"ref": model.ConfirmRef(item.Seq), "request_id": model.ConfirmRef(item.Seq),
		"status": item.Status, "created": created, "pending_count": pending,
		"hint": asyncAskUsageHint(),
	}
	if !created {
		out["note"] = "同一问题（标题与选项相同）仍在待处理，没有重复创建，返回的是已有的那一条。"
	}
	if item.DefaultOption != "" {
		out["default_option"] = item.DefaultOption
	}
	if item.RoutedToMain() {
		out["routed_to"] = "main"
		out["route_note"] = s.asyncAskRouteNote(ctx)
	}
	// L2：回执里把「批准前绝不执行」说死，并把默认值那一句换掉（#217）。去重命中已有 L2 项时同样带上。
	if item.Risk == model.ConfirmRiskL2 {
		out["hint"] = asyncAskUsageHintL2()
		out["approval_required"] = true
		out["l2_notice"] = asyncAskL2Notice(model.ConfirmRef(item.Seq))
	}
	if pending > model.ConfirmPendingWarn {
		out["merge_hint"] = fmt.Sprintf("这个工作流现在有 %d 条待处理的确认项，尽量把相关问题合并成一条，别让用户逐条点。", pending)
	}
	return out, nil
}

func (s *Server) asyncAskGet(ctx context.Context, a asyncAskArgs) (any, error) {
	ref := strings.TrimSpace(a.Ref)
	if ref == "" {
		return nil, fmt.Errorf("get 需要 ref（如 Q12）")
	}
	item, err := s.store.GetConfirmItemByRef(ctx, a.WorkflowID, ref)
	if err != nil {
		return nil, err
	}
	view, err := s.store.ConfirmView(ctx, item)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"item": view}
	if item.Status == model.ConfirmStatusPending {
		// 还在等谁：分支里路由给主会话的请示 = main，其余 = user（转交 / 升级后也是 user，视图里的 escalation 写着原因）。
		if item.RoutedToMain() {
			out["awaiting"] = "main"
		} else {
			out["awaiting"] = "user"
		}
	}
	return out, nil
}

func (s *Server) asyncAskList(ctx context.Context, a asyncAskArgs) (any, error) {
	var statuses []string
	switch st := strings.TrimSpace(a.Status); st {
	case "":
		statuses = []string{model.ConfirmStatusPending}
	case "all":
	default:
		statuses = []string{st}
	}
	list, err := s.store.ListConfirmItems(ctx, store.ConfirmFilter{
		WorkflowID: a.WorkflowID, Statuses: statuses, Ascending: true, Limit: 100,
	})
	if err != nil {
		return nil, err
	}
	views, err := s.store.ConfirmViews(ctx, list)
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": views, "count": len(views)}, nil
}

func (s *Server) asyncAskWithdraw(ctx context.Context, a asyncAskArgs) (any, error) {
	ref := strings.TrimSpace(a.Ref)
	if ref == "" {
		return nil, fmt.Errorf("withdraw 需要 ref（如 Q12）")
	}
	item, err := s.store.WithdrawConfirmItem(ctx, a.WorkflowID, ref, true)
	if err != nil {
		return nil, err
	}
	s.notifyConfirmUpdated(item)
	view, err := s.store.ConfirmView(ctx, item)
	if err != nil {
		return nil, err
	}
	return map[string]any{"item": view}, nil
}

// asyncAskRouteNote 是路由给主会话的请示在 async_ask 返回里的说明：交给了谁、多久会升级、用户能不能直接答、答复怎么标注。
func (s *Server) asyncAskRouteNote(ctx context.Context) string {
	minutes := model.BranchEscalateDefaultMinutes
	if prefs, err := s.store.GetBranchPrefs(ctx); err == nil {
		minutes = prefs.EscalateAfterMinutes()
	}
	return fmt.Sprintf("这条请示先送给了你的主会话定夺（它开放了「定夺」）：它答复、转交，或超过 %d 分钟没人答复自动转交用户；用户也可以随时直接答复，先到先得。"+
		"答复仍作为收件箱消息（确认项答复）送达；主会话代答的会标注「主会话代为定夺，不是用户本人的答复」。", minutes)
}

func (s *Server) notifyConfirmUpdated(item *model.ConfirmItem) {
	if s.onUpdate == nil || item == nil {
		return
	}
	payload := map[string]any{
		"workflow_id": item.WorkflowID, "seq": item.Seq, "ref": model.ConfirmRef(item.Seq), "status": item.Status,
	}
	// 与 api.broadcastConfirmUpdated 同口径：带上这个工作流此刻待处理的条数，侧栏会话卡直接校准（#159）
	if s.store != nil {
		if n, err := s.store.CountPendingConfirms(context.Background(), item.WorkflowID); err == nil {
			payload["pending_count"] = n
		}
	}
	s.onUpdate("confirm_updated", payload)
}
