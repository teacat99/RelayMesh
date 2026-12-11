package front

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// 升级前置门的动态配置：由 Hub 把「设置」里的等待时长写进一个小文件，前置门每隔几秒看一眼。
// 之所以走文件而不是让前置门去问 Hub：前置门最要紧的时刻恰恰是 Hub 不在的时候，文件是 Hub 不在时仍然读得到的那份。
const (
	// DefaultHoldSeconds 是没设过（或配置文件缺失 / 损坏）时，请求最多被按住的秒数。
	DefaultHoldSeconds = 30
	// MaxHoldSeconds 是设置允许的上限：再长，调用方自己的超时多半已经先到了，按住只会堆积连接。
	MaxHoldSeconds = 120
)

// Config 是配置文件的内容。字段只增不改，读取方对未知字段一律忽略。
type Config struct {
	// HoldSeconds：升级期间请求最多被按住多少秒再回「升级中」回执；0 = 不按住，立刻回执。
	HoldSeconds int `json:"hold_seconds"`
	// UpdatedAt 只给人看（排查时知道这份是哪一刻写的），前置门不读它。
	UpdatedAt string `json:"updated_at,omitempty"`
}

// NormalizeHold 把设置里的值收敛到合法范围：负数视为「没设过」取默认值，超过上限取上限。
func NormalizeHold(sec int) int {
	if sec < 0 {
		return DefaultHoldSeconds
	}
	if sec > MaxHoldSeconds {
		return MaxHoldSeconds
	}
	return sec
}

// WriteConfig 原子写配置文件：先写同目录的临时文件并落盘，再 rename 覆盖，读取方不会读到写了一半的内容。
// 前置门容器要以「目录」而不是「单个文件」的方式挂载，否则 rename 换了 inode 之后它看到的还是旧文件。
func WriteConfig(path string, c Config) error {
	if path == "" {
		return fmt.Errorf("front: 配置文件路径为空")
	}
	c.HoldSeconds = NormalizeHold(c.HoldSeconds)
	if c.UpdatedAt == "" {
		c.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".front-config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	// 前置门可能以另一个用户 / 只读挂载读取：文件必须对所有人可读。
	if err := os.Chmod(tmpName, 0o644); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// ReadConfig 读配置文件；返回的 HoldSeconds 已按 NormalizeHold 收敛，文件里没写 hold_seconds 视为没设过（取默认值）。
// 文件不存在返回 os.ErrNotExist 包装的错误（调用方用 errors.Is 判断），内容不是合法 JSON 返回解析错误。
func ReadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var raw struct {
		HoldSeconds *int   `json:"hold_seconds"`
		UpdatedAt   string `json:"updated_at"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return Config{}, fmt.Errorf("front: 配置文件不是合法 JSON: %w", err)
	}
	c := Config{HoldSeconds: DefaultHoldSeconds, UpdatedAt: raw.UpdatedAt}
	if raw.HoldSeconds != nil {
		c.HoldSeconds = NormalizeHold(*raw.HoldSeconds)
	}
	return c, nil
}
