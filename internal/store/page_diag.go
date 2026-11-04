package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 网页诊断上报（#290）的存取。语义见 model.PageDiagReport：旧的随新增自动清掉。
//
// 上报分两类，各留各的条数，谁也挤不掉谁：
//   - 页面自己交来的（crash-suspect / manual / record）：登录的人才能写，最多留 PageDiagKeep 条；
//   - 浏览器自报的崩溃（browser-crash）：匿名只写入口收下的，最多留 BrowserCrashKeep 条。
//     它是没有登录也能写的那一类，所以单独计数——别人（或页面里一个坏掉的循环）刷满它，不能把用户自己手动上报的证据挤掉。

const (
	// PageDiagKeep 是库里最多留多少条页面自己交来的诊断上报。
	PageDiagKeep = 50
	// BrowserCrashKeep 是库里最多留多少条浏览器自报的崩溃。
	BrowserCrashKeep = 200
	// PageDiagKindBrowserCrash 是浏览器自报崩溃的 kind。
	PageDiagKindBrowserCrash = "browser-crash"

	// diagBrowserReportsKey 是「接收浏览器自报崩溃」开关在系统设置表里的键。
	diagBrowserReportsKey = "diag.browser_reports"
)

// PageDiagKeepFor 返回某个 kind 所在那一类的保留条数。
func PageDiagKeepFor(kind string) int {
	if kind == PageDiagKindBrowserCrash {
		return BrowserCrashKeep
	}
	return PageDiagKeep
}

// classScope 给查询套上「同一类」的条件：browser-crash 只和 browser-crash 比，其余的一起比。
func classScope(db *gorm.DB, kind string) *gorm.DB {
	if kind == PageDiagKindBrowserCrash {
		return db.Where("kind = ?", PageDiagKindBrowserCrash)
	}
	return db.Where("kind <> ?", PageDiagKindBrowserCrash)
}

// AddPageDiagReport 新增一条上报，并在同一个事务里把「同一类」里超出 keep 条的旧记录清掉（keep ≤ 0 按这一类的默认条数）。
// 返回的 r 带上自增编号与创建时间。
func (s *Store) AddPageDiagReport(ctx context.Context, r *model.PageDiagReport, keep int) error {
	if r == nil {
		return fmt.Errorf("诊断上报为空")
	}
	r.Kind = strings.TrimSpace(r.Kind)
	if r.Kind == "" {
		return fmt.Errorf("诊断上报缺少 kind")
	}
	if strings.TrimSpace(r.Payload) == "" {
		return fmt.Errorf("诊断上报缺少内容")
	}
	if keep <= 0 {
		keep = PageDiagKeepFor(r.Kind)
	}
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Create(r).Error; err != nil {
			return err
		}
		// 编号自增、只增不减：「同一类里最新 keep 个编号之外的」就是该清的旧记录
		var newest []uint
		if err := classScope(tx.Model(&model.PageDiagReport{}), r.Kind).Order("id DESC").Limit(keep).Pluck("id", &newest).Error; err != nil {
			return err
		}
		if len(newest) < keep {
			return nil
		}
		return classScope(tx, r.Kind).Where("id NOT IN ?", newest).Delete(&model.PageDiagReport{}).Error
	})
}

// ListPageDiagReports 按时间倒序（最新在前）列出上报，kind 为空 = 两类都要（页面自己交来的与浏览器自报的混在一起按时间排）。
// kind 不为空时只列这一种；limit ≤ 0 或超过所在那一类的保留条数时按那一类的保留条数（kind 为空按两类之和的上限）。
func (s *Store) ListPageDiagReports(ctx context.Context, kind string, limit int) ([]model.PageDiagReport, error) {
	kind = strings.TrimSpace(kind)
	maxLimit := PageDiagKeep + BrowserCrashKeep
	if kind != "" {
		maxLimit = PageDiagKeepFor(kind)
	}
	if limit <= 0 || limit > maxLimit {
		limit = maxLimit
	}
	q := s.db.WithContext(ctx).Order("id DESC").Limit(limit)
	if kind != "" {
		q = q.Where("kind = ?", kind)
	}
	var out []model.PageDiagReport
	if err := q.Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// PageDiagStats 是两类上报当前的条数与最近一条的时间（给诊断面板看「收到过没有」用）。
type PageDiagStats struct {
	PageCount        int64      `json:"page_count"`
	PageLastAt       *time.Time `json:"page_last_at,omitempty"`
	BrowserCount     int64      `json:"browser_count"`
	BrowserLastAt    *time.Time `json:"browser_last_at,omitempty"`
	BrowserKeep      int        `json:"browser_keep"`
	PageKeep         int        `json:"page_keep"`
	BrowserReportsOn bool       `json:"browser_reports_on"`
}

// PageDiagStats 统计两类上报；BrowserReportsOn 是「接收浏览器自报崩溃」开关当前的值。
func (s *Store) PageDiagStats(ctx context.Context) (PageDiagStats, error) {
	out := PageDiagStats{PageKeep: PageDiagKeep, BrowserKeep: BrowserCrashKeep}
	fill := func(kind string, count *int64, last **time.Time) error {
		q := classScope(s.db.WithContext(ctx).Model(&model.PageDiagReport{}), kind)
		if err := q.Count(count).Error; err != nil {
			return err
		}
		if *count == 0 {
			return nil
		}
		var newest model.PageDiagReport
		if err := classScope(s.db.WithContext(ctx), kind).Order("id DESC").Select("created_at").Take(&newest).Error; err != nil {
			return err
		}
		t := newest.CreatedAt
		*last = &t
		return nil
	}
	// kind 传空 = 「页面自己交来的」那一类（classScope 把所有不是 browser-crash 的算在一起）
	if err := fill("", &out.PageCount, &out.PageLastAt); err != nil {
		return out, err
	}
	if err := fill(PageDiagKindBrowserCrash, &out.BrowserCount, &out.BrowserLastAt); err != nil {
		return out, err
	}
	on, err := s.DiagBrowserReportsEnabled(ctx)
	if err != nil {
		return out, err
	}
	out.BrowserReportsOn = on
	return out, nil
}

// DiagBrowserReportsEnabled 读「接收浏览器自报崩溃」开关；没设过（或值认不出）时默认开：
// 它只是让首页响应多带两个响应头、并收下匿名的崩溃通知，不外发任何东西，也不改变页面行为。
func (s *Store) DiagBrowserReportsEnabled(ctx context.Context) (bool, error) {
	var row model.SystemSetting
	err := s.db.WithContext(ctx).Where("key = ?", diagBrowserReportsKey).Take(&row).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return true, nil
		}
		return true, err
	}
	return parseSettingBool(row.Value, true), nil
}

// SetDiagBrowserReportsEnabled 写「接收浏览器自报崩溃」开关。
func (s *Store) SetDiagBrowserReportsEnabled(ctx context.Context, on bool) error {
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&model.SystemSetting{Key: diagBrowserReportsKey, Value: boolSetting(on)}).Error
}
