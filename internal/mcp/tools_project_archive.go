package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/config"
	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/oauth"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// project_archive：把授权项目的过程信息打成归档包，给智能体与脚本做定时备份（#272，设计见 docs/project-archive.md）。
//
// 这里只做「资格」与协议适配，打包与下载票据都在 api 一侧（ArchiveExporter）：
//  1. 凭据带「项目归档导出」位（Permissions.Archive；没有它，这个工具连 tools/list 里都没有，dispatchTool 也先拒绝）；
//  2. 项目必须在凭据自己的名单（MCPCredential.ArchiveProjects）里——名单是人在凭据页勾选的，调用里自报的
//     workflow_id / 目录只用于审计署名，从不影响放行：身份是自报的，令牌才是安全边界；
//  3. 只有经请求头的数据库凭据可以（环境变量令牌、stdio、开放访问、能力 URL、OAuth 授权都不带这一位）。
//
// 工具从不把包的内容放进对话：export 只登记一次导出并给出一次性下载票据，调用方用 curl 取。

// ArchiveActor 是发起归档操作的调用方：MCP 一侧已经确认它的凭据有资格操作 ArchiveRequest 里的项目。
type ArchiveActor struct {
	CredentialID   uint
	CredentialName string
	// TokenSHA256 是本次调用所用令牌的 SHA-256（十六进制）：下载票据绑定到它，令牌重新生成后旧票据立即作废。令牌本身从不出现在这里。
	TokenSHA256 string
	// Label 是审计署名：「令牌名称 + 自报身份」。
	Label    string
	RemoteIP string
	// BaseURL 是本次请求的 scheme://host，用来拼下载网址。
	BaseURL string
}

// ArchiveRequest 是一次 plan / export 的参数（已通过 MCP 一侧的项目名单检查，类别与群的取值由 api 一侧校验）。
type ArchiveRequest struct {
	ProjectID uint
	Include   []string
	Groups    []string
	AfterSeq  int64
	// Since 非空 = 增量导出：相对这条基线（这把令牌在这个项目里登记的）新增 / 改动 / 删除的记录。
	// 范围由基线决定，所以 MCP 一侧已经确认它没有与 Include / Groups / AfterSeq 同用。
	Since string
}

// ArchiveExporter 是归档导出的服务端能力（由 api 包实现：读库、签发下载票据、记账与审计）。
// 返回的错误可以实现 ErrorCode() string 以带上稳定的拒绝码。
type ArchiveExporter interface {
	// Plan 只读地描述这次导出会包含什么；不登记任何东西。
	Plan(ctx context.Context, actor ArchiveActor, req ArchiveRequest) (any, error)
	// Issue 登记一次导出并返回一次性下载票据（包在下载时才生成）。
	Issue(ctx context.Context, actor ArchiveActor, req ArchiveRequest) (any, error)
	// Status 查看这把令牌名下的一次导出（exportID 为空 = 列出最近的）。
	Status(ctx context.Context, actor ArchiveActor, exportID string) (any, error)
}

// SetArchiveExporter 注入归档导出的能力；不注入时工具返回明确的错误。
func (s *Server) SetArchiveExporter(e ArchiveExporter) {
	s.termMu.Lock()
	s.archiveExporter = e
	s.termMu.Unlock()
}

func (s *Server) archiveExporterOf() ArchiveExporter {
	s.termMu.RLock()
	defer s.termMu.RUnlock()
	return s.archiveExporter
}

// archiveToolError 是 MCP 一侧（调用方资格、参数形状）的拒绝：Code 稳定，Message 是一句带下一步的中文。
type archiveToolError struct {
	Code    string
	Message string
}

func (e *archiveToolError) Error() string     { return e.Message }
func (e *archiveToolError) ErrorCode() string { return e.Code }

// flexStrings 接受一个字符串或字符串数组（模型常把单个群写成字符串）。
type flexStrings []string

func (f *flexStrings) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = nil
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexStrings{s}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return errors.New("应是字符串或字符串数组")
	}
	*f = list
	return nil
}

type archiveToolArgs struct {
	Action           string      `json:"action"`
	ProjectID        flexInt     `json:"project_id"`
	Include          flexStrings `json:"include"`
	Group            flexStrings `json:"group"`
	AfterSeq         flexInt     `json:"after_seq"`
	ExportID         string      `json:"export_id"`
	Since            string      `json:"since"`
	WorkflowID       string      `json:"workflow_id"`
	ProjectDirectory string      `json:"project_directory"`
	HostName         string      `json:"host_name"`
}

