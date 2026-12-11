package store

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/model"
	"github.com/teacat99/RelayMesh/v2/internal/recordkey"
)

func testKeeper(t *testing.T, on bool, seed []byte) *recordkey.Keeper {
	t.Helper()
	if seed == nil {
		seed = make([]byte, 32)
		if _, err := rand.Read(seed); err != nil {
			t.Fatal(err)
		}
	}
	return recordkey.New(recordkey.Options{Enabled: on, EnvKey: base64.StdEncoding.EncodeToString(seed)})
}

func fullRun(id string) *model.TerminalRun {
	r := sampleRun(id, "t1", "hostA", model.RunRunning)
	r.Command = "curl -sS https://internal.example/deploy?stage=prod"
	r.Description = "部署生产环境的灰度批次"
	r.Cwd = "/srv/app/releases/20261110"
	r.PreviewHead = "HEAD-OUTPUT line one\nline two"
	r.PreviewTail = "TAIL-OUTPUT done"
	return r
}

type rawRun struct{ Command, Description, Cwd, PreviewHead, PreviewTail string }

func rawColumns(t *testing.T, st *Store, runID string) rawRun {
	t.Helper()
	var out rawRun
	err := st.db.Raw("SELECT command, description, cwd, preview_head, preview_tail FROM terminal_runs WHERE run_id = ?", runID).
		Row().Scan(&out.Command, &out.Description, &out.Cwd, &out.PreviewHead, &out.PreviewTail)
	if err != nil {
		t.Fatalf("读 %s 的原始列: %v", runID, err)
	}
	return out
}

func setRaw(t *testing.T, st *Store, runID, column, value string) {
	t.Helper()
	if err := st.db.Exec("UPDATE terminal_runs SET "+column+" = ? WHERE run_id = ?", value, runID).Error; err != nil {
		t.Fatalf("改 %s.%s: %v", runID, column, err)
	}
}

func TestRunTextCryptoOffIsByteIdentical(t *testing.T) {
	ctx := context.Background()
	for name, setup := range map[string]func(*Store){
		"没装保护器":       func(*Store) {},
		"装了但开关关着":     func(st *Store) { st.SetRunTextCrypto(testKeeper(t, false, nil)) },
		"装了 nil 保护器":  func(st *Store) { st.SetRunTextCrypto(nil) },
		"开关关着且没有任何密钥": func(st *Store) { st.SetRunTextCrypto(recordkey.New(recordkey.Options{})) },
	} {
		t.Run(name, func(t *testing.T) {
			st := newMemStore(t)
			setup(st)
			r := fullRun("off1")
			if err := st.CreateTerminalRun(ctx, r); err != nil {
				t.Fatal(err)
			}
			raw := rawColumns(t, st, "off1")
			if raw.Command != r.Command || raw.Description != r.Description || raw.Cwd != r.Cwd || raw.PreviewHead != r.PreviewHead || raw.PreviewTail != r.PreviewTail {
				t.Fatalf("保护关着时库里必须是原样明文: %+v", raw)
			}
			if _, err := st.UpdateTerminalRunIf(ctx, "off1", []string{model.RunRunning}, map[string]any{
				"state": model.RunSucceeded, "preview_head": "NEW-HEAD", "preview_tail": "NEW-TAIL", "cwd": "/new/cwd",
			}); err != nil {
				t.Fatal(err)
			}
			raw = rawColumns(t, st, "off1")
			if raw.PreviewHead != "NEW-HEAD" || raw.PreviewTail != "NEW-TAIL" || raw.Cwd != "/new/cwd" {
				t.Fatalf("更新后库里也必须是明文: %+v", raw)
			}
			got, err := st.GetTerminalRun(ctx, "off1")
			if err != nil || got == nil || got.Command != r.Command || got.PreviewHead != "NEW-HEAD" {
				t.Fatalf("读回 = %+v, %v", got, err)
			}
		})
	}
}

