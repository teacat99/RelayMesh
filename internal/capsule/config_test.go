package capsule

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func ip(v int) *int   { return &v }
func bp(v bool) *bool { return &v }

func TestDefaultsArePinned(t *testing.T) {
	d := Defaults()
	// 这些是产品决定（方案卡 Q258）：改任何一个都要先改方案。
	if !d.Enabled || !d.IntervalOn || d.IntervalMinutes != 120 || !d.TurnsOn || d.Turns != 8 || d.FixedOn || !d.EventOn {
		t.Fatalf("触发规则默认值不对：%+v", d)
	}
	if len(d.FixedTimes) != 0 || d.WindowOn || d.WindowFrom != "08:00" || d.WindowTo != "24:00" || d.CooldownMinutes != 30 || d.Timezone != "" {
		t.Fatalf("时间安排默认值不对：%+v", d)
	}
	if !reflect.DeepEqual(d.Weekdays, []int{0, 1, 2, 3, 4, 5, 6}) {
		t.Fatalf("默认应每天生效：%v", d.Weekdays)
	}
	if !d.AgentOn || d.UserOn || d.NtfyOn {
		t.Fatalf("渠道默认应是「智能体侧开、你侧关、ntfy 关」：%+v", d)
	}
	if IntervalMinMinutes != 15 || IntervalMaxMinutes != 1440 || TurnsMin != 2 || TurnsMax != 200 ||
		CooldownMinMinutes != 5 || CooldownMaxMinutes != 720 || MaxFixedTimes != 8 || MaxOverrides != 200 || SnoozeMaxMinutes != 10080 {
		t.Fatal("取值范围常量被改动")
	}
	// 出厂默认本身必须是合法的、规整后不变。
	if err := d.Validate(); err != nil {
		t.Fatalf("出厂默认不合法：%v", err)
	}
	if n := d.Normalize(); !reflect.DeepEqual(n, d) {
		t.Fatalf("出厂默认规整后变了：%+v vs %+v", n, d)
	}
}

func TestParseClock(t *testing.T) {
	cases := []struct {
		in      string
		allow24 bool
		want    int
		ok      bool
	}{
		{"00:00", false, 0, true},
		{"09:05", false, 545, true},
		{"23:59", false, 1439, true},
		{"24:00", true, 1440, true},
		{"24:00", false, 0, false},
		{"24:01", true, 0, false},
		{"25:00", true, 0, false},
		{"12:60", false, 0, false},
		{"9:05", false, 0, false},
		{"09-05", false, 0, false},
		{"", false, 0, false},
		{" 10:30 ", false, 630, true},
		{"ab:cd", false, 0, false},
		{"-1:30", false, 0, false},
	}
	for _, c := range cases {
		got, ok := ParseClock(c.in, c.allow24)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("ParseClock(%q,%v) = %d,%v 想要 %d,%v", c.in, c.allow24, got, ok, c.want, c.ok)
		}
	}
	if FormatClock(0) != "00:00" || FormatClock(545) != "09:05" || FormatClock(1440) != "24:00" {
		t.Fatal("FormatClock 不对")
	}
}

