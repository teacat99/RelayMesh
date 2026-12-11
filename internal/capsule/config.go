// Package capsule 是「恢复胶囊主动提醒」（#348，用户追加 #15565）的纯逻辑：配置、判定、文案与提醒状态。
//
// 恢复胶囊（checkpoint）要智能体自己调 checkpoint_save 才会存；没有任何机制保证「及时存」，上下文一被压缩，最新的进展就没有落盘。
// 这里回答三个问题：
//   - 现在该不该提醒（Decide：同一份事实、同一个「现在」永远得到同一结果，没有隐藏的时钟与随机）；
//   - 提醒的话怎么说（Text：智能体看到的 capsule: 行、网页黄条与 ntfy 的正文）；
//   - 提醒过没有（Tracker：每个工作流的冷却与「稍后提醒」状态，只在内存里，由调用方负责落盘）。
//
// 本包只依赖标准库：配置类型要被通知偏好（internal/notify）嵌进同一个 JSON，事实由存储层现算，二者都不能被本包反过来依赖。
package capsule

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	// 内嵌时区库（约 450 KB，标准库自带、不新增依赖）：Hub 也以单个静态二进制在没有系统时区库的机器上运行（Windows、精简容器），
	// 不内嵌的话用户在设置里选的「Asia/Shanghai」会加载失败，被悄悄当成「未设置」用服务器本地时区。
	_ "time/tzdata"
)

// 取值范围（与设置页、接口校验同一份）。
const (
	IntervalDefaultMinutes = 120
	IntervalMinMinutes     = 15
	IntervalMaxMinutes     = 24 * 60

	TurnsDefault = 8
	TurnsMin     = 2
	TurnsMax     = 200

	CooldownDefaultMinutes = 30
	CooldownMinMinutes     = 5
	CooldownMaxMinutes     = 12 * 60

	// MaxFixedTimes 是定点时刻的个数上限；MaxOverrides 是「单个工作流覆盖」的条数上限（偏好存在一个 JSON 值里，不能无限长大）。
	MaxFixedTimes = 8
	MaxOverrides  = 200

	// SnoozeMaxMinutes 是「稍后提醒」一次最长能推多久（7 天）。
	SnoozeMaxMinutes = 7 * 24 * 60

	// EventSettle 是「事件」规则的沉淀时间：保存胶囊之后不满这么久发生的交付锚点变化 / 阶段切换，
	// 视为这份胶囊保存时的同一时刻（智能体常常先存胶囊、紧接着交付或切阶段），不算「保存之后又变了」；
	// 间隔达到这么久才算。固定值、不开放配置，网页只读它来写说明文字。
	EventSettle = 10 * time.Minute

	WindowDefaultFrom = "08:00"
	WindowDefaultTo   = "24:00"
)

// Range 是一个数值设置项的取值范围与出厂默认。
type Range struct {
	Min     int `json:"min"`
	Max     int `json:"max"`
	Default int `json:"default"`
}

// Limits 是设置页与接口校验共用的取值范围：接口原样给出，网页从这里读，不再抄一份（抄了就会在以后调整范围时悄悄漂移）。
type Limits struct {
	IntervalMinutes  Range `json:"interval_minutes"`
	Turns            Range `json:"turns"`
	CooldownMinutes  Range `json:"cooldown_minutes"`
	MaxFixedTimes    int   `json:"max_fixed_times"`
	MaxOverrides     int   `json:"max_overrides"`
	SnoozeMaxMinutes int   `json:"snooze_max_minutes"`
	// EventSettleMinutes 是「事件」规则的沉淀时间（见 EventSettle），只读。
	EventSettleMinutes int `json:"event_settle_minutes"`
}

// GetLimits 返回当前的取值范围。
func GetLimits() Limits {
	return Limits{
		IntervalMinutes:  Range{IntervalMinMinutes, IntervalMaxMinutes, IntervalDefaultMinutes},
		Turns:            Range{TurnsMin, TurnsMax, TurnsDefault},
		CooldownMinutes:  Range{CooldownMinMinutes, CooldownMaxMinutes, CooldownDefaultMinutes},
		MaxFixedTimes:    MaxFixedTimes,
		MaxOverrides:     MaxOverrides,
		SnoozeMaxMinutes: SnoozeMaxMinutes,

		EventSettleMinutes: int(EventSettle / time.Minute),
	}
}

