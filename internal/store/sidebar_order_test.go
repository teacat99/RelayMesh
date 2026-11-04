package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 侧栏手动顺序（#318）的存储层：默认值、整表替换与版本、乐观并发、形状校验、损坏值、并发初始化。

func TestSidebarOrder_DefaultsAndRoundTrip(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	got, err := st.GetSidebarOrder(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 0 || got.Keys == nil || len(got.Keys) != 0 || got.UpdatedAt != nil {
		t.Fatalf("从未写过应是版本 0、空切片（不是 nil）、没有更新时间：%+v", got)
	}

	keys := []string{"feedback:wf-1", "task:12", "feedback:sess-abc"}
	saved, err := st.ReplaceSidebarOrder(ctx, 0, keys)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Version != 1 || len(saved.Keys) != 3 || saved.UpdatedAt == nil {
		t.Fatalf("第一次写入应是版本 1：%+v", saved)
	}
	// 入参之后再改，不能影响已存的值。
	keys[0] = "feedback:mutated"
	again, err := st.GetSidebarOrder(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again.Version != 1 || again.Keys[0] != "feedback:wf-1" || again.Keys[1] != "task:12" || again.Keys[2] != "feedback:sess-abc" {
		t.Fatalf("读回的顺序不对：%+v", again)
	}

	next, err := st.ReplaceSidebarOrder(ctx, 1, []string{"task:12", "feedback:wf-1"})
	if err != nil {
		t.Fatal(err)
	}
	if next.Version != 2 || len(next.Keys) != 2 || next.Keys[0] != "task:12" {
		t.Fatalf("版本应递增、整表替换：%+v", next)
	}
}

func TestSidebarOrder_EmptyKeysIsALegitimateWrite(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	saved, err := st.ReplaceSidebarOrder(ctx, 0, []string{})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Version != 1 || len(saved.Keys) != 0 {
		t.Fatalf("空键表也是合法的写入（版本照常 +1）：%+v", saved)
	}
}

func TestSidebarOrder_VersionConflict(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	if _, err := st.ReplaceSidebarOrder(ctx, 0, []string{"feedback:a"}); err != nil {
		t.Fatal(err)
	}

	// 过期的 base_version：返回冲突，并带出库里当前的顺序；库里保持原样。
	cur, err := st.ReplaceSidebarOrder(ctx, 0, []string{"feedback:b"})
	if !errors.Is(err, ErrSidebarOrderConflict) {
		t.Fatalf("过期的 base_version 应返回 ErrSidebarOrderConflict：%v", err)
	}
	if cur.Version != 1 || len(cur.Keys) != 1 || cur.Keys[0] != "feedback:a" {
		t.Fatalf("冲突时应带出当前顺序：%+v", cur)
	}
	// 超前的 base_version 同样拒绝。
	if _, err := st.ReplaceSidebarOrder(ctx, 5, []string{"feedback:c"}); !errors.Is(err, ErrSidebarOrderConflict) {
		t.Fatalf("超前的 base_version 也应冲突：%v", err)
	}
	got, _ := st.GetSidebarOrder(ctx)
	if got.Version != 1 || got.Keys[0] != "feedback:a" {
		t.Fatalf("被拒绝的写入不应改变库：%+v", got)
	}
}

func TestSidebarOrder_ValidationRejectsBadShapes(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()

	tooMany := make([]string, SidebarOrderMaxKeys+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("feedback:k%d", i)
	}
	cases := []struct {
		name string
		keys []string
	}{
		{"没有前缀", []string{"wf-1"}},
		{"未知前缀", []string{"group:g1"}},
		{"前缀之后是空的", []string{"feedback:"}},
		{"空串", []string{""}},
		{"重复的键", []string{"feedback:a", "task:1", "feedback:a"}},
		{"含控制字符", []string{"feedback:a\nb"}},
		{"含 DEL", []string{"feedback:a\x7fb"}},
		{"不是合法 UTF-8", []string{"feedback:\xff\xfe"}},
		{"单个键过长", []string{"feedback:" + strings.Repeat("x", 300)}},
		{"键数超过上限", tooMany},
	}
	for _, c := range cases {
		if _, err := st.ReplaceSidebarOrder(ctx, 0, c.keys); !errors.Is(err, ErrInvalidSidebarOrder) {
			t.Errorf("%s：应返回 ErrInvalidSidebarOrder，得到 %v", c.name, err)
		}
	}
	// 被拒绝的写入不落库、不消耗版本。
	got, _ := st.GetSidebarOrder(ctx)
	if got.Version != 0 || len(got.Keys) != 0 {
		t.Fatalf("被拒绝的写入不应改变库：%+v", got)
	}

	// 边界：恰好上限、恰好 200 字节、中文工作流编号都合法。
	ok := make([]string, SidebarOrderMaxKeys)
	for i := range ok {
		ok[i] = fmt.Sprintf("task:%d", i)
	}
	if _, err := st.ReplaceSidebarOrder(ctx, 0, ok); err != nil {
		t.Fatalf("恰好上限应合法：%v", err)
	}
	long := "feedback:" + strings.Repeat("x", 200-len("feedback:"))
	if _, err := st.ReplaceSidebarOrder(ctx, 1, []string{long, "feedback:会话-中文"}); err != nil {
		t.Fatalf("200 字节与中文编号应合法：%v", err)
	}
}

func TestSidebarOrder_CorruptValueReadsAsEmpty(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	bad := []string{
		`not json`,
		`{"version":-3,"keys":["feedback:a"]}`,
		`{"version":2,"keys":["bogus"]}`,
		`{"version":2,"keys":["feedback:a","feedback:a"]}`,
	}
	for _, raw := range bad {
		if err := st.db.Save(&model.SystemSetting{Key: SidebarOrderKey, Value: raw, UpdatedAt: time.Now()}).Error; err != nil {
			t.Fatal(err)
		}
		got, err := st.GetSidebarOrder(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Version != 0 || got.Keys == nil || len(got.Keys) != 0 {
			t.Fatalf("损坏的值 %q 应按「没有」处理：%+v", raw, got)
		}
		// 损坏之后前端按版本 0 重新快照写入应当成功，并覆盖掉坏值。
		saved, err := st.ReplaceSidebarOrder(ctx, 0, []string{"feedback:ok"})
		if err != nil || saved.Version != 1 {
			t.Fatalf("损坏之后应能从版本 0 重新写入：%+v %v", saved, err)
		}
	}
}

// 两台设备同时第一次升级：base_version=0 的写入只可能成功一次，晚到的拿到冲突并采用先到的。
func TestSidebarOrder_ConcurrentFirstWritesOnlyOneWins(t *testing.T) {
	st := newMemStore(t)
	ctx := context.Background()
	const writers = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, conflicts := 0, 0
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := st.ReplaceSidebarOrder(ctx, 0, []string{fmt.Sprintf("feedback:dev%d", i)})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case errors.Is(err, ErrSidebarOrderConflict):
				conflicts++
			default:
				t.Errorf("意外错误：%v", err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 || conflicts != writers-1 {
		t.Fatalf("应恰好一个写入成功：成功 %d、冲突 %d", wins, conflicts)
	}
	got, _ := st.GetSidebarOrder(ctx)
	if got.Version != 1 || len(got.Keys) != 1 {
		t.Fatalf("最终应是版本 1：%+v", got)
	}
}