func TestNormalize(t *testing.T) {
	t.Run("数值收进范围，0 按默认", func(t *testing.T) {
		n := Settings{IntervalMinutes: 5, Turns: 1, CooldownMinutes: 99999}.Normalize()
		if n.IntervalMinutes != 15 || n.Turns != 2 || n.CooldownMinutes != 720 {
			t.Fatalf("下界 / 上界没收：%+v", n)
		}
		n = Settings{IntervalMinutes: 99999, Turns: 9999}.Normalize()
		if n.IntervalMinutes != 1440 || n.Turns != 200 {
			t.Fatalf("上界没收：%+v", n)
		}
		n = Settings{}.Normalize()
		if n.IntervalMinutes != 120 || n.Turns != 8 || n.CooldownMinutes != 30 {
			t.Fatalf("0 应按默认：%+v", n)
		}
		n = Settings{IntervalMinutes: -3, Turns: -3, CooldownMinutes: -3}.Normalize()
		if n.IntervalMinutes != 15 || n.Turns != 2 || n.CooldownMinutes != 5 {
			t.Fatalf("负数应收到下界：%+v", n)
		}
	})
	t.Run("定点时刻：丢非法、去重、升序、截到上限", func(t *testing.T) {
		n := Settings{FixedTimes: []string{"21:00", "bad", "10:00", "10:00", "24:00", "15:00", " 09:30 "}}.Normalize()
		if !reflect.DeepEqual(n.FixedTimes, []string{"09:30", "10:00", "15:00", "21:00"}) {
			t.Fatalf("定点时刻：%v", n.FixedTimes)
		}
		var many []string
		for h := 0; h < 12; h++ {
			many = append(many, FormatClock(h*60+7))
		}
		n = Settings{FixedTimes: many}.Normalize()
		if len(n.FixedTimes) != MaxFixedTimes || n.FixedTimes[0] != "00:07" || n.FixedTimes[MaxFixedTimes-1] != "07:07" {
			t.Fatalf("应保留最早的 %d 个：%v", MaxFixedTimes, n.FixedTimes)
		}
		if n := (Settings{}).Normalize(); n.FixedTimes == nil || len(n.FixedTimes) != 0 {
			t.Fatalf("空定点应是空切片（JSON 里写成 []）：%#v", n.FixedTimes)
		}
	})
	t.Run("生效时段：非法或起终相同回默认", func(t *testing.T) {
		for _, c := range []struct{ from, to string }{{"", ""}, {"x", "10:00"}, {"09:00", "09:00"}, {"09:00", "25:00"}, {"24:00", "10:00"}} {
			n := Settings{WindowFrom: c.from, WindowTo: c.to}.Normalize()
			if n.WindowFrom != "08:00" || n.WindowTo != "24:00" {
				t.Errorf("%v 应回默认：%s-%s", c, n.WindowFrom, n.WindowTo)
			}
		}
		n := Settings{WindowFrom: "22:00", WindowTo: "06:00"}.Normalize()
		if n.WindowFrom != "22:00" || n.WindowTo != "06:00" {
			t.Fatalf("跨午夜时段应保留：%s-%s", n.WindowFrom, n.WindowTo)
		}
		n = Settings{WindowFrom: "8:00", WindowTo: "24:00"}.Normalize()
		if n.WindowFrom != "08:00" {
			t.Fatalf("格式不全的起点应回默认：%s", n.WindowFrom)
		}
	})
	t.Run("星期：去重、升序、空 = 每天、越界丢掉", func(t *testing.T) {
		n := Settings{Weekdays: []int{5, 1, 1, 9, -1, 3}}.Normalize()
		if !reflect.DeepEqual(n.Weekdays, []int{1, 3, 5}) {
			t.Fatalf("星期：%v", n.Weekdays)
		}
		n = Settings{Weekdays: nil}.Normalize()
		if len(n.Weekdays) != 7 {
			t.Fatalf("空应等于每天：%v", n.Weekdays)
		}
		n = Settings{Weekdays: []int{9}}.Normalize()
		if len(n.Weekdays) != 7 {
			t.Fatalf("全是非法值也应落回每天：%v", n.Weekdays)
		}
	})
	t.Run("时区：有效保留、无效清空", func(t *testing.T) {
		if n := (Settings{Timezone: " Asia/Shanghai "}).Normalize(); n.Timezone != "Asia/Shanghai" {
			t.Fatalf("有效时区被改了：%q", n.Timezone)
		}
		if n := (Settings{Timezone: "Mars/Olympus"}).Normalize(); n.Timezone != "" {
			t.Fatalf("无效时区应清空：%q", n.Timezone)
		}
	})
	t.Run("不改动入参", func(t *testing.T) {
		in := Settings{FixedTimes: []string{"21:00", "10:00"}, Weekdays: []int{5, 1}}
		_ = in.Normalize()
		if in.FixedTimes[0] != "21:00" || in.Weekdays[0] != 5 {
			t.Fatalf("入参被改动：%+v", in)
		}
	})
	t.Run("幂等", func(t *testing.T) {
		in := Settings{IntervalMinutes: 7, FixedTimes: []string{"21:00", "bad"}, Weekdays: []int{6, 0}, WindowFrom: "7:00", Timezone: "Asia/Tokyo", Turns: 500}
		once := in.Normalize()
		if twice := once.Normalize(); !reflect.DeepEqual(once, twice) {
			t.Fatalf("规整不幂等：%+v vs %+v", once, twice)
		}
	})
}

