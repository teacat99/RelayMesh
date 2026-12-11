package mobile

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func pushLines(g *ring, from, to int) {
	for i := from; i < to; i++ {
		fmt.Fprintf(g, "n-%d\n", i)
	}
}

func TestRingSinceReturnsOnlyNewLinesInOrder(t *testing.T) {
	g := newRing(nil)
	if lines, next, dropped := g.Since(0); len(lines) != 0 || next != 0 || dropped != 0 {
		t.Fatalf("空日志环: %v %d %d", lines, next, dropped)
	}
	pushLines(g, 0, 5)
	lines, next, dropped := g.Since(0)
	if !reflect.DeepEqual(lines, []string{"n-0", "n-1", "n-2", "n-3", "n-4"}) || next != 5 || dropped != 0 {
		t.Fatalf("Since(0): %v %d %d", lines, next, dropped)
	}
	if lines, next, dropped = g.Since(3); !reflect.DeepEqual(lines, []string{"n-3", "n-4"}) || next != 5 || dropped != 0 {
		t.Fatalf("Since(3): %v %d %d", lines, next, dropped)
	}
	if lines, next, dropped = g.Since(5); len(lines) != 0 || next != 5 || dropped != 0 {
		t.Fatalf("没有新行时应什么也不返回: %v %d %d", lines, next, dropped)
	}
	// 连着取：第二次从上次的 next 接着，不重复也不漏
	pushLines(g, 5, 7)
	if lines, next, dropped = g.Since(next); !reflect.DeepEqual(lines, []string{"n-5", "n-6"}) || next != 7 || dropped != 0 {
		t.Fatalf("接着取: %v %d %d", lines, next, dropped)
	}
	// 调用方传了未来的序号：按「已经取到头」处理，不 panic、不返回东西
	if lines, next, dropped = g.Since(1000); len(lines) != 0 || next != 7 || dropped != 0 {
		t.Fatalf("未来的序号: %v %d %d", lines, next, dropped)
	}
}

func TestRingSinceReportsLinesPushedOutOfTheRing(t *testing.T) {
	g := newRing(nil)
	pushLines(g, 0, ringLines+50) // 环里剩 n-50 … n-249
	lines, next, dropped := g.Since(0)
	if len(lines) != ringLines || lines[0] != "n-50" || lines[len(lines)-1] != "n-249" || next != ringLines+50 || dropped != 50 {
		t.Fatalf("挤掉的行要说出来: 共 %d 行 首 %q 尾 %q next=%d dropped=%d", len(lines), lines[0], lines[len(lines)-1], next, dropped)
	}
	if lines, _, dropped = g.Since(100); len(lines) != 150 || lines[0] != "n-100" || dropped != 0 {
		t.Fatalf("序号还在环里时不算丢: %d 行 首 %q dropped=%d", len(lines), lines[0], dropped)
	}
	if lines, _, dropped = g.Since(10); len(lines) != ringLines || lines[0] != "n-50" || dropped != 40 {
		t.Fatalf("只挤掉了一部分: %d 行 首 %q dropped=%d", len(lines), lines[0], dropped)
	}
	// 返回的是副本：改它不能伤到日志环
	lines[0] = "被改了"
	if again, _, _ := g.Since(50); again[0] != "n-50" {
		t.Fatalf("Since 应返回副本: %q", again[0])
	}
}

func TestRingSinceDoesNotCountPartialLine(t *testing.T) {
	g := newRing(nil)
	g.Write([]byte("半截"))
	if lines, next, _ := g.Since(0); len(lines) != 0 || next != 0 {
		t.Fatalf("没换行的残片还不是一行: %v %d", lines, next)
	}
	g.Write([]byte("的一行\n再来半截"))
	lines, next, _ := g.Since(0)
	if !reflect.DeepEqual(lines, []string{"半截的一行"}) || next != 1 {
		t.Fatalf("换行之后才出现，序号不错位: %v %d", lines, next)
	}
	g.Write([]byte("的一行\n"))
	if lines, next, _ = g.Since(next); !reflect.DeepEqual(lines, []string{"再来半截的一行"}) || next != 2 {
		t.Fatalf("残片补全后接着取: %v %d", lines, next)
	}
	// 与 Tail 的差别是有意的：Tail 把残片当最后一行给界面看，Since 不给
	g.Write([]byte("还没换行"))
	if tail := g.Tail(1); !reflect.DeepEqual(tail, []string{"还没换行"}) {
		t.Fatalf("Tail 仍应带残片: %v", tail)
	}
	if lines, next, _ = g.Since(2); len(lines) != 0 || next != 2 {
		t.Fatalf("Since 不应带残片: %v %d", lines, next)
	}
}

func TestRingSinceTruncatedLinesStillCountOnce(t *testing.T) {
	g := newRing(nil)
	g.Write([]byte(strings.Repeat("长", maxLineSize) + "\n短\n"))
	lines, next, _ := g.Since(0)
	if len(lines) != 2 || next != 2 || lines[1] != "短" || !strings.HasSuffix(lines[0], "…") {
		t.Fatalf("超长行截断后仍只算一行: %d 行 next=%d", len(lines), next)
	}
}

// 写日志的 goroutine 与按序号取的 goroutine 同时跑（go test -race 下检查）：取到的行必须连续、不重复，
// 丢的行数必须和实际错过的对得上。
func TestRingSinceConcurrentWriterAndReader(t *testing.T) {
	const total = 3000
	g := newRing(nil)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		pushLines(g, 0, total)
	}()

	var got []string
	var droppedSum uint64
	var seq uint64
	for seq < total {
		lines, next, dropped := g.Since(seq)
		droppedSum += dropped
		got = append(got, lines...)
		seq = next
	}
	wg.Wait()

	if uint64(len(got))+droppedSum != total {
		t.Fatalf("取到 %d 行 + 丢了 %d 行 应等于总数 %d", len(got), droppedSum, total)
	}
	// 取到的行的序号严格递增（序号在行文本里）
	prev := -1
	for _, l := range got {
		var n int
		if _, err := fmt.Sscanf(l, "n-%d", &n); err != nil {
			t.Fatalf("行 %q 不是 n-<序号>", l)
		}
		if n <= prev {
			t.Fatalf("序号没有严格递增: %d 之后又是 %d", prev, n)
		}
		prev = n
	}
}