// Settings 是全局默认配置。每一项都有显式的值：库里没存过时用 Defaults()；存过的 JSON 里缺的字段（旧版本写的、手改的）
// 也落在 Defaults() 上，所以以后新增字段不需要迁移。
type Settings struct {
	// Enabled 是总开关：关闭后不再给任何渠道提醒（设置页的实时清单仍然显示「已关闭」）。
	Enabled bool `json:"enabled"`

	// 触发规则（任一条满足即「到点」，各自独立开关）。
	IntervalOn      bool     `json:"interval_on"`      // 距上一次保存超过 IntervalMinutes 分钟
	IntervalMinutes int      `json:"interval_minutes"` // 15~1440
	TurnsOn         bool     `json:"turns_on"`         // 自上一次保存以来累计 Turns 轮
	Turns           int      `json:"turns"`            // 2~200
	FixedOn         bool     `json:"fixed_on"`         // 每天固定时刻之后，还没保存过新胶囊
	FixedTimes      []string `json:"fixed_times"`      // "HH:MM"，升序、去重、最多 MaxFixedTimes 个
	EventOn         bool     `json:"event_on"`         // 保存之后阶段又切换 / 交付锚点又变了（保存后 EventSettle 内发生的不算）

	// 时间安排。
	WindowOn        bool   `json:"window_on"`        // 只在生效时段内提醒
	WindowFrom      string `json:"window_from"`      // "HH:MM"
	WindowTo        string `json:"window_to"`        // "HH:MM"，"24:00" 表示当天结束；比 From 小表示跨午夜
	Weekdays        []int  `json:"weekdays"`         // 生效的星期（0 = 周日 … 6 = 周六）；空等于每天
	Timezone        string `json:"timezone"`         // IANA 时区名；空 = 服务器本地时区
	CooldownMinutes int    `json:"cooldown_minutes"` // 同一工作流同一渠道两次提醒之间至少隔这么久

	// 渠道。
	AgentOn bool `json:"agent_on"` // 回执 / inbox 里给智能体的 capsule: 行（默认开）
	UserOn  bool `json:"user_on"`  // 会话页顶部的黄色提示（默认关）
	NtfyOn  bool `json:"ntfy_on"`  // ntfy 推送（默认关；还要通知偏好的免打扰与会话静音放行）
}

// UnmarshalJSON 在 Defaults() 之上解码：JSON 里没写的字段保持出厂默认（旧版本写的、手改的、以后新增字段的都不需要迁移）。
func (s *Settings) UnmarshalJSON(b []byte) error {
	type plain Settings
	v := plain(Defaults())
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = Settings(v)
	return nil
}