func TestValidate(t *testing.T) {
	good := func(mut func(s *Settings)) Settings { s := Defaults(); mut(&s); return s }
	cases := []struct {
		name string
		s    Settings
		want string // 空 = 合法；否则错误里应含的关键词
	}{
		{"默认", Defaults(), ""},
		{"间隔 0 = 默认", good(func(s *Settings) { s.IntervalMinutes = 0 }), ""},
		{"间隔下界", good(func(s *Settings) { s.IntervalMinutes = 15 }), ""},
		{"间隔上界", good(func(s *Settings) { s.IntervalMinutes = 1440 }), ""},
		{"间隔过小", good(func(s *Settings) { s.IntervalMinutes = 14 }), "提醒间隔"},
		{"间隔过大", good(func(s *Settings) { s.IntervalMinutes = 1441 }), "提醒间隔"},
		{"间隔为负", good(func(s *Settings) { s.IntervalMinutes = -1 }), "提醒间隔"},
		{"轮次下界", good(func(s *Settings) { s.Turns = 2 }), ""},
		{"轮次过小", good(func(s *Settings) { s.Turns = 1 }), "提醒轮次"},
		{"轮次过大", good(func(s *Settings) { s.Turns = 201 }), "提醒轮次"},
		{"冷却下界", good(func(s *Settings) { s.CooldownMinutes = 5 }), ""},
		{"冷却过小", good(func(s *Settings) { s.CooldownMinutes = 4 }), "冷却"},
		{"冷却过大", good(func(s *Settings) { s.CooldownMinutes = 721 }), "冷却"},
		{"定点合法", good(func(s *Settings) { s.FixedTimes = []string{"10:00", "15:00"} }), ""},
		{"定点格式错", good(func(s *Settings) { s.FixedTimes = []string{"10:00", "3pm"} }), "HH:MM"},
		{"定点 24:00 不允许", good(func(s *Settings) { s.FixedTimes = []string{"24:00"} }), "HH:MM"},
		{"定点重复", good(func(s *Settings) { s.FixedTimes = []string{"10:00", "10:00"} }), "重复"},
		{"定点过多", good(func(s *Settings) {
			for i := 0; i < 9; i++ {
				s.FixedTimes = append(s.FixedTimes, FormatClock(i*60))
			}
		}), "最多"},
		{"时段合法", good(func(s *Settings) { s.WindowFrom, s.WindowTo = "22:00", "06:00" }), ""},
		{"时段终点 24:00", good(func(s *Settings) { s.WindowFrom, s.WindowTo = "08:00", "24:00" }), ""},
		{"时段起点 24:00 不允许", good(func(s *Settings) { s.WindowFrom, s.WindowTo = "24:00", "08:00" }), "HH:MM"},
		{"时段起终相同", good(func(s *Settings) { s.WindowFrom, s.WindowTo = "08:00", "08:00" }), "不能相同"},
		{"时段格式错", good(func(s *Settings) { s.WindowFrom = "8am" }), "HH:MM"},
		{"星期合法", good(func(s *Settings) { s.Weekdays = []int{1, 2, 3} }), ""},
		{"星期越界", good(func(s *Settings) { s.Weekdays = []int{7} }), "星期"},
		{"星期为负", good(func(s *Settings) { s.Weekdays = []int{-1} }), "星期"},
		{"星期重复", good(func(s *Settings) { s.Weekdays = []int{1, 1} }), "重复"},
		{"时区合法", good(func(s *Settings) { s.Timezone = "Asia/Shanghai" }), ""},
		{"时区无效", good(func(s *Settings) { s.Timezone = "Not/AZone" }), "时区"},
	}
	for _, c := range cases {
		err := c.s.Validate()
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s：不该报错：%v", c.name, err)
		case c.want != "" && err == nil:
			t.Errorf("%s：应当报错（含 %q）", c.name, c.want)
		case c.want != "" && !strings.Contains(err.Error(), c.want):
			t.Errorf("%s：错误里应含 %q：%v", c.name, c.want, err)
		}
	}
}

