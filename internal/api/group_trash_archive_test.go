package api

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/teacat99/RelayMesh/v2/internal/archive"
	"github.com/teacat99/RelayMesh/v2/internal/store"
)

// 群聊回收站（#321）与项目增量打包（#272 阶段 2）的衔接：
// 群被移进回收站后从范围里消失，增量包里只有一条群的墓碑（不为里面的每条消息各写一行），离线合并后与新做的完整导出逐字节相同；
// 群被恢复后重新出现（整个群连同全部消息），群消息的文件与删除前的导出逐字节相同。
func TestArchiveIncremental_TrashedGroupBecomesTombstoneAndComesBackOnRestore(t *testing.T) {
	e := newIncrementalEnv(t)
	ctx := context.Background()
	const gid = "grp:arch0001"
	msgFiles := []string{"groups/grp-arch0001.jsonl", "groups/grp-arch0001.md"}

	yes := true
	if _, err := e.srv.store.UpdateGroup(ctx, gid, store.UpdateGroupInput{Archived: &yes}); err != nil {
		t.Fatalf("归档: %v", err)
	}
	exp0, full0 := e.full(t)
	bl0 := baselineIDOf(t, exp0)
	files0 := readZipEntries(t, full0)
	for _, n := range msgFiles {
		if len(files0[n]) == 0 || !bytes.Contains(files0["groups.jsonl"], []byte(gid)) {
			t.Fatalf("删除之前的完整导出里应有这个群和它的消息文件 %s: %v", n, keysOf(files0))
		}
	}

	// 移进回收站：群离开范围。
	trashed, err := e.srv.store.TrashGroup(ctx, store.GroupTrashInput{GroupID: gid, ConfirmName: "项目群"})
	if err != nil {
		t.Fatalf("移进回收站: %v", err)
	}
	exp1, inc1 := e.since(t, bl0)
	bl1 := baselineIDOf(t, exp1)
	m1, probs := archive.Verify(bytes.NewReader(inc1), int64(len(inc1)))
	if len(probs) != 0 || m1.Delta == nil {
		t.Fatalf("增量包应通过单包核对: %v %+v", probs, m1)
	}
	d := *m1.Delta
	if d["groups"].Deleted != 1 || d["groups"].Added != 0 || d["group_messages"].Added != 0 {
		t.Fatalf("删群应只表现为 1 条群的删除: %+v", d)
	}
	entries1 := readZipEntries(t, inc1)
	tomb := string(entries1[archive.TombstonesName])
	if strings.Count(tomb, `"kind":"group"`) != 1 || !strings.Contains(tomb, gid) || strings.Contains(tomb, "群消息") {
		t.Fatalf("墓碑里应只有这个群一条（不含消息正文）: %q", tomb)
	}
	for name, b := range entries1 {
		if strings.Contains(name, "grp-arch0001") || bytes.Contains(b, []byte("群消息 1")) {
			t.Fatalf("增量包里不应再有这个群的消息: %s", name)
		}
	}
	_, fresh1 := e.full(t)
	if got := readZipEntries(t, fresh1); len(got["groups.jsonl"]) != 0 && bytes.Contains(got["groups.jsonl"], []byte(gid)) {
		t.Fatalf("群在回收站里时，完整导出不该再有它: %s", got["groups.jsonl"])
	}
	assertMergeEqualsFull(t, mergeZips(t, full0, inc1), fresh1)

	// 恢复：整个群连同全部消息重新出现，消息文件与删除前逐字节相同。
	if _, err := e.srv.store.RestoreGroupTrash(ctx, trashed.Entry.ID); err != nil {
		t.Fatalf("恢复: %v", err)
	}
	_, inc2 := e.since(t, bl1)
	m2, probs := archive.Verify(bytes.NewReader(inc2), int64(len(inc2)))
	if len(probs) != 0 || m2.Delta == nil {
		t.Fatalf("恢复后的增量包应通过单包核对: %v %+v", probs, m2)
	}
	d2 := *m2.Delta
	if d2["groups"].Added != 1 || d2["group_messages"].Added != int(trashed.Entry.Messages) {
		t.Fatalf("恢复后应整个群重新出现（群 1、消息 %d）: %+v", trashed.Entry.Messages, d2)
	}
	_, fresh2 := e.full(t)
	files2 := readZipEntries(t, fresh2)
	for _, n := range msgFiles {
		if !bytes.Equal(files0[n], files2[n]) {
			t.Fatalf("%s 恢复后应与删除前的导出逐字节相同\n之前：%.300q\n之后：%.300q", n, files0[n], files2[n])
		}
	}
	assertMergeEqualsFull(t, mergeZips(t, full0, inc1, inc2), fresh2)
}
