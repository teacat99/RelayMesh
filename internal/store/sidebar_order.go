package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 侧栏会话的手动顺序（#318，D-470；用户 #5342）。
//
// 顺序是一张有序的键表，存在 system_settings 表的一个键里（与通知偏好同一做法：只新增键、不改表结构，旧版本二进制不认识
// 这个键会直接忽略它，回滚安全）。键的写法由前端定：`feedback:<workflow_id 或 session_id>` / `task:<task_id>`；
// 服务端只保证形状（前缀、长度、不重复、总数上限），不去核对条目是否存在——已归档、已进回收站的会话的键要原地保留，
// 取消归档 / 恢复时才回得到原来的位置。
//
// 并发：值里带 version，写入必须带 base_version 且与当前一致（乐观并发）；不一致返回 ErrSidebarOrderConflict 并给出当前的顺序，
// 由前端在最新的表上重放自己还没保存的移动。base_version=0 的写入只可能成功一次（两台设备同时第一次升级时，晚到的采用先到的）。

// SidebarOrderKey 是侧栏手动顺序在 system_settings 表里的键，值是 JSON（见 SidebarOrder）。
const SidebarOrderKey = "ui.sidebar_order"

// SidebarOrderMaxKeys 是键表的键数上限（与前端 SIDEBAR_ORDER_MAX_KEYS 一致）。
const SidebarOrderMaxKeys = 5000

// sidebarOrderMaxKeyBytes 是单个键的字节数上限。
const sidebarOrderMaxKeyBytes = 200

// sidebarOrderPrefixes 是允许的键前缀：会话条目与任务条目。
var sidebarOrderPrefixes = []string{"feedback:", "task:"}

// ErrSidebarOrderConflict 表示 base_version 与库里当前的版本不一致（别的设备已经写过了）。
var ErrSidebarOrderConflict = errors.New("侧栏顺序版本冲突")

// ErrInvalidSidebarOrder 表示提交的键表形状不对（前缀、长度、重复、总数）。校验类错误，调用方应当回 400。
var ErrInvalidSidebarOrder = errors.New("侧栏顺序不合法")

// SidebarOrder 是侧栏的手动顺序。从未写过时 Version 为 0、Keys 为空切片（不是 nil，JSON 里是 []）。
type SidebarOrder struct {
	Version   int64      `json:"version"`
	Keys      []string   `json:"keys"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// ValidateSidebarOrderKeys 检查一张键表的形状：不超过上限、每个键以允许的前缀开头且前缀之后非空、不超长、是合法 UTF-8、
// 没有控制字符、没有重复。返回的错误都包装了 ErrInvalidSidebarOrder。
func ValidateSidebarOrderKeys(keys []string) error {
	if len(keys) > SidebarOrderMaxKeys {
		return fmt.Errorf("%w：键数 %d 超过上限 %d", ErrInvalidSidebarOrder, len(keys), SidebarOrderMaxKeys)
	}
	seen := make(map[string]struct{}, len(keys))
	for i, k := range keys {
		if err := validSidebarOrderKey(k); err != nil {
			return fmt.Errorf("%w：第 %d 个键%s", ErrInvalidSidebarOrder, i+1, err)
		}
		if _, dup := seen[k]; dup {
			return fmt.Errorf("%w：第 %d 个键重复", ErrInvalidSidebarOrder, i+1)
		}
		seen[k] = struct{}{}
	}
	return nil
}

// validSidebarOrderKey 返回空错误表示合法；错误文字直接接在「第 N 个键」后面。
func validSidebarOrderKey(k string) error {
	if len(k) > sidebarOrderMaxKeyBytes {
		return fmt.Errorf("超过 %d 字节", sidebarOrderMaxKeyBytes)
	}
	if !utf8.ValidString(k) {
		return errors.New("不是合法的 UTF-8")
	}
	for _, r := range k {
		if r < 0x20 || r == 0x7f {
			return errors.New("含有控制字符")
		}
	}
	for _, p := range sidebarOrderPrefixes {
		if strings.HasPrefix(k, p) {
			if len(k) == len(p) {
				return errors.New("前缀之后是空的")
			}
			return nil
		}
	}
	return errors.New("前缀只能是 feedback: 或 task:")
}

// GetSidebarOrder 读取侧栏的手动顺序；从未写过、或存下来的值已损坏时返回「版本 0、没有键」。
// 损坏的值按「没有」处理：宁可让前端重新按旧规则做一次快照，也不拿一张坏表去排列表。
func (s *Store) GetSidebarOrder(ctx context.Context) (SidebarOrder, error) {
	var rec model.SystemSetting
	err := s.db.WithContext(ctx).Where("key = ?", SidebarOrderKey).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return emptySidebarOrder(), nil
		}
		return SidebarOrder{}, err
	}
	return decodeSidebarOrder(rec.Value), nil
}

// ReplaceSidebarOrder 在一个事务里整表替换侧栏顺序：baseVersion 必须等于当前版本，新版本是当前版本 + 1。
// 键表形状不对返回包装了 ErrInvalidSidebarOrder 的错误（库里保持原样）；版本不一致返回 ErrSidebarOrderConflict，
// 同时把库里当前的顺序一并返回，方便调用方原样交给前端重放。
func (s *Store) ReplaceSidebarOrder(ctx context.Context, baseVersion int64, keys []string) (SidebarOrder, error) {
	if err := ValidateSidebarOrderKeys(keys); err != nil {
		return SidebarOrder{}, err
	}
	var out SidebarOrder
	err := s.WithTx(ctx, func(tx *gorm.DB) error {
		cur := emptySidebarOrder()
		var rec model.SystemSetting
		if err := tx.Where("key = ?", SidebarOrderKey).First(&rec).Error; err == nil {
			cur = decodeSidebarOrder(rec.Value)
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if cur.Version != baseVersion {
			out = cur
			return ErrSidebarOrderConflict
		}
		now := time.Now()
		next := SidebarOrder{Version: cur.Version + 1, Keys: append([]string{}, keys...), UpdatedAt: &now}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if err := tx.Save(&model.SystemSetting{Key: SidebarOrderKey, Value: string(raw), UpdatedAt: now}).Error; err != nil {
			return err
		}
		out = next
		return nil
	})
	return out, err
}

func emptySidebarOrder() SidebarOrder {
	return SidebarOrder{Keys: []string{}}
}

// decodeSidebarOrder 容忍损坏的值：解析失败、版本为负、键表形状不对，一律当作「没有」。
func decodeSidebarOrder(raw string) SidebarOrder {
	var o SidebarOrder
	if json.Unmarshal([]byte(raw), &o) != nil || o.Version < 0 {
		return emptySidebarOrder()
	}
	if o.Keys == nil {
		o.Keys = []string{}
	}
	if ValidateSidebarOrderKeys(o.Keys) != nil {
		return emptySidebarOrder()
	}
	return o
}
