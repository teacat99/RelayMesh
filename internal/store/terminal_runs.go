package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 系统开关（system_settings 键值表）里保存的终端相关键。
const (
	// SettingTerminalExecPaused 为 "1" 时全局暂停一切模型运行（G5 的全局开关，重启后保持）。
	SettingTerminalExecPaused = "terminal_exec_paused"
)

// RunFilter 是模型运行列表的过滤条件。
type RunFilter struct {
	Target       string
	ThreadKey    string
	CredentialID uint
	// CredentialName 与 Thread 按调用方名字与线程标签精确匹配（内部身份没有凭据编号，靠名字与标签认领自己的运行）。
	CredentialName string
	Thread         string
	// WorkflowID 只要这个工作流名下的运行（提交时带的工作流编号；#396 用它从运行记录里找 SDK 运行接过的对话）。
	WorkflowID string
	States     []string
	BeforeID   uint
	Limit      int
}

// CreateTerminalRun 写入一条新的运行记录。
func (s *Store) CreateTerminalRun(ctx context.Context, r *model.TerminalRun) error {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	// 开着保护时写库的是加密后的副本，调用方手里的记录保持明文；库生成的编号与时间再抄回去。
	rec := r
	if sealed := s.sealedRunCopy(r); sealed != nil {
		rec = sealed
	}
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Create(rec).Error
	})
	if rec != r {
		r.ID, r.CreatedAt, r.UpdatedAt = rec.ID, rec.CreatedAt, rec.UpdatedAt
	}
	return err
}

// UpdateTerminalRun 无条件更新一条运行记录的指定字段，返回是否命中了记录。
func (s *Store) UpdateTerminalRun(ctx context.Context, runID string, fields map[string]any) (bool, error) {
	if len(fields) == 0 {
		return false, nil
	}
	fields["updated_at"] = time.Now()
	fields = s.sealRunFields(runID, fields)
	var hit bool
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		res := tx.Model(&model.TerminalRun{}).Where("run_id = ?", runID).Updates(fields)
		hit = res.RowsAffected > 0
		return res.Error
	})
	return hit, err
}

// UpdateTerminalRunIf 只有当记录当前处于 fromStates 之一时才更新，返回是否生效。
// 终态不会被反向覆盖：服务端据此保证「一次运行只会有一个终态」。
func (s *Store) UpdateTerminalRunIf(ctx context.Context, runID string, fromStates []string, fields map[string]any) (bool, error) {
	if len(fields) == 0 || len(fromStates) == 0 {
		return false, nil
	}
	fields["updated_at"] = time.Now()
	fields = s.sealRunFields(runID, fields)
	var hit bool
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		res := tx.Model(&model.TerminalRun{}).
			Where("run_id = ? AND state IN ?", runID, fromStates).Updates(fields)
		hit = res.RowsAffected > 0
		return res.Error
	})
	return hit, err
}

// GetTerminalRun 按运行 ID 查询；不存在时返回 (nil, nil)。
func (s *Store) GetTerminalRun(ctx context.Context, runID string) (*model.TerminalRun, error) {
	var r model.TerminalRun
	err := s.db.WithContext(ctx).Where("run_id = ?", runID).First(&r).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	s.openRunRecord(&r)
	return &r, nil
}

// ListTerminalRuns 按 ID 倒序返回运行记录（游标翻页）。
func (s *Store) ListTerminalRuns(ctx context.Context, f RunFilter) ([]model.TerminalRun, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := s.db.WithContext(ctx).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).Limit(limit)
	if f.Target != "" {
		q = q.Where("target = ?", f.Target)
	}
	if f.ThreadKey != "" {
		q = q.Where("thread_key = ?", f.ThreadKey)
	}
	if f.CredentialID != 0 {
		q = q.Where("credential_id = ?", f.CredentialID)
	}
	if f.CredentialName != "" {
		q = q.Where("credential_name = ?", f.CredentialName)
	}
	if f.Thread != "" {
		q = q.Where("thread = ?", f.Thread)
	}
	if f.WorkflowID != "" {
		q = q.Where("workflow_id = ?", f.WorkflowID)
	}
	if len(f.States) > 0 {
		q = q.Where("state IN ?", f.States)
	}
	if f.BeforeID > 0 {
		q = q.Where("id < ?", f.BeforeID)
	}
	var out []model.TerminalRun
	if err := q.Find(&out).Error; err != nil {
		return nil, err
	}
	s.openRunRecords(out)
	return out, nil
}

// ThreadFilter 是线程汇总的过滤条件。
type ThreadFilter struct {
	Target       string
	CredentialID uint
	Limit        int
}

