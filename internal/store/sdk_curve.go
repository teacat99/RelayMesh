package store

import (
	"context"
	"sort"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// SDK 预设的资源曲线（#401）：Hub 把垫片写的 system/rm_stats 行按「预设 + 分钟」存成桶（model.SDKCurveBucket），
// 只留最近 7 日，随预设一起删除。写入由运行监视（internal/terminal/run_curve.go）做，读取由 GET /launchers/:id/curve。

const (
	// SDKCurveRetentionMinutes 是曲线保留的时长（7 日，以分钟计）；更早的桶每小时清理一次。
	SDKCurveRetentionMinutes = 7 * 24 * 60
	// sdkCurveLookupChunk 是一次查「这批桶有没有已存在的」时 IN 里放多少分钟（SQLite 的变量上限是 32766，这里远低于它）。
	sdkCurveLookupChunk = 400
	// sdkCurveWriteChunk 是一次批量写入多少行（每行 9 列）。
	sdkCurveWriteChunk = 200
)

// sdkCurveWins 判断 n 能不能换掉库里已有的 o：样本多的一方为准；样本数相同且是真实样本（> 0）就换成新的（同一段输出重放，
// 数字一样，换不换都无所谓，但「后来的」更接近完整）；补齐的桶（样本 0）永远不盖掉已有的行——无论已有的是真实的还是补齐的。
func sdkCurveWins(n, o model.SDKCurveBucket) bool {
	switch {
	case n.Samples <= 0:
		return false
	case n.Samples > o.Samples:
		return true
	default:
		return n.Samples == o.Samples
	}
}

// UpsertSDKCurveBuckets 写入一批分钟桶（可以来自多个预设）；已有的桶按 sdkCurveWins 取舍。幂等：同一批重复写不改变结果。
// 返回实际写入（新增或替换）的行数。
func (s *Store) UpsertSDKCurveBuckets(ctx context.Context, rows []model.SDKCurveBucket) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	// 批内先按主键去重（同一桶出现多次时留更好的那个），再按预设分组。
	type key struct {
		launcher string
		minute   int64
	}
	best := make(map[key]model.SDKCurveBucket, len(rows))
	for _, r := range rows {
		if r.LauncherID == "" || r.Minute <= 0 {
			continue
		}
		k := key{r.LauncherID, r.Minute}
		if old, ok := best[k]; !ok || sdkCurveWins(r, old) {
			best[k] = r
		}
	}
	byLauncher := make(map[string][]int64)
	for k := range best {
		byLauncher[k.launcher] = append(byLauncher[k.launcher], k.minute)
	}
	written := 0
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var out []model.SDKCurveBucket
		for launcher, minutes := range byLauncher {
			sort.Slice(minutes, func(i, j int) bool { return minutes[i] < minutes[j] })
			for from := 0; from < len(minutes); from += sdkCurveLookupChunk {
				part := minutes[from:min(from+sdkCurveLookupChunk, len(minutes))]
				var have []model.SDKCurveBucket
				if err := tx.Where("launcher_id = ? AND minute IN ?", launcher, part).Find(&have).Error; err != nil {
					return err
				}
				cur := make(map[int64]model.SDKCurveBucket, len(have))
				for _, h := range have {
					cur[h.Minute] = h
				}
				for _, m := range part {
					n := best[key{launcher, m}]
					if o, ok := cur[m]; ok && !sdkCurveWins(n, o) {
						continue
					}
					out = append(out, n)
				}
			}
		}
		if len(out) == 0 {
			return nil
		}
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(out, sdkCurveWriteChunk).Error; err != nil {
			return err
		}
		written = len(out)
		return nil
	})
	return written, err
}

// SDKCurveRows 读一个预设在 [fromMinute, toMinute] 之间的全部桶，按分钟升序。
func (s *Store) SDKCurveRows(ctx context.Context, launcherID string, fromMinute, toMinute int64) ([]model.SDKCurveBucket, error) {
	var rows []model.SDKCurveBucket
	err := s.db.WithContext(ctx).
		Where("launcher_id = ? AND minute >= ? AND minute <= ?", launcherID, fromMinute, toMinute).
		Order("minute asc").Find(&rows).Error
	return rows, err
}

// PruneSDKCurve 删掉早于 beforeMinute 的全部桶（所有预设），返回删掉的行数。
func (s *Store) PruneSDKCurve(ctx context.Context, beforeMinute int64) (int64, error) {
	res := s.db.WithContext(ctx).Where("minute < ?", beforeMinute).Delete(&model.SDKCurveBucket{})
	return res.RowsAffected, res.Error
}

// DeleteSDKCurve 删掉一个预设的全部桶，返回删掉的行数（预设已经删掉之后补删用；删预设本身走 DeleteTerminalLauncher 的同一事务）。
func (s *Store) DeleteSDKCurve(ctx context.Context, launcherID string) (int64, error) {
	res := s.db.WithContext(ctx).Where("launcher_id = ?", launcherID).Delete(&model.SDKCurveBucket{})
	return res.RowsAffected, res.Error
}

// PruneOrphanSDKCurve 删掉「预设已经不存在」的桶（兜底：删预设的事务之后，旧运行的监视还可能写进最后几个桶）。返回删掉的行数。
// 读不出预设列表时什么都不删。
func (s *Store) PruneOrphanSDKCurve(ctx context.Context) (int64, error) {
	list, err := s.ListTerminalLaunchers(ctx)
	if err != nil {
		return 0, err
	}
	alive := make(map[string]bool, len(list))
	for _, l := range list {
		alive[l.ID] = true
	}
	var ids []string
	if err := s.db.WithContext(ctx).Model(&model.SDKCurveBucket{}).Distinct().Pluck("launcher_id", &ids).Error; err != nil {
		return 0, err
	}
	var gone []string
	for _, id := range ids {
		if !alive[id] {
			gone = append(gone, id)
		}
	}
	if len(gone) == 0 {
		return 0, nil
	}
	res := s.db.WithContext(ctx).Where("launcher_id IN ?", gone).Delete(&model.SDKCurveBucket{})
	return res.RowsAffected, res.Error
}