func TestRunTextCryptoSealsAndOpens(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	st.SetRunTextCrypto(testKeeper(t, true, nil))

	r := fullRun("on1")
	r.IdempotencyKey = "idem-on1"
	r.Description = "" // 空串保持空串
	if err := st.CreateTerminalRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	if r.ID == 0 || r.CreatedAt.IsZero() {
		t.Fatalf("库生成的编号与时间应抄回调用方的记录: id=%d created=%v", r.ID, r.CreatedAt)
	}
	if r.Command != "curl -sS https://internal.example/deploy?stage=prod" || r.PreviewHead == "" || strings.HasPrefix(r.PreviewHead, "rmenc1:") {
		t.Fatalf("调用方手里的记录必须保持明文: %+v", r)
	}

	raw := rawColumns(t, st, "on1")
	for col, v := range map[string]string{"command": raw.Command, "cwd": raw.Cwd, "preview_head": raw.PreviewHead, "preview_tail": raw.PreviewTail} {
		if !strings.HasPrefix(v, "rmenc1:v1:") {
			t.Errorf("%s 在库里应是密文: %q", col, v)
		}
		for _, leak := range []string{"curl", "internal.example", "/srv/app", "HEAD-OUTPUT", "TAIL-OUTPUT", "line two"} {
			if strings.Contains(v, leak) {
				t.Errorf("%s 的密文里出现了明文片段 %q", col, leak)
			}
		}
	}
	if raw.Description != "" {
		t.Errorf("空串不加密，应保持空串: %q", raw.Description)
	}

	// 所有读路径都给明文。
	check := func(where string, got model.TerminalRun) {
		t.Helper()
		if got.Command != "curl -sS https://internal.example/deploy?stage=prod" || got.Cwd != "/srv/app/releases/20261110" ||
			got.PreviewHead != "HEAD-OUTPUT line one\nline two" || got.PreviewTail != "TAIL-OUTPUT done" {
			t.Errorf("%s 读到的不是明文: %+v", where, got)
		}
	}
	g, _ := st.GetTerminalRun(ctx, "on1")
	check("GetTerminalRun", *g)
	l, _ := st.ListTerminalRuns(ctx, RunFilter{})
	check("ListTerminalRuns", l[0])
	byIDs, _ := st.ListTerminalRunsByIDs(ctx, []uint{r.ID})
	check("ListTerminalRunsByIDs", byIDs[0])
	idem, _ := st.FindTerminalRunByIdempotency(ctx, 7, "idem-on1")
	check("FindTerminalRunByIdempotency", *idem)
	active, _ := st.ListActiveTerminalRuns(ctx)
	check("ListActiveTerminalRuns", active[0])

	// 更新路径：字段表里的文本列加密，其余字段原样；调用方的字段表不被改成密文。
	fields := map[string]any{"state": model.RunSucceeded, "preview_head": "FINAL-HEAD secret", "preview_tail": "FINAL-TAIL secret", "cwd": "/final/dir"}
	hit, err := st.UpdateTerminalRunIf(ctx, "on1", []string{model.RunRunning}, fields)
	if err != nil || !hit {
		t.Fatalf("终态写库: %v %v", hit, err)
	}
	if fields["preview_head"] != "FINAL-HEAD secret" {
		t.Fatalf("调用方的字段表不该被改成密文: %v", fields["preview_head"])
	}
	raw = rawColumns(t, st, "on1")
	if !strings.HasPrefix(raw.PreviewHead, "rmenc1:") || strings.Contains(raw.PreviewHead, "FINAL") || !strings.HasPrefix(raw.Cwd, "rmenc1:") {
		t.Fatalf("更新后的文本列应是密文: %+v", raw)
	}
	g, _ = st.GetTerminalRun(ctx, "on1")
	if g.State != model.RunSucceeded || g.PreviewHead != "FINAL-HEAD secret" || g.PreviewTail != "FINAL-TAIL secret" || g.Cwd != "/final/dir" {
		t.Fatalf("更新后读回 = %+v", g)
	}
	// 无条件更新路径也一样，并且 Go 字段名写法不会漏网。
	if ok, err := st.UpdateTerminalRun(ctx, "on1", map[string]any{"Description": "补写的说明"}); err != nil || !ok {
		t.Fatal(err)
	}
	if raw := rawColumns(t, st, "on1"); !strings.HasPrefix(raw.Description, "rmenc1:") || strings.Contains(raw.Description, "补写") {
		t.Fatalf("用 Go 字段名更新的文本列也必须加密: %q", raw.Description)
	}
	if g, _ := st.GetTerminalRun(ctx, "on1"); g.Description != "补写的说明" {
		t.Fatalf("读回说明 = %q", g.Description)
	}
	// 元数据列不加密（列表、过滤、统计靠它们）。
	if g.Target != "hostA" || g.ThreadKey != "t1" || g.CredentialName != "tok" {
		t.Fatalf("元数据列应保持明文: %+v", g)
	}
}