func TestSettingsJSON(t *testing.T) {
	t.Run("空对象 = 出厂默认", func(t *testing.T) {
		var s Settings
		if err := json.Unmarshal([]byte(`{}`), &s); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(s, Defaults()) {
			t.Fatalf("空对象应解成默认：%+v", s)
		}
	})
	t.Run("缺的字段落在默认上，写了的照写", func(t *testing.T) {
		var s Settings
		if err := json.Unmarshal([]byte(`{"enabled":false,"interval_minutes":45,"fixed_times":["10:00"],"user_on":true}`), &s); err != nil {
			t.Fatal(err)
		}
		d := Defaults()
		if s.Enabled || s.IntervalMinutes != 45 || !reflect.DeepEqual(s.FixedTimes, []string{"10:00"}) || !s.UserOn {
			t.Fatalf("写了的字段没生效：%+v", s)
		}
		if !s.IntervalOn || !s.TurnsOn || s.Turns != d.Turns || !s.AgentOn || s.CooldownMinutes != d.CooldownMinutes {
			t.Fatalf("缺的字段应保持默认：%+v", s)
		}
	})
	t.Run("来回一趟不变", func(t *testing.T) {
		in := Defaults()
		in.Enabled = false
		in.FixedOn = true
		in.FixedTimes = []string{"10:00", "21:30"}
		in.Weekdays = []int{1, 2, 3, 4, 5}
		in.Timezone = "Asia/Shanghai"
		in.WindowOn = true
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		var out Settings
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(in, out) {
			t.Fatalf("来回不一致：\n%+v\n%+v", in, out)
		}
	})
	t.Run("坏 JSON 报错", func(t *testing.T) {
		var s Settings
		if json.Unmarshal([]byte(`{"enabled":"yes"}`), &s) == nil {
			t.Fatal("类型不对应当报错")
		}
	})
	t.Run("解码两次互不串（默认值的切片不共享）", func(t *testing.T) {
		var a, b Settings
		_ = json.Unmarshal([]byte(`{}`), &a)
		_ = json.Unmarshal([]byte(`{}`), &b)
		a.Weekdays[0] = 6
		a.FixedTimes = append(a.FixedTimes, "10:00")
		if b.Weekdays[0] != 0 || len(b.FixedTimes) != 0 {
			t.Fatalf("默认值被共享：%+v", b)
		}
		if d := Defaults(); d.Weekdays[0] != 0 {
			t.Fatalf("Defaults() 被污染：%v", d.Weekdays)
		}
	})
}

