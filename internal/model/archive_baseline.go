package model

import (
	"strings"
	"time"
)

// 归档基线的状态。
const (
	// ArchiveBaselinePending：基线摘要已经登记，但对应的包还没有完整写出（写到一半断了，这一行就会被丢弃）。
	// 它不能当作增量的起点——调用方手里没有与它对应的完整的包。
	ArchiveBaselinePending = "pending"
	// ArchiveBaselineReady：对应的包已经完整写出，可以做增量导出的起点。
	ArchiveBaselineReady = "ready"
)

// 归档基线的种类。
const (
	ArchiveBaselineFull        = "full"
	ArchiveBaselineIncremental = "incremental"
)

// ArchiveBaseline 是一次令牌导出的项目归档登记的「基线」（#272 阶段 2）：那一刻项目里每类可变记录的（键 → 摘要），
// 以及群消息的水位。它不含任何正文——只回答「这条记录自那以后变没变」，所以增量导出不需要在 Hub 上留一份完整的副本。
//
// 归属：（项目，令牌凭据）。一把令牌只能用自己在这个项目里登记的基线做增量的起点。
// 保留：每个（项目，令牌）最近 5 条可用的、最长 30 天（见 store 的 ArchiveBaselineKeep / ArchiveBaselineTTL）。
type ArchiveBaseline struct {
	// ID 是调用方可见的基线编号（bl-xxxxxxxxxxxx）：导出登记时就生成，写进包的 manifest.json 的 baseline.id。
	ID           string `gorm:"primaryKey;size:40" json:"id"`
	ProjectID    uint   `gorm:"not null;index:idx_archive_baseline_owner,priority:1" json:"project_id"`
	CredentialID uint   `gorm:"not null;index:idx_archive_baseline_owner,priority:2" json:"credential_id"`
	State        string `gorm:"size:12;not null;default:pending" json:"state"`
	// Kind 是登记它的包的种类（full | incremental）；ParentID 是增量包基于的基线。
	Kind     string `gorm:"size:16;not null" json:"kind"`
	ParentID string `gorm:"size:40" json:"parent_id,omitempty"`
	// ExportID 是登记它的那次导出（ex-…），方便把基线和 status 里的导出对上。
	ExportID string `gorm:"size:40" json:"export_id,omitempty"`
	// ManifestSHA256 是登记它的那个包里 manifest.json 的 SHA-256：增量包的 based_on 引用它，离线把包串成链。
	ManifestSHA256 string `gorm:"size:64;not null" json:"manifest_sha256"`
	// Include 是基线的范围（规整后的类别，逗号分隔；空 = 全部类别）。增量导出沿用它。
	Include string `gorm:"size:120" json:"include,omitempty"`
	// Records 是摘要里登记的记录条数（给 status 展示用）。
	Records int `gorm:"not null;default:0" json:"records"`
	// Digests 是压缩后的摘要（archive.Baseline.Encode 的输出）。列表接口不读它。
	Digests []byte `gorm:"type:blob;not null" json:"-"`
	// ExportedAt 是包里 manifest.json 的 exported_at；CreatedAt 是基线登记的时刻（保留期从它算起）。
	ExportedAt time.Time `json:"exported_at"`
	CreatedAt  time.Time `gorm:"index" json:"created_at"`
}

// IncludeList 把 Include 还原成类别列表（nil = 全部类别）。
func (b *ArchiveBaseline) IncludeList() []string {
	if b.Include == "" {
		return nil
	}
	return strings.Split(b.Include, ",")
}

// SetIncludeList 记下基线的范围。
func (b *ArchiveBaseline) SetIncludeList(list []string) {
	b.Include = strings.Join(list, ",")
}