func TestRunTextCryptoMixedOldAndNewRows(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	if err := st.CreateTerminalRun(ctx, fullRun("old1")); err != nil { // 保护器还没装：明文行
		t.Fatal(err)
	}
	st.SetRunTextCrypto(testKeeper(t, true, nil))
	if err := st.CreateTerminalRun(ctx, fullRun("new1")); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListTerminalRuns(ctx, RunFilter{})
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for _, r := range list {
		if r.Command != "curl -sS https://internal.example/deploy?stage=prod" || r.PreviewTail != "TAIL-OUTPUT done" {
			t.Errorf("%s 新旧行混在一页里都应读到明文: %+v", r.RunID, r)
		}
	}
	u, err := st.TerminalRunUsage(ctx)
	if err != nil || u.Total != 2 || u.Sealed != 1 || u.Active != 2 || u.Oldest == nil {
		t.Fatalf("占用 = %+v, %v", u, err)
	}
}

func TestRunTextCryptoTamperMoveAndMissingKey(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	seed := make([]byte, 32)
	_, _ = rand.Read(seed)
	st.SetRunTextCrypto(testKeeper(t, true, seed))
	for _, id := range []string{"a", "b"} {
		if err := st.CreateTerminalRun(ctx, fullRun(id)); err != nil {
			t.Fatal(err)
		}
	}
	rawA, rawB := rawColumns(t, st, "a"), rawColumns(t, st, "b")

	expectPlaceholder := func(where string, got string) {
		t.Helper()
		if got != RunTextUndecryptable {
			t.Errorf("%s: 解不开时应显示占位文案，实际 %q", where, got)
		}
		if strings.Contains(got, "rmenc1:") {
			t.Errorf("%s: 绝不能把密文当明文给出去: %q", where, got)
		}
	}

	// 篡改：翻一个字符。
	tampered := rawA.Command[:len(rawA.Command)-2] + "xx"
	setRaw(t, st, "a", "command", tampered)
	g, _ := st.GetTerminalRun(ctx, "a")
	expectPlaceholder("篡改", g.Command)
	if g.PreviewHead != "HEAD-OUTPUT line one\nline two" {
		t.Errorf("别的列不受影响: %q", g.PreviewHead)
	}

	// 搬行：把 b 的 command 密文放进 a。
	setRaw(t, st, "a", "command", rawB.Command)
	g, _ = st.GetTerminalRun(ctx, "a")
	expectPlaceholder("搬到别的行", g.Command)

	// 搬列：把 a 自己的 preview_head 密文放进 cwd。
	setRaw(t, st, "a", "cwd", rawA.PreviewHead)
	g, _ = st.GetTerminalRun(ctx, "a")
	expectPlaceholder("搬到别的列", g.Cwd)

	// 错钥：换成另一把种子。
	st.SetRunTextCrypto(testKeeper(t, true, nil))
	g, _ = st.GetTerminalRun(ctx, "b")
	expectPlaceholder("错钥 command", g.Command)
	expectPlaceholder("错钥 preview_tail", g.PreviewTail)
	list, _ := st.ListTerminalRuns(ctx, RunFilter{})
	for _, r := range list {
		expectPlaceholder("错钥 列表 "+r.RunID, r.PreviewHead)
	}

	// 没有保护器 / 没有密钥。
	st.SetRunTextCrypto(nil)
	g, _ = st.GetTerminalRun(ctx, "b")
	expectPlaceholder("没有保护器", g.Command)
	st.SetRunTextCrypto(recordkey.New(recordkey.Options{}))
	g, _ = st.GetTerminalRun(ctx, "b")
	expectPlaceholder("没有密钥", g.Command)
}

func TestRunTextCryptoSwitchOffStillReadsAndWritesPlain(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	seed := make([]byte, 32)
	_, _ = rand.Read(seed)
	st.SetRunTextCrypto(testKeeper(t, true, seed))
	if err := st.CreateTerminalRun(ctx, fullRun("s1")); err != nil {
		t.Fatal(err)
	}
	// 重启后把开关关掉（密钥还在）：旧密文照样读；新行回到明文。
	st.SetRunTextCrypto(testKeeper(t, false, seed))
	if g, _ := st.GetTerminalRun(ctx, "s1"); g.Command != "curl -sS https://internal.example/deploy?stage=prod" {
		t.Fatalf("开关关着也应读到旧密文的明文: %q", g.Command)
	}
	if err := st.CreateTerminalRun(ctx, fullRun("s2")); err != nil {
		t.Fatal(err)
	}
	if raw := rawColumns(t, st, "s2"); raw.Command != fullRun("s2").Command {
		t.Fatalf("开关关着时新行应是明文: %q", raw.Command)
	}
}

type failingCrypto struct{ calls int }

