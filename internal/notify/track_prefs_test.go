package notify

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 追踪行（#330 R1）的两个偏好：开关 track_off 与「进行中久未更新」阈值 track_stale_minutes；口径与「指派久无人接」一致。

func TestTrackStaleMinutesBounds(t *testing.T) {
	if TrackStaleMinMinutes != 30 || TrackStaleMaxMinutes != 1440 || TrackStaleDefaultMinutes != 180 {
		t.Fatalf("口径应是 30~1440、默认 180: %d %d %d", TrackStaleMinMinutes, TrackStaleMaxMinutes, TrackStaleDefaultMinutes)
	}
	for _, c := range []struct {
		m    int
		want bool
	}{
		{0, true}, {30, true}, {180, true}, {1440, true},
		{-1, false}, {1, false}, {29, false}, {1441, false}, {100000, false},
	} {
		if got := ValidTrackStaleMinutes(c.m); got != c.want {
			t.Errorf("ValidTrackStaleMinutes(%d) = %v，期望 %v", c.m, got, c.want)
		}
	}
}

// 零值就是出厂默认：追踪开、阈值 3 小时；存下来的是「用户选的值」，生效值另算；越界的存值收进范围；开关随规整保留。
func TestTrackPrefsEffectiveAndNormalize(t *testing.T) {
	var zero Prefs
	if zero.TrackOff || zero.TrackStaleAfterMinutes() != 180 || zero.TrackStaleAfter() != 3*time.Hour {
		t.Fatalf("零值应是默认（开、180 分钟）: %+v %d", zero, zero.TrackStaleAfterMinutes())
	}
	for _, c := range []struct {
		stored, kept, effective int
	}{
		{0, 0, 180}, {-5, 0, 180}, {5, 30, 30}, {29, 30, 30}, {30, 30, 30},
		{240, 240, 240}, {1440, 1440, 1440}, {1441, 1440, 1440}, {99999, 1440, 1440},
	} {
		raw := Prefs{TrackStaleMinutes: c.stored}
		if got := raw.TrackStaleAfterMinutes(); got != c.effective {
			t.Errorf("未规整的存值 %d：生效 %d，期望 %d（读的人不能被坏值带偏）", c.stored, got, c.effective)
		}
		norm := raw.Normalize(t0)
		if norm.TrackStaleMinutes != c.kept || norm.TrackStaleAfterMinutes() != c.effective {
			t.Errorf("规整 %d：存 %d 生效 %d，期望存 %d 生效 %d", c.stored, norm.TrackStaleMinutes, norm.TrackStaleAfterMinutes(), c.kept, c.effective)
		}
		if got := norm.TrackStaleAfter(); got != time.Duration(c.effective)*time.Minute {
			t.Errorf("TrackStaleAfter(%d) = %v", c.stored, got)
		}
	}
	off := Prefs{TrackOff: true, TrackStaleMinutes: 60, BoardStaleMinutes: 90}.Normalize(t0)
	if !off.TrackOff || off.TrackStaleAfterMinutes() != 60 || off.BoardStaleAfterMinutes() != 90 {
		t.Fatalf("规整应保留追踪开关与阈值，且不串到「久无人接」的设置上: %+v", off)
	}
}

// 出厂默认不写进 JSON（老库里没有这两个字段，读出来就是默认）；设置过的能原样往返。
func TestTrackPrefsJSON(t *testing.T) {
	raw, err := json.Marshal(Prefs{NtfyPreview: PreviewAuto})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "track_") {
		t.Fatalf("默认值不该出现在 JSON 里: %s", raw)
	}
	var old Prefs
	if err := json.Unmarshal([]byte(`{"dnd":true,"ntfy_preview":"auto","board_stale_minutes":90}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.TrackOff || old.TrackStaleAfterMinutes() != 180 || !old.DND || old.BoardStaleAfterMinutes() != 90 {
		t.Fatalf("没有这两个字段的旧偏好应落在默认上: %+v", old)
	}
	set := Prefs{NtfyPreview: PreviewAuto, TrackOff: true, TrackStaleMinutes: 360}
	raw, _ = json.Marshal(set)
	var back Prefs
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.TrackOff || back.TrackStaleMinutes != 360 || back.TrackStaleAfterMinutes() != 360 {
		t.Fatalf("往返丢了字段: %s → %+v", raw, back)
	}
}
