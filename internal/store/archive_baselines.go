package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 归档基线的存取（#272 阶段 2）。基线是增量导出的起点：每次令牌导出成功后登记一条（只存摘要，不存正文），
// 之后 `project_archive export since=<基线编号>` 只取相对它新增 / 改动的记录与删除清单。
//
// 生命周期：导出写出清单之前先登记（pending）——这样「包里写着某个基线编号」一定意味着「基线已经在库里」；
// 整个包完整写出之后才转为 ready（才能当起点）；写到一半失败就丢弃。进程在两步之间崩溃留下的 pending 行，
// 超过 ArchiveBaselinePendingTTL 由下一次清理丢掉。
//
// 数据库只有一个连接：这里每个函数都是短事务 / 短查询，调用方不要在遍历结果时调用它们；
// 摘要体（Digests）可能有几兆，只有 GetArchiveBaseline 会读它。

const (
	// ArchiveBaselineKeep 是每个（项目，令牌）保留的可用基线条数。
	ArchiveBaselineKeep = 5
	// ArchiveBaselineTTL 是基线从登记起的有效期。
	ArchiveBaselineTTL = 30 * 24 * time.Hour
	// ArchiveBaselinePendingTTL 是登记中（包还没写完）的基线最多保留多久。
	ArchiveBaselinePendingTTL = time.Hour
)

var (
	// ErrArchiveBaselineMissing：没有这条基线，或它不属于这把令牌 / 这个项目（两种情况对调用方不作区分，避免成为「编号是否存在」的探针）。
	ErrArchiveBaselineMissing = errors.New("archive baseline: not found")
	// ErrArchiveBaselineExpired：基线是这把令牌在这个项目里登记的，但已超过保留期。
	ErrArchiveBaselineExpired = errors.New("archive baseline: expired")
)

// ArchiveBaselineExpiresAt 是一条基线的到期时刻。
func ArchiveBaselineExpiresAt(b *model.ArchiveBaseline) time.Time {
	return b.CreatedAt.Add(ArchiveBaselineTTL)
}

// SaveArchiveBaseline 登记一条基线（状态 pending）。同一个编号可以重写：同一张下载票据重试时会重新生成包，也就重新登记；
// 但只能改写自己（同一项目、同一令牌）还没转正的那一条，已经 ready 的或别人的不能被覆盖。
func (s *Store) SaveArchiveBaseline(ctx context.Context, b *model.ArchiveBaseline) error {
	if b == nil || b.ID == "" || b.ProjectID == 0 || b.CredentialID == 0 || len(b.Digests) == 0 {
		return NewInvalidInputError("基线缺少编号 / 项目 / 令牌 / 摘要")
	}
	if b.Kind != model.ArchiveBaselineFull && b.Kind != model.ArchiveBaselineIncremental {
		return NewInvalidInputError(fmt.Sprintf("基线种类 %q 不认识", b.Kind))
	}
	if len(b.ManifestSHA256) != 64 {
		return NewInvalidInputError("基线缺少 manifest 的 SHA-256")
	}
	b.State = model.ArchiveBaselinePending
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now()
	}
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		var cur model.ArchiveBaseline
		err := tx.Select("id", "project_id", "credential_id", "state").Where("id = ?", b.ID).Take(&cur).Error
		switch {
		case err == nil:
			if cur.ProjectID != b.ProjectID || cur.CredentialID != b.CredentialID || cur.State != model.ArchiveBaselinePending {
				return NewConflictError("基线编号已被占用", 0)
			}
			if err := tx.Where("id = ?", b.ID).Delete(&model.ArchiveBaseline{}).Error; err != nil {
				return err
			}
		case errors.Is(err, gorm.ErrRecordNotFound):
		default:
			return err
		}
		return tx.Create(b).Error
	})
}

// CommitArchiveBaseline 把一条登记中的基线转为可用，并顺手按保留规则清理（这把令牌在这个项目里多出的旧基线、
// 过期的、登记中太久的、令牌或项目已不存在的）。基线不存在或不是登记中，返回 ErrArchiveBaselineMissing。
func (s *Store) CommitArchiveBaseline(ctx context.Context, id string, now time.Time) error {
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		var cur model.ArchiveBaseline
		if err := tx.Select("id", "project_id", "credential_id", "state").Where("id = ?", id).Take(&cur).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrArchiveBaselineMissing
			}
			return err
		}
		if cur.State != model.ArchiveBaselinePending {
			return ErrArchiveBaselineMissing
		}
		if err := tx.Model(&model.ArchiveBaseline{}).Where("id = ?", id).Update("state", model.ArchiveBaselineReady).Error; err != nil {
			return err
		}
		return pruneArchiveBaselines(tx, now, cur.ProjectID, cur.CredentialID)
	})
}

// DiscardArchiveBaseline 丢弃一条还没转正的基线（包没有完整写出）。已经 ready 的不动。
func (s *Store) DiscardArchiveBaseline(ctx context.Context, id string) error {
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Where("id = ? AND state = ?", id, model.ArchiveBaselinePending).Delete(&model.ArchiveBaseline{}).Error
	})
}

// GetArchiveBaseline 取一条可用的基线（含摘要体）。必须是这把令牌在这个项目里登记的、已经 ready 的：
// 不存在 / 不是它的 / 还在登记中 → ErrArchiveBaselineMissing；是它的但过了保留期 → ErrArchiveBaselineExpired。
func (s *Store) GetArchiveBaseline(ctx context.Context, id string, projectID, credentialID uint, now time.Time) (*model.ArchiveBaseline, error) {
	return s.getArchiveBaseline(ctx, id, projectID, credentialID, now, true)
}