func (f *failingCrypto) Active() bool                     { return true }
func (f *failingCrypto) Seal(_, _ string) (string, error) { f.calls++; return "", errors.New("boom") }
func (f *failingCrypto) Open(_, _ string) (string, error) { return "", errors.New("boom") }

func TestRunTextCryptoSealFailureKeepsPlaintextAndDoesNotBlock(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	fc := &failingCrypto{}
	st.SetRunTextCrypto(fc)
	r := fullRun("f1")
	if err := st.CreateTerminalRun(ctx, r); err != nil {
		t.Fatalf("加密失败不该阻断写入: %v", err)
	}
	if fc.calls == 0 {
		t.Fatal("应当尝试过加密")
	}
	if raw := rawColumns(t, st, "f1"); raw.Command != r.Command || raw.PreviewTail != r.PreviewTail {
		t.Fatalf("加密失败时应退回明文: %+v", raw)
	}
	if hit, err := st.UpdateTerminalRunIf(ctx, "f1", []string{model.RunRunning}, map[string]any{"state": model.RunFailed, "preview_head": "x-head"}); err != nil || !hit {
		t.Fatalf("更新也不该被阻断: %v %v", hit, err)
	}
	if g, _ := st.GetTerminalRun(ctx, "f1"); g.PreviewHead != "x-head" || g.State != model.RunFailed {
		t.Fatalf("读回 = %+v", g)
	}
}

func TestPruneTerminalRunsOverCap(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	base := time.Now().Add(-time.Hour)
	mk := func(id, state string, ended bool) {
		r := sampleRun(id, "t", "hostA", state)
		r.CreatedAt = base
		if ended {
			at := base.Add(time.Minute)
			r.EndedAt = &at
		}
		if err := st.CreateTerminalRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"e1", "e2", "e3", "e4", "e5"} {
		mk(id, model.RunSucceeded, true)
	}
	mk("r1", model.RunRunning, false)
	mk("r2", model.RunAwaitingApproval, false)

	if n, err := st.PruneTerminalRunsOverCap(ctx, 0); err != nil || n != 0 {
		t.Fatalf("0 = 不限: %d %v", n, err)
	}
	if n, err := st.PruneTerminalRunsOverCap(ctx, 7); err != nil || n != 0 {
		t.Fatalf("正好等于上限不删: %d %v", n, err)
	}
	n, err := st.PruneTerminalRunsOverCap(ctx, 4)
	if err != nil || n != 3 {
		t.Fatalf("总数 7 > 4，应删最旧的 3 条已结束: %d %v", n, err)
	}
	left, _ := st.ListTerminalRuns(ctx, RunFilter{Limit: 100})
	ids := map[string]bool{}
	for _, r := range left {
		ids[r.RunID] = true
	}
	for _, want := range []string{"e4", "e5", "r1", "r2"} {
		if !ids[want] {
			t.Errorf("%s 应保留: %v", want, ids)
		}
	}
	if ids["e1"] || ids["e2"] || ids["e3"] {
		t.Errorf("最旧的已结束记录应被删: %v", ids)
	}
	// 上限比进行中的还少：只删已结束的，进行中的永远留着。
	n, err = st.PruneTerminalRunsOverCap(ctx, 1)
	if err != nil || n != 2 {
		t.Fatalf("只剩 2 条已结束可删: %d %v", n, err)
	}
	left, _ = st.ListTerminalRuns(ctx, RunFilter{Limit: 100})
	if len(left) != 2 || (left[0].RunID != "r2" && left[0].RunID != "r1") {
		t.Fatalf("进行中与待批准的不能删: %+v", left)
	}
}

func TestTerminalRunUsageEmptyAndOldest(t *testing.T) {
	ctx := context.Background()
	st := newMemStore(t)
	u, err := st.TerminalRunUsage(ctx)
	if err != nil || u.Total != 0 || u.Oldest != nil || u.Sealed != 0 {
		t.Fatalf("空库占用 = %+v, %v", u, err)
	}
	older := sampleRun("o", "t", "hostA", model.RunSucceeded)
	older.CreatedAt = time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	newer := sampleRun("n", "t", "hostA", model.RunSucceeded)
	newer.CreatedAt = time.Now().Add(-time.Hour)
	for _, r := range []*model.TerminalRun{newer, older} {
		if err := st.CreateTerminalRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	u, err = st.TerminalRunUsage(ctx)
	if err != nil || u.Total != 2 || u.Active != 0 || u.Oldest == nil || !u.Oldest.Equal(older.CreatedAt) {
		t.Fatalf("占用 = %+v (最早应是 %v), %v", u, older.CreatedAt, err)
	}
}