func archiveFail(err error) (any, bool, error) {
	var ce interface{ ErrorCode() string }
	if errors.As(err, &ce) {
		payload := map[string]any{"error": map[string]string{"code": ce.ErrorCode(), "message": err.Error()}}
		b, _ := json.MarshalIndent(payload, "", "  ")
		return toolCallResult{Content: []mcpContentItem{{Type: "text", Text: string(b)}}, IsError: true}, true, nil
	}
	return nil, true, err
}

// archiveActorLabel 是审计署名：令牌名称加调用方自报的身份（自报的部分只是线索，不是凭证）。
func archiveActorLabel(credName string, a *archiveToolArgs) string {
	label := "令牌「" + credName + "」"
	var who []string
	if v := strings.TrimSpace(a.WorkflowID); v != "" {
		who = append(who, "工作流 "+clampRunes(v, 60))
	}
	if v := strings.TrimSpace(a.ProjectDirectory); v != "" {
		who = append(who, clampRunes(v, 80))
	}
	if v := strings.TrimSpace(a.HostName); v != "" {
		who = append(who, "主机 "+clampRunes(v, 40))
	}
	if len(who) > 0 {
		label += " · 自报 " + strings.Join(who, " / ")
	}
	return label
}

// archiveDenyAudit 把被拒绝的尝试记进项目审计（动作 project.export，结果 deny）：同一把令牌、同一个项目、同一个原因 30 分钟内只记一条。
func (s *Server) archiveDenyAudit(ctx context.Context, actor ArchiveActor, projectID uint, code string) {
	_, _ = s.store.AddAuditEvent(ctx, store.AuditInput{
		ProjectID: projectID, ActorKind: "token", ActorRef: "token:" + strconv.FormatUint(uint64(actor.CredentialID), 10), ActorLabel: actor.Label,
		Action: model.AuditProjectExport, ScopeKind: "project", ScopeRef: strconv.FormatUint(uint64(projectID), 10),
		Result: model.AuditDeny, Dedupe: store.AuditCrossReadDedupe, DedupeExact: true,
		Detail: map[string]any{"via": "mcp", "code": code},
	})
}

