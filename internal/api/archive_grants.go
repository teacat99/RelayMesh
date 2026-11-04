package api

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 「项目归档导出」授权的管理（#272）：谁能给令牌授予这一位、授予与收回怎么留痕。
//
// 这一位让持令牌的脚本 / 智能体取走一个项目的全部过程信息，所以与终端位同级：授予要二次解锁（重新输入密码换取的解锁令牌），
// 收紧（关掉这一位、从名单里去掉项目、停用、删除）只需登录——刹车不该比油门难踩。

// carriesArchive 判断一个令牌是否带有「项目归档导出」相关的授权（位或名单任一）。
func carriesArchive(c *model.MCPCredential) bool {
	return c != nil && (c.Permissions.Archive || len(c.ArchiveProjects) > 0)
}

// effectiveArchiveProjects 返回这把令牌此刻真正能导出的项目：归档位开着、令牌启用，名单里的项目才算数。
func effectiveArchiveProjects(c *model.MCPCredential) map[uint]struct{} {
	out := map[uint]struct{}{}
	if c == nil || !c.Permissions.Archive || !c.IsActive {
		return out
	}
	for _, id := range c.ArchiveProjects {
		out[id] = struct{}{}
	}
	return out
}

// archiveListTightens 判断请求里的 archive_projects 是否只是在收窄：新名单是旧名单的子集（归档位随请求不变或关闭）。
// 解析失败按「不是收窄」处理（保守：要求解锁）。
func archiveListTightens(before *model.MCPCredential, raw any) bool {
	list, err := store.ParseArchiveProjects(raw)
	if err != nil {
		return false
	}
	if before == nil {
		return len(list) == 0
	}
	for _, id := range list {
		if !before.ArchiveProjects.Contains(id) {
			return false
		}
	}
	return true
}

// checkArchiveProjectsExist 核对新加入名单的项目都真实存在；已经在旧名单里的不再查（项目被删除后名单里残留的编号
// 不应让用户连无关的修改都保存不了——它们在运行时本来就导不出东西）。
func (h *APIHandler) checkArchiveProjectsExist(ctx context.Context, ids model.UintList, existing model.UintList) error {
	for _, id := range ids {
		if existing.Contains(id) {
			continue
		}
		if _, err := h.store.GetProject(ctx, id); err != nil {
			var ae *store.AppError
			if errors.As(err, &ae) && ae.Kind == store.ErrNotFound {
				return fmt.Errorf("项目 %d 不存在（可能已被删除）", id)
			}
			return err
		}
	}
	return nil
}

// auditArchiveGrantChange 把「这把令牌现在能导出哪些项目」的变化写进每个相关项目的审计：
// 新能导出的项目记 archive.grant，不再能导出的项目记 archive.revoke。比较的是有效授权（位开着 + 令牌启用 + 在名单里），
// 所以停用 / 重新启用 / 删除令牌也会留下痕迹。before 为 nil = 新建，after 为 nil = 删除。
func (h *APIHandler) auditArchiveGrantChange(ctx context.Context, before, after *model.MCPCredential) {
	was, now := effectiveArchiveProjects(before), effectiveArchiveProjects(after)
	ref := after
	if ref == nil {
		ref = before
	}
	if ref == nil {
		return
	}
	emit := func(action string, ids []uint) {
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		for _, pid := range ids {
			_, _ = h.store.AddAuditEvent(context.WithoutCancel(ctx), store.AuditInput{
				ProjectID: pid, ActorKind: "human", ActorRef: "human", ActorLabel: "你",
				Action: action, ScopeKind: "project", ScopeRef: strconv.FormatUint(uint64(pid), 10), Target: ref.Name,
				Detail: map[string]any{"credential_id": ref.ID, "credential_name": ref.Name},
			})
		}
	}
	var granted, revoked []uint
	for id := range now {
		if _, ok := was[id]; !ok {
			granted = append(granted, id)
		}
	}
	for id := range was {
		if _, ok := now[id]; !ok {
			revoked = append(revoked, id)
		}
	}
	emit(model.AuditArchiveGrant, granted)
	emit(model.AuditArchiveRevoke, revoked)

	// 收回之后它不该还留着可以接着做增量的起点（基线只存摘要，不含正文，但归属已经变了）：
	// 删除令牌 = 它的全部基线；收回某个项目 = 它在这个项目里的基线。
	bg := context.WithoutCancel(ctx)
	if after == nil {
		_, _ = h.store.DeleteArchiveBaselines(bg, ref.ID, 0)
		return
	}
	for _, pid := range revoked {
		_, _ = h.store.DeleteArchiveBaselines(bg, ref.ID, pid)
	}
}