func TestOverrideEffective(t *testing.T) {
	g := Defaults()
	g.IntervalOn = false
	g.TurnsOn = false
	g.UserOn = false

	t.Run("nil 覆盖 = 全局本身，且是副本", func(t *testing.T) {
		e := g.Effective(nil)
		if !reflect.DeepEqual(e, g) {
			t.Fatalf("nil 覆盖应原样：%+v", e)
		}
		e.Weekdays[0] = 6
		e.FixedTimes = append(e.FixedTimes, "10:00")
		if g.Weekdays[0] != 0 || len(g.FixedTimes) != 0 {
			t.Fatal("Effective 的结果与全局共享了切片")
		}
	})
	t.Run("空覆盖不改任何东西", func(t *testing.T) {
		if e := g.Effective(&Override{}); !reflect.DeepEqual(e, g) {
			t.Fatalf("空覆盖应原样：%+v", e)
		}
	})
	t.Run("间隔 / 轮次出现 = 启用该规则并用这个数值", func(t *testing.T) {
		e := g.Effective(&Override{IntervalMinutes: ip(30), Turns: ip(4)})
		if !e.IntervalOn || e.IntervalMinutes != 30 || !e.TurnsOn || e.Turns != 4 {
			t.Fatalf("覆盖没生效：%+v", e)
		}
		if g.IntervalOn || g.TurnsOn {
			t.Fatal("覆盖改到了全局")
		}
	})
	t.Run("开关与渠道", func(t *testing.T) {
		e := g.Effective(&Override{Enabled: bp(false), AgentOn: bp(false), UserOn: bp(true), NtfyOn: bp(true)})
		if e.Enabled || e.AgentOn || !e.UserOn || !e.NtfyOn {
			t.Fatalf("开关 / 渠道覆盖没生效：%+v", e)
		}
	})
	t.Run("时间安排不被覆盖", func(t *testing.T) {
		g2 := Defaults()
		g2.CooldownMinutes = 77
		g2.WindowOn = true
		g2.FixedTimes = []string{"10:00"}
		e := g2.Effective(&Override{Enabled: bp(true)})
		if e.CooldownMinutes != 77 || !e.WindowOn || len(e.FixedTimes) != 1 {
			t.Fatalf("时间安排应沿用全局：%+v", e)
		}
	})
}

func TestOverrideValidateNormalize(t *testing.T) {
	if !(Override{}).IsZero() {
		t.Fatal("空覆盖应是 IsZero")
	}
	for _, o := range []Override{{Enabled: bp(false)}, {IntervalMinutes: ip(30)}, {Turns: ip(3)}, {AgentOn: bp(true)}, {UserOn: bp(false)}, {NtfyOn: bp(false)}} {
		if o.IsZero() {
			t.Errorf("%+v 不该是 IsZero", o)
		}
	}
	for _, c := range []struct {
		o    Override
		want string
	}{
		{Override{IntervalMinutes: ip(15)}, ""},
		{Override{IntervalMinutes: ip(1440)}, ""},
		{Override{IntervalMinutes: ip(14)}, "间隔"},
		{Override{IntervalMinutes: ip(0)}, "间隔"}, // 0 不是合法的覆盖值：要跟随全局就别写这个字段
		{Override{IntervalMinutes: ip(1441)}, "间隔"},
		{Override{Turns: ip(2)}, ""},
		{Override{Turns: ip(1)}, "轮次"},
		{Override{Turns: ip(201)}, "轮次"},
		{Override{}, ""},
	} {
		err := c.o.Validate()
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v：错误 %v，想要关键词 %q", c.o, err, c.want)
		}
	}
	n := Override{IntervalMinutes: ip(5), Turns: ip(999), Enabled: bp(true)}.Normalize()
	if *n.IntervalMinutes != 15 || *n.Turns != 200 || !*n.Enabled || n.AgentOn != nil {
		t.Fatalf("规整：%+v", n)
	}
	// 规整得到的是副本，不与入参共享指针。
	v := 40
	in := Override{IntervalMinutes: &v}
	out := in.Normalize()
	*out.IntervalMinutes = 99
	if v != 40 {
		t.Fatal("Normalize 与入参共享了指针")
	}
}