func (s *Server) handleProjectArchive(ctx context.Context, credCtx *CredentialContext, raw json.RawMessage) (any, bool, error) {
	exporter := s.archiveExporterOf()
	if exporter == nil {
		return archiveFail(&archiveToolError{"archive_unavailable", "归档导出在这个服务上不可用"})
	}
	// 只有经请求头的数据库凭据可以：没有凭据快照就没有项目名单，也就没有任何范围。
	if credCtx == nil || credCtx.Credential == nil || !credCtx.Credential.Permissions.Archive {
		return archiveFail(&archiveToolError{"not_allowed", "这个令牌没有「项目归档导出」权限；请用户在 Web 的权限页为它授予并勾选项目"})
	}
	cred := credCtx.Credential
	if cred.Capability || cred.Hidden || cred.OAuthSource != "" {
		return archiveFail(&archiveToolError{"not_allowed", "能力 URL 与 OAuth 授权的凭据不能做归档导出，请改用普通令牌"})
	}
	// 令牌强度：与终端工具同样的运行时兜底（创建 / 启用时服务端已校验过一遍；这里防数据库被手工改动、或令牌后来被判定为弱）。
	if w := config.MCPTokenWeakness(credCtx.TokenString); w != "" {
		return archiveFail(&archiveToolError{"weak_token", "令牌强度不足以做归档导出（" + w + "），请在 Web 的权限页重新生成令牌"})
	}

	var args archiveToolArgs
	if err := decodeToolArgs(raw, &args); err != nil {
		return archiveFail(&archiveToolError{"bad_request", err.Error()})
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	switch action {
	case "":
		action = "plan"
	case "plan", "export", "status":
	default:
		return archiveFail(&archiveToolError{"bad_action", "action 只能是 plan / export / status，得到 " + strconv.Quote(clampRunes(action, 30))})
	}

	sum := sha256.Sum256([]byte(credCtx.TokenString))
	actor := ArchiveActor{
		CredentialID: cred.ID, CredentialName: cred.Name, TokenSHA256: hex.EncodeToString(sum[:]),
		Label: archiveActorLabel(cred.Name, &args), RemoteIP: credCtx.RemoteIP, BaseURL: credCtx.BaseURL,
	}

	if action == "status" {
		res, err := exporter.Status(ctx, actor, strings.TrimSpace(args.ExportID))
		if err != nil {
			return archiveFail(err)
		}
		return res, false, nil
	}

	// plan / export：先把项目钉死在这把令牌的名单里。
	allowed := cred.ArchiveProjects
	if len(allowed) == 0 {
		return archiveFail(&archiveToolError{"no_projects", "这个令牌没有勾选任何允许导出的项目；请用户在 Web 的权限页为它选择项目"})
	}
	var pid uint
	switch {
	case args.ProjectID.Set:
		if args.ProjectID.V <= 0 || args.ProjectID.V > 1<<31 {
			return archiveFail(&archiveToolError{"bad_request", "project_id 必须是正整数"})
		}
		pid = uint(args.ProjectID.V)
	case len(allowed) == 1:
		pid = allowed[0]
	default:
		ids := make([]string, 0, len(allowed))
		for _, id := range allowed {
			ids = append(ids, strconv.FormatUint(uint64(id), 10))
		}
		return archiveFail(&archiveToolError{"project_required", "这个令牌允许导出多个项目，请用 project_id 指明是哪一个（可选：" + strings.Join(ids, "、") + "）"})
	}
	if !allowed.Contains(pid) {
		s.archiveDenyAudit(ctx, actor, pid, "project_not_allowed")
		return archiveFail(&archiveToolError{"project_not_allowed", fmt.Sprintf("这个令牌不能导出项目 %d：它不在令牌的允许名单里（名单由用户在 Web 的权限页设置）", pid)})
	}
	if args.AfterSeq.Set && int64(args.AfterSeq.V) < 0 {
		return archiveFail(&archiveToolError{"bad_request", "after_seq 必须是不小于 0 的整数"})
	}
	groups := make([]string, 0, len(args.Group))
	for _, g := range args.Group {
		if g = strings.TrimSpace(g); g != "" {
			groups = append(groups, g)
		}
	}
	since := strings.TrimSpace(args.Since)
	if since != "" {
		if action != "export" {
			return archiveFail(&archiveToolError{"bad_request", "since 只能用于 action=export（增量导出）；plan 是对「完整导出」的只读预览"})
		}
		if len(args.Include) > 0 || len(groups) > 0 || args.AfterSeq.V != 0 {
			return archiveFail(&archiveToolError{"since_conflict", "since 不能与 include / group / after_seq 同用：增量包的范围由它基于的基线决定。要换范围请先做一次新的全量导出（不带 since）"})
		}
	}
	req := ArchiveRequest{ProjectID: pid, Include: []string(args.Include), Groups: groups, AfterSeq: int64(args.AfterSeq.V), Since: clampRunes(since, 80)}

	var (
		res any
		err error
	)
	if action == "plan" {
		res, err = exporter.Plan(ctx, actor, req)
	} else {
		res, err = exporter.Issue(ctx, actor, req)
	}
	if err != nil {
		return archiveFail(err)
	}
	return res, false, nil
}

// errArchiveCredentialDenied 是下载端点上令牌未知 / 形状不对 / 不是普通数据库凭据时统一返回的错误：不透露任何凭据是否存在。
var errArchiveCredentialDenied = errors.New("Unauthorized: invalid or missing token")

// ArchiveCredential 解析归档下载端点上出示的令牌，规则与 MCP 请求头令牌一致，但只认数据库里的普通凭据：
// 环境变量令牌、开放访问、OAuth 授权、能力 URL 都不带归档位，也就不会在这里被接受。停用 / 过期 / 来源白名单的检查与
// MCP 通道共用同一套（admitCredential），通过后登记一次使用。
func (s *Server) ArchiveCredential(ctx context.Context, tokenString, remoteIP string) (*CredentialContext, error) {
	tokenString = strings.TrimSpace(tokenString)
	if tokenString == "" || oauth.IsAccessTokenFormat(tokenString) {
		return nil, errArchiveCredentialDenied
	}
	cred, err := s.store.FindCredentialByToken(ctx, tokenString)
	if err != nil {
		return nil, fmt.Errorf("internal error checking credentials: %w", err)
	}
	if cred == nil || cred.Capability {
		return nil, errArchiveCredentialDenied
	}
	cc, err := s.admitCredential(WithClientIP(ctx, remoteIP), cred, false)
	if err != nil {
		return nil, err
	}
	cc.TokenString = tokenString
	cc.RemoteIP = remoteIP
	return cc, nil
}