// Merge 把一份局部 JSON 叠到 s 上并返回结果（s 不变）：只有 patch 里出现的字段被改，其余保持 s 的值。
// 「局部修改」是项目约定（PUT 只改请求体里出现的字段），而 UnmarshalJSON 会先落回出厂默认——直接解码 patch 会把没写的字段都重置掉，
// 所以先把 s 序列化成对象、用 patch 的键覆盖、再整体解码。未知的键一律拒绝（拼错的字段名不能被悄悄忽略）；类型不对同样报错。
// 只做「能不能解出来」的检查，范围与格式见 Validate。
func (s Settings) Merge(patch []byte) (Settings, error) {
	var p map[string]json.RawMessage
	if err := json.Unmarshal(patch, &p); err != nil || p == nil {
		return s, fmt.Errorf("恢复胶囊提醒配置应是一个 JSON 对象")
	}
	base, err := json.Marshal(s)
	if err != nil {
		return s, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(base, &m); err != nil {
		return s, err
	}
	for k, v := range p {
		if _, ok := m[k]; !ok {
			return s, fmt.Errorf("恢复胶囊提醒没有 %q 这个设置项", k)
		}
		m[k] = v
	}
	merged, err := json.Marshal(m)
	if err != nil {
		return s, err
	}
	var out Settings
	if err := json.Unmarshal(merged, &out); err != nil {
		return s, fmt.Errorf("恢复胶囊提醒配置的字段类型不对：%v", err)
	}
	return out, nil
}

// locCache 缓存按名字加载过的时区：每次判定都要用，而 time.LoadLocation 每次都会解析一遍时区库。
// 只缓存加载成功的名字（IANA 时区名是有限集合），用户随便输的无效名字不会撑大它。
var locCache sync.Map

func loadLocation(name string) (*time.Location, error) {
	if v, ok := locCache.Load(name); ok {
		return v.(*time.Location), nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, err
	}
	locCache.Store(name, loc)
	return loc, nil
}

// Defaults 是出厂默认：智能体侧开、你侧关；间隔 120 分钟 + 轮次 8 + 事件三条规则开，定点关；全天候、每天、冷却 30 分钟。
func Defaults() Settings {
	return Settings{
		Enabled:         true,
		IntervalOn:      true,
		IntervalMinutes: IntervalDefaultMinutes,
		TurnsOn:         true,
		Turns:           TurnsDefault,
		FixedOn:         false,
		FixedTimes:      []string{},
		EventOn:         true,
		WindowOn:        false,
		WindowFrom:      WindowDefaultFrom,
		WindowTo:        WindowDefaultTo,
		Weekdays:        []int{0, 1, 2, 3, 4, 5, 6},
		Timezone:        "",
		CooldownMinutes: CooldownDefaultMinutes,
		AgentOn:         true,
		UserOn:          false,
		NtfyOn:          false,
	}
}

// Override 是单个工作流对全局默认的覆盖：只有出现的字段才覆盖，其余跟着全局走（全局以后调整，没覆盖的工作流跟着变）。
// 只开放最常用的几项；时间安排（时段 / 星期 / 冷却 / 定点）与事件规则一律用全局的。
type Override struct {
	Enabled *bool `json:"enabled,omitempty"`
	// IntervalMinutes / Turns 出现就表示「这个工作流按这个数值启用该规则」（即使全局把这条规则关了）。
	IntervalMinutes *int  `json:"interval_minutes,omitempty"`
	Turns           *int  `json:"turns,omitempty"`
	AgentOn         *bool `json:"agent_on,omitempty"`
	UserOn          *bool `json:"user_on,omitempty"`
	NtfyOn          *bool `json:"ntfy_on,omitempty"`
}

// IsZero 报告覆盖是否一项都没有设置（这样的条目不必占位置）。
func (o Override) IsZero() bool {
	return o.Enabled == nil && o.IntervalMinutes == nil && o.Turns == nil && o.AgentOn == nil && o.UserOn == nil && o.NtfyOn == nil
}

// Effective 返回把覆盖叠到全局默认上之后，这个工作流实际生效的配置。覆盖为 nil 时就是全局本身。
func (s Settings) Effective(o *Override) Settings {
	out := s
	// slices.Clone 保持「空切片 / nil」的原样：Defaults() 里的定点时刻是空切片，copy 之后若变成 nil，序列化出来就成了 null，网页拿到的就不是数组。
	out.FixedTimes = slices.Clone(s.FixedTimes)
	out.Weekdays = slices.Clone(s.Weekdays)
	if o == nil {
		return out
	}
	if o.Enabled != nil {
		out.Enabled = *o.Enabled
	}
	if o.IntervalMinutes != nil {
		out.IntervalOn = true
		out.IntervalMinutes = *o.IntervalMinutes
	}
	if o.Turns != nil {
		out.TurnsOn = true
		out.Turns = *o.Turns
	}
	if o.AgentOn != nil {
		out.AgentOn = *o.AgentOn
	}
	if o.UserOn != nil {
		out.UserOn = *o.UserOn
	}
	if o.NtfyOn != nil {
		out.NtfyOn = *o.NtfyOn
	}
	return out
}

func clampInt(v, lo, hi, def int) int {
	switch {
	case v == 0:
		return def
	case v < lo:
		return lo
	case v > hi:
		return hi
	}
	return v
}

// ParseClock 解析 "HH:MM"（00:00~23:59）为当天的第几分钟；allow24 为真时也接受 "24:00"（= 1440，只用于生效时段的结束）。
func ParseClock(s string, allow24 bool) (int, bool) {
	s = strings.TrimSpace(s)
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	h, err1 := strconv.Atoi(s[:2])
	m, err2 := strconv.Atoi(s[3:])
	if err1 != nil || err2 != nil || m < 0 || m > 59 || h < 0 {
		return 0, false
	}
	if h == 24 && m == 0 && allow24 {
		return 24 * 60, true
	}
	if h > 23 {
		return 0, false
	}
	return h*60 + m, true
}

// FormatClock 把当天的第几分钟写成 "HH:MM"（1440 写成 "24:00"）。
func FormatClock(min int) string {
	return fmt.Sprintf("%02d:%02d", min/60, min%60)
}

// Normalize 返回规整后的副本（不改动接收者）：数值收进范围、没设置（0）按默认、非法的时刻与星期丢掉、
// 定点时刻去重升序并截到上限、未知时区清空。这是「读库时的容错」；接口层的严格校验见 Validate。
func (s Settings) Normalize() Settings {
	out := s
	out.IntervalMinutes = clampInt(s.IntervalMinutes, IntervalMinMinutes, IntervalMaxMinutes, IntervalDefaultMinutes)
	out.Turns = clampInt(s.Turns, TurnsMin, TurnsMax, TurnsDefault)
	out.CooldownMinutes = clampInt(s.CooldownMinutes, CooldownMinMinutes, CooldownMaxMinutes, CooldownDefaultMinutes)

	seen := map[int]bool{}
	var times []int
	for _, t := range s.FixedTimes {
		if m, ok := ParseClock(t, false); ok && !seen[m] {
			seen[m] = true
			times = append(times, m)
		}
	}
	sort.Ints(times)
	if len(times) > MaxFixedTimes {
		times = times[:MaxFixedTimes]
	}
	out.FixedTimes = make([]string, 0, len(times))
	for _, m := range times {
		out.FixedTimes = append(out.FixedTimes, FormatClock(m))
	}

	from, okFrom := ParseClock(s.WindowFrom, false)
	to, okTo := ParseClock(s.WindowTo, true)
	if !okFrom || !okTo || from == to {
		out.WindowFrom, out.WindowTo = WindowDefaultFrom, WindowDefaultTo
	} else {
		out.WindowFrom, out.WindowTo = FormatClock(from), FormatClock(to)
	}

	days := map[int]bool{}
	for _, d := range s.Weekdays {
		if d >= 0 && d <= 6 {
			days[d] = true
		}
	}
	out.Weekdays = out.Weekdays[:0:0]
	for d := 0; d <= 6; d++ {
		if days[d] {
			out.Weekdays = append(out.Weekdays, d)
		}
	}
	if len(out.Weekdays) == 0 {
		out.Weekdays = []int{0, 1, 2, 3, 4, 5, 6}
	}

	out.Timezone = strings.TrimSpace(s.Timezone)
	if out.Timezone != "" {
		if _, err := loadLocation(out.Timezone); err != nil {
			out.Timezone = ""
		}
	}
	return out
}

// Validate 严格检查用户提交的配置（保存前调用）：越界一律拒绝，不悄悄收到边界上——用户点的是 5 分钟，保存下来却是 15 分钟，
// 会让人以为设置没生效。0 表示「恢复默认」，视为合法。
func (s Settings) Validate() error {
	if s.IntervalMinutes != 0 && (s.IntervalMinutes < IntervalMinMinutes || s.IntervalMinutes > IntervalMaxMinutes) {
		return fmt.Errorf("提醒间隔应在 %d~%d 分钟之间（0 表示恢复默认 %d 分钟）", IntervalMinMinutes, IntervalMaxMinutes, IntervalDefaultMinutes)
	}
	if s.Turns != 0 && (s.Turns < TurnsMin || s.Turns > TurnsMax) {
		return fmt.Errorf("提醒轮次应在 %d~%d 之间（0 表示恢复默认 %d）", TurnsMin, TurnsMax, TurnsDefault)
	}
	if s.CooldownMinutes != 0 && (s.CooldownMinutes < CooldownMinMinutes || s.CooldownMinutes > CooldownMaxMinutes) {
		return fmt.Errorf("冷却时间应在 %d~%d 分钟之间（0 表示恢复默认 %d 分钟）", CooldownMinMinutes, CooldownMaxMinutes, CooldownDefaultMinutes)
	}
	if len(s.FixedTimes) > MaxFixedTimes {
		return fmt.Errorf("定点时刻最多 %d 个", MaxFixedTimes)
	}
	seen := map[int]bool{}
	for _, t := range s.FixedTimes {
		m, ok := ParseClock(t, false)
		if !ok {
			return fmt.Errorf("定点时刻 %q 的格式应为 HH:MM（00:00~23:59）", t)
		}
		if seen[m] {
			return fmt.Errorf("定点时刻 %s 重复了", t)
		}
		seen[m] = true
	}
	if s.WindowFrom != "" || s.WindowTo != "" {
		from, okFrom := ParseClock(s.WindowFrom, false)
		to, okTo := ParseClock(s.WindowTo, true)
		if !okFrom || !okTo {
			return fmt.Errorf("生效时段应写成 HH:MM（起点 00:00~23:59，终点可写 24:00）")
		}
		if from == to {
			return fmt.Errorf("生效时段的起点与终点不能相同")
		}
	}
	dayseen := map[int]bool{}
	for _, d := range s.Weekdays {
		if d < 0 || d > 6 {
			return fmt.Errorf("星期应在 0（周日）~6（周六）之间，收到 %d", d)
		}
		if dayseen[d] {
			return fmt.Errorf("星期 %d 重复了", d)
		}
		dayseen[d] = true
	}
	if tz := strings.TrimSpace(s.Timezone); tz != "" {
		if _, err := loadLocation(tz); err != nil {
			return fmt.Errorf("时区 %q 无效（应为 IANA 名称，如 Asia/Shanghai）", tz)
		}
	}
	return nil
}

// Validate 检查单个工作流覆盖里出现的数值（出现了就必须在范围内；0 不是合法的覆盖值）。
func (o Override) Validate() error {
	if o.IntervalMinutes != nil && (*o.IntervalMinutes < IntervalMinMinutes || *o.IntervalMinutes > IntervalMaxMinutes) {
		return fmt.Errorf("覆盖的提醒间隔应在 %d~%d 分钟之间", IntervalMinMinutes, IntervalMaxMinutes)
	}
	if o.Turns != nil && (*o.Turns < TurnsMin || *o.Turns > TurnsMax) {
		return fmt.Errorf("覆盖的提醒轮次应在 %d~%d 之间", TurnsMin, TurnsMax)
	}
	return nil
}

// Normalize 把覆盖里越界的数值收进范围；整条覆盖为空时调用方应丢掉它（IsZero）。
func (o Override) Normalize() Override {
	out := Override{}
	if o.Enabled != nil {
		v := *o.Enabled
		out.Enabled = &v
	}
	if o.IntervalMinutes != nil {
		v := clampInt(*o.IntervalMinutes, IntervalMinMinutes, IntervalMaxMinutes, IntervalDefaultMinutes)
		out.IntervalMinutes = &v
	}
	if o.Turns != nil {
		v := clampInt(*o.Turns, TurnsMin, TurnsMax, TurnsDefault)
		out.Turns = &v
	}
	if o.AgentOn != nil {
		v := *o.AgentOn
		out.AgentOn = &v
	}
	if o.UserOn != nil {
		v := *o.UserOn
		out.UserOn = &v
	}
	if o.NtfyOn != nil {
		v := *o.NtfyOn
		out.NtfyOn = &v
	}
	return out
}

// Location 返回配置的时区；没配置或加载失败时用服务器本地时区。
func (s Settings) Location() *time.Location {
	if tz := strings.TrimSpace(s.Timezone); tz != "" {
		if loc, err := loadLocation(tz); err == nil {
			return loc
		}
	}
	return time.Local
}
