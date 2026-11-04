package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/embedding"
	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 可选语义检索（#266 第 2 步）的持久化：配置、密封的密钥、按天用量。
// 业务逻辑在 internal/embedding；这里只负责读写，实现 embedding.Persistence。

// EmbeddingConfigKey 是语义检索配置在 system_settings 表里的键，值是 JSON（见 embedding.Config，不含密钥）。
//
// 它独立于全局设置（GlobalSettingsKey）：全局设置会整体返回给浏览器。密钥不在这里，在 embed_credentials 表。
const EmbeddingConfigKey = "search_semantic_config"

// embeddingUsageKeepDays 是逐日用量的保留天数；写入新一天时顺手清理更早的。
const embeddingUsageKeepDays = 400

var _ embedding.Persistence = (*Store)(nil)

// DataDir 返回数据库所在目录的绝对路径；内存库返回空串。
func (s *Store) DataDir() string { return s.dataDir }

// SetDataDir 改写数据目录（测试给内存库指定一个临时目录用）。
func (s *Store) SetDataDir(dir string) { s.dataDir = dir }

// GetEmbeddingConfig 读取配置；从未保存过时返回默认值。已 Normalize。
func (s *Store) GetEmbeddingConfig(ctx context.Context) (embedding.Config, error) {
	var rec model.SystemSetting
	err := s.db.WithContext(ctx).Where("key = ?", EmbeddingConfigKey).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return embedding.DefaultConfig(), nil
		}
		return embedding.Config{}, err
	}
	return decodeEmbeddingConfig(rec.Value), nil
}

// UpdateEmbeddingConfig 在一个事务里「读—改—写」：mutate 拿到当前配置、返回新配置；
// 新配置经 Normalize 与 validate 之后才写入，校验不过原样返回 validate 的错误（不写库）。
func (s *Store) UpdateEmbeddingConfig(ctx context.Context, mutate func(embedding.Config) embedding.Config, validate func(embedding.Config) error) (embedding.Config, error) {
	var out embedding.Config
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		cur := embedding.DefaultConfig()
		var rec model.SystemSetting
		if err := tx.Where("key = ?", EmbeddingConfigKey).First(&rec).Error; err == nil {
			cur = decodeEmbeddingConfig(rec.Value)
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		next := mutate(cur).Normalize()
		if validate != nil {
			if err := validate(next); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if err := tx.Save(&model.SystemSetting{Key: EmbeddingConfigKey, Value: string(raw), UpdatedAt: time.Now()}).Error; err != nil {
			return err
		}
		out = next
		return nil
	})
	return out, err
}

// decodeEmbeddingConfig 在默认值之上解码：JSON 里缺的字段保持默认（将来加字段、旧数据照常读）；
// 损坏的值按「未配置」处理。
func decodeEmbeddingConfig(raw string) embedding.Config {
	c := embedding.DefaultConfig()
	if json.Unmarshal([]byte(raw), &c) != nil {
		return embedding.DefaultConfig()
	}
	return c.Normalize()
}

// GetEmbeddingCredential 读取密封的密钥；没有保存过返回 ok=false。
func (s *Store) GetEmbeddingCredential(ctx context.Context) (embedding.Credential, bool, error) {
	var rec model.EmbedCredential
	err := s.db.WithContext(ctx).Where("name = ?", embedding.CredentialName).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return embedding.Credential{}, false, nil
		}
		return embedding.Credential{}, false, err
	}
	return embedding.Credential{Name: rec.Name, Sealed: rec.Sealed, Last4: rec.Last4, BoundHost: rec.BoundHost, UpdatedAt: rec.UpdatedAt}, true, nil
}

// PutEmbeddingCredential 保存（或替换）密封的密钥。
func (s *Store) PutEmbeddingCredential(ctx context.Context, c embedding.Credential) error {
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Save(&model.EmbedCredential{
			Name: embedding.CredentialName, Sealed: c.Sealed, Last4: c.Last4, BoundHost: c.BoundHost, UpdatedAt: c.UpdatedAt,
		}).Error
	})
}

// DeleteEmbeddingCredential 删除已保存的密钥；本来就没有也不算错。
func (s *Store) DeleteEmbeddingCredential(ctx context.Context) error {
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Where("name = ?", embedding.CredentialName).Delete(&model.EmbedCredential{}).Error
	})
}

// ReserveEmbeddingTokens 原子地检查并预留今天的预算（见 embedding.Persistence）。
func (s *Store) ReserveEmbeddingTokens(ctx context.Context, day string, estimate, cap int64) (bool, error) {
	if estimate < 0 {
		estimate = 0
	}
	ok := false
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		var row model.EmbedUsage
		if err := tx.Where("day = ?", day).First(&row).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			row = model.EmbedUsage{Day: day}
		}
		if cap > 0 && row.Tokens+estimate > cap {
			return nil
		}
		row.Requests++
		row.Tokens += estimate
		row.UpdatedAt = time.Now()
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		if row.Requests == 1 { // 新的一天的第一笔：顺手清理过期的逐日记录
			cutoff := time.Now().AddDate(0, 0, -embeddingUsageKeepDays).Format("2006-01-02")
			if err := tx.Where("day < ?", cutoff).Delete(&model.EmbedUsage{}).Error; err != nil {
				return err
			}
		}
		ok = true
		return nil
	})
	return ok, err
}

// SettleEmbeddingTokens 用真实用量替换预留（见 embedding.Persistence）。
func (s *Store) SettleEmbeddingTokens(ctx context.Context, day string, estimate, actual int64, failed bool) error {
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		var row model.EmbedUsage
		if err := tx.Where("day = ?", day).First(&row).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			row = model.EmbedUsage{Day: day}
		}
		row.Tokens += actual - estimate
		if row.Tokens < 0 {
			row.Tokens = 0
		}
		if failed {
			row.Errors++
		}
		row.UpdatedAt = time.Now()
		return tx.Save(&row).Error
	})
}

// EmbeddingUsageDays 返回 [fromDay, toDay]（含，YYYY-MM-DD）内有记录的每一天，按日期升序。
func (s *Store) EmbeddingUsageDays(ctx context.Context, fromDay, toDay string) ([]embedding.UsageDay, error) {
	var rows []model.EmbedUsage
	if err := s.db.WithContext(ctx).Where("day >= ? AND day <= ?", fromDay, toDay).Order("day ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]embedding.UsageDay, 0, len(rows))
	for _, r := range rows {
		out = append(out, embedding.UsageDay{Day: r.Day, Requests: r.Requests, Tokens: r.Tokens, Errors: r.Errors})
	}
	return out, nil
}

// EmbeddingUsageTotals 返回保留期内的累计用量。
func (s *Store) EmbeddingUsageTotals(ctx context.Context) (embedding.UsageTotals, error) {
	var t struct {
		Requests int64
		Tokens   int64
		Errors   int64
	}
	err := s.db.WithContext(ctx).Model(&model.EmbedUsage{}).
		Select("COALESCE(SUM(requests),0) AS requests, COALESCE(SUM(tokens),0) AS tokens, COALESCE(SUM(errors),0) AS errors").
		Scan(&t).Error
	if err != nil {
		return embedding.UsageTotals{}, err
	}
	return embedding.UsageTotals{Requests: t.Requests, Tokens: t.Tokens, Errors: t.Errors}, nil
}
