package mcp

import (
	"context"
	"regexp"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// initialize 指引里顶层条目的序号不能重复（#389 / Q357 选 5，S6）：
// 默认指引（设置里存着的第 1~9 条）之后，终端执行、运行预设、归档导出、任务清单、收件箱、引用链接、使用手册、等待流程都是代码里
// 追加的章节，各自带序号；曾经「交付锚点」与「终端执行」都叫 9.，第 3 条写「细则见第 10、13 条」时容易指错。
// 这里按带满全部可选权限位的治理 + ExecMesh 混合令牌取最长的一份指引，核对行首序号两两不同。
func TestInstructionsTopLevelNumbersAreUnique(t *testing.T) {
	srv, _ := setupWorkItemMCP(t)
	perms := model.AllPermissions()
	perms.Terminal, perms.Launcher, perms.Archive = true, true, true
	text := srv.InstructionsForPermissions(context.Background(), perms)

	heading := regexp.MustCompile(`(?m)^(\d+[a-z]?)\. `)
	seen := map[string]int{}
	for _, m := range heading.FindAllStringSubmatch(text, -1) {
		seen[m[1]]++
	}
	if len(seen) < 10 {
		t.Fatalf("应能解析出至少 10 个顶层条目，实际 %d 个：%v", len(seen), seen)
	}
	for no, n := range seen {
		if n != 1 {
			t.Errorf("指引里的序号 %q 出现了 %d 次（顶层条目的序号必须唯一）", no, n)
		}
	}
	for _, want := range []string{"9", "9a", "9b", "9c", "10", "11", "12", "13"} {
		if seen[want] != 1 {
			t.Errorf("指引里应恰好有一个序号 %q，实际 %d 个：%v", want, seen[want], seen)
		}
	}
}