// ThreadStat 是一个线程（线程键）的汇总：运行总数、进行中与待批准的数量，以及首末两条运行的主键。
type ThreadStat struct {
	ThreadKey string `json:"thread_key"`
	Total     int64  `json:"total"`
	Active    int64  `json:"active"`
	Awaiting  int64  `json:"awaiting"`
	FirstID   uint   `json:"first_id"`
	LastID    uint   `json:"last_id"`
}

// ListTerminalThreads 按「最近一次运行」倒序返回线程汇总。只聚合元数据，不读取预览等大字段。
func (s *Store) ListTerminalThreads(ctx context.Context, f ThreadFilter) ([]ThreadStat, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q := s.db.WithContext(ctx).Model(&model.TerminalRun{}).
		Select("thread_key, COUNT(*) AS total, "+
			"SUM(CASE WHEN state IN (?, ?) THEN 1 ELSE 0 END) AS active, "+
			"SUM(CASE WHEN state = ? THEN 1 ELSE 0 END) AS awaiting, "+
			"MIN(id) AS first_id, MAX(id) AS last_id",
			model.RunAwaitingApproval, model.RunRunning, model.RunAwaitingApproval).
		Group("thread_key").
		Order("last_id DESC").
		Limit(limit)
	if f.Target != "" {
		q = q.Where("target = ?", f.Target)
	}
	if f.CredentialID != 0 {
		q = q.Where("credential_id = ?", f.CredentialID)
	}
	var out []ThreadStat
	if err := q.Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// ListTerminalRunsByIDs 按主键批量读取运行记录（线程汇总取首末两条用）。
func (s *Store) ListTerminalRunsByIDs(ctx context.Context, ids []uint) ([]model.TerminalRun, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []model.TerminalRun
	if err := s.db.WithContext(ctx).Where("id IN ?", ids).Find(&out).Error; err != nil {
		return nil, err
	}
	s.openRunRecords(out)
	return out, nil
}

// FindTerminalRunByIdempotency 按 (凭据, 幂等键) 查找已有运行；用于 terminal_exec 的重试去重。
func (s *Store) FindTerminalRunByIdempotency(ctx context.Context, credentialID uint, key string) (*model.TerminalRun, error) {
	if strings.TrimSpace(key) == "" {
		return nil, nil
	}
	var r model.TerminalRun
	err := s.db.WithContext(ctx).
		Where("credential_id = ? AND idempotency_key = ?", credentialID, key).
		Order("id DESC").First(&r).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	s.openRunRecord(&r)
	return &r, nil
}

// ListActiveTerminalRuns 返回所有尚未终结的运行（待批准或运行中），Hub 启动时据此恢复内存索引。
func (s *Store) ListActiveTerminalRuns(ctx context.Context) ([]model.TerminalRun, error) {
	var out []model.TerminalRun
	err := s.db.WithContext(ctx).
		Where("state IN ?", []string{model.RunAwaitingApproval, model.RunRunning}).
		Order("id ASC").Find(&out).Error
	if err == nil {
		s.openRunRecords(out)
	}
	return out, err
}

// PruneTerminalRuns 删除结束时间早于 cutoff 的运行元数据，返回删除条数。
func (s *Store) PruneTerminalRuns(ctx context.Context, cutoff time.Time) (int64, error) {
	var n int64
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		res := tx.Where("ended_at IS NOT NULL AND ended_at < ?", cutoff).Delete(&model.TerminalRun{})
		n = res.RowsAffected
		return res.Error
	})
	return n, err
}

// RunPrunePreview 是「清理已结束的模型运行记录」的预览：按与 PruneTerminalRuns 完全相同的条件数一遍，不改任何数据。
type RunPrunePreview struct {
	// Count 是结束时间早于截止时间的已结束运行条数（进行中与待批准的永远不在其中）。
	Count int64 `json:"count"`
	// Sealed 是其中文本列已加密的条数。
	Sealed int64 `json:"sealed"`
	// Oldest / Newest 是这批记录里最早与最晚的结束时间；没有记录时缺省。
	Oldest *time.Time `json:"oldest,omitempty"`
	Newest *time.Time `json:"newest,omitempty"`
}

