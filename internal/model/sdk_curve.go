package model

// SDKCurveBucket 是 SDK 预设资源曲线（#401）的一个分钟桶：垫片写的 system/rm_stats 行，按「预设 + 分钟」聚合后的结果。
//
// 主键是 (launcher_id, minute)：同一个预设的同一分钟只有一行。Hub 重启后运行监视会从头重放同一段运行输出，
// 重放出来的桶按主键覆盖已有的行，而且**样本多的一方为准**（见 store.UpsertSDKCurveBuckets）——所以重放不会重复计数，
// 重放时输出已经被主机丢掉一截（样本变少）也不会把已有的点冲掉。
//
// 数据只留最近 7 日（每小时清理一次），并随预设一起删除（删预设的同一个事务里删掉它的全部行）。
// 这张表是向后兼容的增量：旧版本不认识它、也不读它，回滚时它留在库里不影响任何东西。
type SDKCurveBucket struct {
	LauncherID string `gorm:"column:launcher_id;primaryKey;size:40" json:"launcher_id"`
	// Minute 是 Unix 分钟（秒 / 60，向下取整）。单独再建一个索引，清理超过 7 日的行时按它扫。
	Minute int64 `gorm:"column:minute;primaryKey;index" json:"minute"`
	// RunID 是这一分钟的数据来自哪次运行；曲线上的「运行边界」就是相邻两行 RunID 的变化。
	RunID string `gorm:"column:run_id;size:32;not null" json:"run_id"`
	// Samples 是这一分钟里读到的 rm_stats 行数。0 = 补齐的桶：这一分钟垫片没有写新行（资源变化没超过它的写入阈值），
	// Hub 按上一行补上——补齐的桶永远不会盖掉真实样本，真实样本一来就整桶换掉。
	Samples int `gorm:"column:samples;not null" json:"samples"`
	// RSSMaxMB / RSSSumMB：桥进程组常驻内存（MB）的最大值与各样本之和；平均 = Sum / Samples（补齐桶的 Sum 等于 Max，平均就是它）。
	RSSMaxMB int64 `gorm:"column:rss_max_mb;not null" json:"rss_max_mb"`
	RSSSumMB int64 `gorm:"column:rss_sum_mb;not null" json:"rss_sum_mb"`
	// ProcsMax 是进程数的最大值。
	ProcsMax int `gorm:"column:procs_max;not null" json:"procs_max"`
	// CPUSum / CPUMax：CPU 占用（一个核满载 = 100）各样本之和与最大值；补齐桶的 Sum 等于 Max。
	CPUSum float64 `gorm:"column:cpu_sum;not null" json:"cpu_sum"`
	CPUMax float64 `gorm:"column:cpu_max;not null" json:"cpu_max"`
}

// TableName 固定表名（不依赖 GORM 的复数规则）。
func (SDKCurveBucket) TableName() string { return "sdk_curve_buckets" }

// AvgRSSMB 是这个桶里内存的平均值（MB）。
func (b SDKCurveBucket) AvgRSSMB() float64 {
	if b.Samples <= 0 {
		return float64(b.RSSMaxMB)
	}
	return float64(b.RSSSumMB) / float64(b.Samples)
}

// AvgCPU 是这个桶里 CPU 占用的平均值。
func (b SDKCurveBucket) AvgCPU() float64 {
	if b.Samples <= 0 {
		return b.CPUMax
	}
	return b.CPUSum / float64(b.Samples)
}