// PeekArchiveBaseline 与 GetArchiveBaseline 的检查完全相同，但不读摘要体：登记导出时只需要确认「这条基线现在能用」和它的范围。
func (s *Store) PeekArchiveBaseline(ctx context.Context, id string, projectID, credentialID uint, now time.Time) (*model.ArchiveBaseline, error) {
	return s.getArchiveBaseline(ctx, id, projectID, credentialID, now, false)
}

func (s *Store) getArchiveBaseline(ctx context.Context, id string, projectID, credentialID uint, now time.Time, withDigests bool) (*model.ArchiveBaseline, error) {
	q := s.db.WithContext(ctx).Model(&model.ArchiveBaseline{})
	if !withDigests {
		q = q.Select("id", "project_id", "credential_id", "state", "kind", "parent_id", "export_id", "manifest_sha256", "include", "records", "exported_at", "created_at")
	}
	var b model.ArchiveBaseline
	err := q.Where("id = ? AND project_id = ? AND credential_id = ? AND state = ?",
		id, projectID, credentialID, model.ArchiveBaselineReady).Take(&b).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrArchiveBaselineMissing
	}
	if err != nil {
		return nil, err
	}
	if !now.Before(ArchiveBaselineExpiresAt(&b)) {
		return nil, ErrArchiveBaselineExpired
	}
	return &b, nil
}

// ListArchiveBaselines 列出这把令牌名下可用且没过期的基线（新的在前，不含摘要体）。projectIDs 非空时只列这些项目。
func (s *Store) ListArchiveBaselines(ctx context.Context, credentialID uint, projectIDs []uint, now time.Time) ([]model.ArchiveBaseline, error) {
	q := s.db.WithContext(ctx).Model(&model.ArchiveBaseline{}).
		Select("id", "project_id", "credential_id", "state", "kind", "parent_id", "export_id", "manifest_sha256", "include", "records", "exported_at", "created_at").
		Where("credential_id = ? AND state = ? AND created_at > ?", credentialID, model.ArchiveBaselineReady, now.Add(-ArchiveBaselineTTL))
	if len(projectIDs) > 0 {
		q = q.Where("project_id IN ?", projectIDs)
	}
	var out []model.ArchiveBaseline
	if err := q.Order("created_at DESC, id DESC").Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteArchiveBaselines 删除一把令牌的基线：projectID 为 0 = 它的全部。收回授权（关掉归档位、从名单去掉项目、停用、删除令牌）时调用，
// 收回之后它不该还留着可以接着增量的起点。
func (s *Store) DeleteArchiveBaselines(ctx context.Context, credentialID, projectID uint) (int64, error) {
	var n int64
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		q := tx.Where("credential_id = ?", credentialID)
		if projectID != 0 {
			q = q.Where("project_id = ?", projectID)
		}
		res := q.Delete(&model.ArchiveBaseline{})
		n = res.RowsAffected
		return res.Error
	})
	return n, err
}

// PruneArchiveBaselines 做一次全局清理：过期的、登记中太久的、令牌或项目已经不存在的。返回删除的条数。
func (s *Store) PruneArchiveBaselines(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		n, err = pruneArchiveBaselinesGlobal(tx, now)
		return err
	})
	return n, err
}

func pruneArchiveBaselinesGlobal(tx *gorm.DB, now time.Time) (int64, error) {
	var total int64
	del := func(res *gorm.DB) error {
		if res.Error != nil {
			return res.Error
		}
		total += res.RowsAffected
		return nil
	}
	if err := del(tx.Where("created_at <= ?", now.Add(-ArchiveBaselineTTL)).Delete(&model.ArchiveBaseline{})); err != nil {
		return total, err
	}
	if err := del(tx.Where("state = ? AND created_at <= ?", model.ArchiveBaselinePending, now.Add(-ArchiveBaselinePendingTTL)).Delete(&model.ArchiveBaseline{})); err != nil {
		return total, err
	}
	if err := del(tx.Where("credential_id NOT IN (?)", tx.Model(&model.MCPCredential{}).Select("id")).Delete(&model.ArchiveBaseline{})); err != nil {
		return total, err
	}
	if err := del(tx.Where("project_id NOT IN (?)", tx.Model(&model.Project{}).Select("id")).Delete(&model.ArchiveBaseline{})); err != nil {
		return total, err
	}
	return total, nil
}

// pruneArchiveBaselines 是 CommitArchiveBaseline 里的清理：先做全局那几类，再只保留这个（项目，令牌）最新的 ArchiveBaselineKeep 条可用基线。
func pruneArchiveBaselines(tx *gorm.DB, now time.Time, projectID, credentialID uint) error {
	if _, err := pruneArchiveBaselinesGlobal(tx, now); err != nil {
		return err
	}
	return tx.Exec(`DELETE FROM archive_baselines WHERE project_id = ? AND credential_id = ? AND state = ? AND id NOT IN (
		SELECT id FROM archive_baselines WHERE project_id = ? AND credential_id = ? AND state = ? ORDER BY created_at DESC, id DESC LIMIT ?)`,
		projectID, credentialID, model.ArchiveBaselineReady,
		projectID, credentialID, model.ArchiveBaselineReady, ArchiveBaselineKeep).Error
}