// PreviewPruneTerminalRuns 统计「按 cutoff 清理会删掉什么」。它与 PruneTerminalRuns 用同一个条件，所以预览与真正删除的集合一致。
func (s *Store) PreviewPruneTerminalRuns(ctx context.Context, cutoff time.Time) (RunPrunePreview, error) {
	var v RunPrunePreview
	base := func() *gorm.DB {
		return s.db.WithContext(ctx).Model(&model.TerminalRun{}).Where("ended_at IS NOT NULL AND ended_at < ?", cutoff)
	}
	if err := base().Count(&v.Count).Error; err != nil {
		return v, err
	}
	if v.Count == 0 {
		return v, nil
	}
	// 五个文本列是一起加密的，数 command 一列就够（与 TerminalRunUsage 同一个判据）。
	if err := base().Where("substr(command, 1, ?) = ?", len(runSealPrefix), runSealPrefix).Count(&v.Sealed).Error; err != nil {
		return v, err
	}
	// 不用 MIN / MAX：SQLite 的聚合结果丢了列类型，驱动会当字符串返回、扫不进 time.Time（见 TerminalRunUsage）。
	var first, last model.TerminalRun
	if err := base().Select("ended_at").Order("ended_at ASC").Limit(1).Take(&first).Error; err != nil {
		return v, err
	}
	if err := base().Select("ended_at").Order("ended_at DESC").Limit(1).Take(&last).Error; err != nil {
		return v, err
	}
	v.Oldest, v.Newest = first.EndedAt, last.EndedAt
	return v, nil
}

// RunPruneChangedError 表示「预览之后数据变了」：按 cutoff 现在会删掉的条数与调用方预览时看到的不一致，一条都没有删。
type RunPruneChangedError struct {
	// Count 是按同一个 cutoff 现在实际会删掉的条数。
	Count int64
}

func (e *RunPruneChangedError) Error() string {
	return "预览之后数据变了：现在会清理 " + strconv.FormatInt(e.Count, 10) + " 条，与预览时不一致，请重新预览"
}

// PruneTerminalRunsExpect 是「带着预览结果确认」的清理：只有按 cutoff 实际删掉的条数恰好等于 expect 才提交，
// 否则整个事务回滚、一条都不删，并返回 *RunPruneChangedError（带当前条数）。条件与 PruneTerminalRuns 相同：只删已结束的。
// 判断放在删除之后、提交之前（用 RowsAffected），所以预览与删除之间新结束的运行不会被悄悄多删。
func (s *Store) PruneTerminalRunsExpect(ctx context.Context, cutoff time.Time, expect int64) (int64, error) {
	var n int64
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		res := tx.Where("ended_at IS NOT NULL AND ended_at < ?", cutoff).Delete(&model.TerminalRun{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != expect {
			return &RunPruneChangedError{Count: res.RowsAffected}
		}
		n = res.RowsAffected
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// PruneTerminalRunsOverCap 在运行记录总条数超过 max 时，按编号从旧到新删掉已结束的记录，直到不超过 max；
// 进行中与待批准的永远不删（所以已结束的不够删时，总数可能仍高于 max）。max <= 0 表示不限。返回删除条数。
// 它与按天清理互相独立：按天先删老的，这里再兜住「短时间里大量运行」撑出来的条数。
func (s *Store) PruneTerminalRunsOverCap(ctx context.Context, max int) (int64, error) {
	if max <= 0 {
		return 0, nil
	}
	var n int64
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var total int64
		if err := tx.Model(&model.TerminalRun{}).Count(&total).Error; err != nil {
			return err
		}
		excess := total - int64(max)
		if excess <= 0 {
			return nil
		}
		oldest := tx.Model(&model.TerminalRun{}).Select("id").Where("ended_at IS NOT NULL").Order("id ASC").Limit(int(excess))
		res := tx.Where("id IN (?)", oldest).Delete(&model.TerminalRun{})
		n = res.RowsAffected
		return res.Error
	})
	return n, err
}

// TerminalRunUsage 是 Hub 库里模型运行记录的占用概况（设置页「存储与保护」展示）。
type TerminalRunUsage struct {
	Total  int64      `json:"total"`
	Active int64      `json:"active"` // 待批准 + 运行中
	Sealed int64      `json:"sealed"` // 文本列已加密的条数
	Oldest *time.Time `json:"oldest,omitempty"`
}

// TerminalRunUsage 统计运行记录的条数、其中已加密的条数与最早一条的创建时间。只读、不取大字段。
func (s *Store) TerminalRunUsage(ctx context.Context) (TerminalRunUsage, error) {
	var u TerminalRunUsage
	db := s.db.WithContext(ctx).Model(&model.TerminalRun{})
	if err := db.Count(&u.Total).Error; err != nil {
		return u, err
	}
	if u.Total == 0 {
		return u, nil
	}
	if err := s.db.WithContext(ctx).Model(&model.TerminalRun{}).
		Where("state IN ?", []string{model.RunAwaitingApproval, model.RunRunning}).Count(&u.Active).Error; err != nil {
		return u, err
	}
	// 五列是一起加密的，数 command 一列就够；substr 精确比较（LIKE 在 SQLite 里不区分 ASCII 大小写）。
	if err := s.db.WithContext(ctx).Model(&model.TerminalRun{}).
		Where("substr(command, 1, ?) = ?", len(runSealPrefix), runSealPrefix).Count(&u.Sealed).Error; err != nil {
		return u, err
	}
	// 不用 MIN(created_at)：SQLite 的聚合结果丢了列类型，驱动会当字符串返回、扫不进 time.Time。
	var first model.TerminalRun
	switch err := s.db.WithContext(ctx).Select("created_at").Order("created_at ASC").Limit(1).Take(&first).Error; {
	case err == nil:
		at := first.CreatedAt
		u.Oldest = &at
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return u, err
	}
	return u, nil
}

// DeleteTerminalRunsOfHost 删除一台主机的全部运行元数据（删除主机时调用）。
func (s *Store) DeleteTerminalRunsOfHost(ctx context.Context, machineCode string) error {
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Where("target = ?", machineCode).Delete(&model.TerminalRun{}).Error
	})
}