func TestLocation(t *testing.T) {
	if got := (Settings{Timezone: "Asia/Shanghai"}).Location().String(); got != "Asia/Shanghai" {
		t.Fatalf("时区：%s", got)
	}
	if (Settings{Timezone: "Nope/Nope"}).Location() == nil || (Settings{}).Location() == nil {
		t.Fatal("无效 / 空时区应落回本地时区而不是 nil")
	}
}

func TestLimitsPinnedAndAgreeWithValidate(t *testing.T) {
	l := GetLimits()
	want := Limits{
		IntervalMinutes:  Range{15, 1440, 120},
		Turns:            Range{2, 200, 8},
		CooldownMinutes:  Range{5, 720, 30},
		MaxFixedTimes:    8,
		MaxOverrides:     200,
		SnoozeMaxMinutes: 10080,

		EventSettleMinutes: 10,
	}
	if l != want {
		t.Fatalf("取值范围变了（设置页与接口都读这一份，改它要同时改文档与测试）：%+v", l)
	}
	d := Defaults()
	if d.IntervalMinutes != l.IntervalMinutes.Default || d.Turns != l.Turns.Default || d.CooldownMinutes != l.CooldownMinutes.Default {
		t.Fatalf("Limits 里的默认值与 Defaults() 不一致：%+v vs %+v", l, d)
	}

	// 范围边界与 Validate 一致：边界上合法，边界外一格拒绝。
	type probe struct {
		name string
		set  func(s *Settings, v int)
		r    Range
	}
	for _, p := range []probe{
		{"间隔", func(s *Settings, v int) { s.IntervalMinutes = v }, l.IntervalMinutes},
		{"轮次", func(s *Settings, v int) { s.Turns = v }, l.Turns},
		{"冷却", func(s *Settings, v int) { s.CooldownMinutes = v }, l.CooldownMinutes},
	} {
		for _, v := range []int{p.r.Min, p.r.Max, p.r.Default} {
			s := Defaults()
			p.set(&s, v)
			if err := s.Validate(); err != nil {
				t.Errorf("%s = %d 应当合法：%v", p.name, v, err)
			}
		}
		for _, v := range []int{p.r.Min - 1, p.r.Max + 1} {
			s := Defaults()
			p.set(&s, v)
			if s.Validate() == nil {
				t.Errorf("%s = %d 应当被拒绝", p.name, v)
			}
		}
	}
}

func TestSettingsMerge(t *testing.T) {
	base := Defaults()
	base.IntervalMinutes = 45
	base.UserOn = true
	base.FixedTimes = []string{"09:00"}
	base.Weekdays = []int{1, 2, 3}

	t.Run("只改出现的字段，其余保持原值（不落回出厂默认）", func(t *testing.T) {
		got, err := base.Merge([]byte(`{"turns": 12, "ntfy_on": true}`))
		if err != nil {
			t.Fatal(err)
		}
		want := base
		want.Turns, want.NtfyOn = 12, true
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("合并结果不对：\n%+v\n%+v", got, want)
		}
		if got.IntervalMinutes != 45 || !got.UserOn || len(got.FixedTimes) != 1 || len(got.Weekdays) != 3 {
			t.Fatalf("没写的字段被重置了：%+v", got)
		}
	})
	t.Run("不改接收者", func(t *testing.T) {
		before := base
		before.FixedTimes = append([]string(nil), base.FixedTimes...)
		before.Weekdays = append([]int(nil), base.Weekdays...)
		if _, err := base.Merge([]byte(`{"fixed_times": ["10:00","11:00"], "weekdays": [0]}`)); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(base, before) {
			t.Fatalf("Merge 改动了接收者：%+v", base)
		}
	})
	t.Run("空对象 = 原样", func(t *testing.T) {
		got, err := base.Merge([]byte(`{}`))
		if err != nil || !reflect.DeepEqual(got, base) {
			t.Fatalf("%+v %v", got, err)
		}
	})
	t.Run("数组字段整体替换，null 清空", func(t *testing.T) {
		got, err := base.Merge([]byte(`{"fixed_times": ["10:00","15:00"], "weekdays": null}`))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.FixedTimes, []string{"10:00", "15:00"}) || got.Weekdays != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("未知字段、错误类型、不是对象一律拒绝", func(t *testing.T) {
		for _, bad := range []string{
			`{"interval_minute": 30}`, // 拼错的字段名
			`{"enabled": "yes"}`,
			`{"turns": "8"}`,
			`{"fixed_times": "09:00"}`,
			`null`, `[]`, `"x"`, `7`, ``, `{`,
		} {
			if _, err := base.Merge([]byte(bad)); err == nil {
				t.Errorf("%s 应当被拒绝", bad)
			}
		}
	})
	t.Run("合并出的值仍由 Validate 把关", func(t *testing.T) {
		got, err := base.Merge([]byte(`{"interval_minutes": 5}`))
		if err != nil {
			t.Fatal(err)
		}
		if got.Validate() == nil {
			t.Fatal("5 分钟应当过不了 Validate")
		}
	})
}

// 变异检查里漏过网的几处边界与别名，补在这里。
func TestConfigBoundaryAndAliasing(t *testing.T) {
	t.Run("定点时刻比上限多一个：规整时截断", func(t *testing.T) {
		var more []string
		for h := 0; h < MaxFixedTimes+1; h++ {
			more = append(more, FormatClock(h*60+7))
		}
		if n := (Settings{FixedTimes: more}).Normalize(); len(n.FixedTimes) != MaxFixedTimes {
			t.Fatalf("多一个应截到 %d 个：%v", MaxFixedTimes, n.FixedTimes)
		}
	})
	t.Run("定点时刻恰好等于上限：校验通过", func(t *testing.T) {
		s := Defaults()
		for h := 0; h < MaxFixedTimes; h++ {
			s.FixedTimes = append(s.FixedTimes, FormatClock(h*60))
		}
		if err := s.Validate(); err != nil {
			t.Fatalf("恰好 %d 个定点应合法：%v", MaxFixedTimes, err)
		}
	})
	t.Run("时段只写了一端：校验拒绝", func(t *testing.T) {
		for _, c := range []struct{ from, to string }{{"08:00", ""}, {"", "18:00"}, {"8am", ""}} {
			s := Defaults()
			s.WindowFrom, s.WindowTo = c.from, c.to
			if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "HH:MM") {
				t.Errorf("只写一端 %q~%q 应被拒：%v", c.from, c.to, err)
			}
		}
	})
	t.Run("全是空白的时区等于没设置", func(t *testing.T) {
		s := Defaults()
		s.Timezone = "   "
		if err := s.Validate(); err != nil {
			t.Fatalf("空白时区应视为没设置：%v", err)
		}
		if n := s.Normalize(); n.Timezone != "" {
			t.Fatalf("规整后应为空：%q", n.Timezone)
		}
	})
	t.Run("Effective 的定点时刻不与全局共享元素", func(t *testing.T) {
		g := Defaults()
		g.FixedTimes = []string{"10:00"}
		e := g.Effective(nil)
		e.FixedTimes[0] = "11:00"
		if g.FixedTimes[0] != "10:00" {
			t.Fatal("Effective 的结果与全局共享了定点时刻的切片")
		}
	})
	t.Run("覆盖规整保留每个字段的值（真与假都要）", func(t *testing.T) {
		for _, v := range []bool{true, false} {
			n := Override{Enabled: bp(v), AgentOn: bp(v), UserOn: bp(v), NtfyOn: bp(v)}.Normalize()
			for name, p := range map[string]*bool{"enabled": n.Enabled, "agent_on": n.AgentOn, "user_on": n.UserOn, "ntfy_on": n.NtfyOn} {
				if p == nil || *p != v {
					t.Errorf("规整丢了 %s 的值（想要 %v）：%+v", name, v, n)
				}
			}
		}
	})
}