// HostModelUpdate 描述对主机「模型访问」设置的一次修改；nil 字段表示不修改。
type HostModelUpdate struct {
	AllowModel  *bool
	ExecMode    *string
	ModelPaused *bool
	// DefaultForNewModels 是主机对新建模型授权的默认态（allow / deny）；归一后比较，deny 与空串视为同一状态。
	DefaultForNewModels *string
}

// ValidateHostExecMode 校验主机的执行模式（空串等价于 auto）。
func ValidateHostExecMode(v string) error {
	switch v {
	case "", model.TerminalModeAuto, model.TerminalModeApprove, model.TerminalModeReadonly:
		return nil
	}
	return errors.New("执行模式只能是 auto / approve / readonly")
}

// SetTerminalHostModel 修改主机的模型访问设置，返回修改后的记录与是否有变化。
func (s *Store) SetTerminalHostModel(ctx context.Context, machineCode string, u HostModelUpdate) (host *model.TerminalHost, changed bool, err error) {
	if u.ExecMode != nil {
		if err := ValidateHostExecMode(*u.ExecMode); err != nil {
			return nil, false, err
		}
	}
	if u.DefaultForNewModels != nil {
		if err := ValidateHostDefaultForNewModels(*u.DefaultForNewModels); err != nil {
			return nil, false, err
		}
	}
	err = s.WithTx(ctx, func(tx *gorm.DB) error {
		var h model.TerminalHost
		if err := tx.Where("machine_code = ?", machineCode).First(&h).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrTerminalHostNotFound
			}
			return err
		}
		updates := map[string]any{}
		if u.AllowModel != nil && h.AllowModel != *u.AllowModel {
			updates["allow_model"] = *u.AllowModel
			h.AllowModel = *u.AllowModel
		}
		if u.ExecMode != nil && h.ExecMode != *u.ExecMode {
			updates["exec_mode"] = *u.ExecMode
			h.ExecMode = *u.ExecMode
		}
		if u.ModelPaused != nil && h.ModelPaused != *u.ModelPaused {
			updates["model_paused"] = *u.ModelPaused
			h.ModelPaused = *u.ModelPaused
		}
		if u.DefaultForNewModels != nil {
			if want := HostDefaultState(*u.DefaultForNewModels); HostDefaultState(h.DefaultForNewModels) != want {
				updates["default_for_new_models"] = want
				h.DefaultForNewModels = want
			}
		}
		host = &h
		if len(updates) == 0 {
			return nil
		}
		changed = true
		return tx.Model(&model.TerminalHost{}).Where("machine_code = ?", machineCode).Updates(updates).Error
	})
	return host, changed, err
}

// GetSystemFlag 读取一个布尔系统开关（值 "1" 为真）；不存在视为假。
func (s *Store) GetSystemFlag(ctx context.Context, key string) (bool, error) {
	var rec model.SystemSetting
	err := s.db.WithContext(ctx).Where("key = ?", key).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	return rec.Value == "1", nil
}

// SetSystemFlag 写入一个布尔系统开关。
func (s *Store) SetSystemFlag(ctx context.Context, key string, on bool) error {
	val := "0"
	if on {
		val = "1"
	}
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Save(&model.SystemSetting{Key: key, Value: val, UpdatedAt: time.Now()}).Error
	})
}
