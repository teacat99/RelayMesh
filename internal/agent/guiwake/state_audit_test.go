package guiwake

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// ---- 幂等表 ----

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)} }
func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestState_BeginRegistersOnceAndFinishPinsTheResult(t *testing.T) {
	dir := t.TempDir()
	clk := newFakeClock()
	s := newStateStore(dir, clk.now)

	prev, started, err := s.begin("key-1", termproto.GuiOpResume)
	if err != nil || !started || prev != nil {
		t.Fatalf("第一次应当登记成功：%v %v %v", prev, started, err)
	}
	prev, started, err = s.begin("key-1", termproto.GuiOpResume)
	if err != nil || started || prev == nil || prev.Done || prev.Op != termproto.GuiOpResume {
		t.Fatalf("第二次应当拿到「已开始、未完成」的旧条目：%+v %v %v", prev, started, err)
	}

	s.finish("key-1", termproto.GuiRes{Outcome: termproto.GuiOutcomeSent, Conv: idA, Evidence: []string{"a"},
		Probe: &termproto.GuiProbe{Reachable: true, Browser: "Chrome"}})
	prev, started, _ = s.begin("key-1", termproto.GuiOpResume)
	if started || prev == nil || !prev.Done || prev.Res == nil || prev.Res.Outcome != termproto.GuiOutcomeSent || prev.Res.Conv != idA {
		t.Fatalf("完成后应当拿到存下来的结果：%+v", prev)
	}
	if prev.Res.Probe != nil {
		t.Fatal("存下来的结果不应带 Probe（体积小、也不必重放）")
	}
	// 另一个键互不影响
	if _, started, _ := s.begin("key-2", termproto.GuiOpNew); !started {
		t.Fatal("不同的键应当各自登记")
	}
}

func TestState_SurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	clk := newFakeClock()
	a := newStateStore(dir, clk.now)
	if _, started, _ := a.begin("k", termproto.GuiOpNew); !started {
		t.Fatal("应当登记成功")
	}
	a.finish("k", termproto.GuiRes{Outcome: termproto.GuiOutcomeUnknown, Code: termproto.GuiErrTimeout})

	b := newStateStore(dir, clk.now) // 新进程
	prev, started, _ := b.begin("k", termproto.GuiOpNew)
	if started || prev == nil || !prev.Done || prev.Res.Code != termproto.GuiErrTimeout {
		t.Fatalf("重启之后同一个键不能再动手，且应当拿到原结果：%+v %v", prev, started)
	}
}

func TestState_EntriesExpireAfterTheTTL(t *testing.T) {
	dir := t.TempDir()
	clk := newFakeClock()
	s := newStateStore(dir, clk.now)
	if _, started, _ := s.begin("k", termproto.GuiOpResume); !started {
		t.Fatal("应当登记成功")
	}
	clk.advance(stateTTL - time.Second)
	if _, started, _ := s.begin("k", termproto.GuiOpResume); started {
		t.Fatal("TTL 之内，同一个键不能再动手")
	}
	clk.advance(2 * time.Second) // 现在距登记已经 TTL+1 秒
	if _, started, _ := s.begin("k", termproto.GuiOpResume); !started {
		t.Fatal("超过 TTL 的条目应当被忘记")
	}
}

func TestState_KeepsAtMostTheNewest200(t *testing.T) {
	dir := t.TempDir()
	clk := newFakeClock()
	s := newStateStore(dir, clk.now)
	for i := 0; i < stateMax+50; i++ {
		if _, started, err := s.begin(fmt.Sprintf("key-%03d", i), termproto.GuiOpResume); !started || err != nil {
			t.Fatalf("第 %d 个：%v %v", i, started, err)
		}
	}
	var f stateFile
	raw, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Entries) != stateMax || f.Entries[0].Idem != "key-050" || f.Entries[stateMax-1].Idem != "key-249" {
		t.Fatalf("应当只留最新的 %d 条：len=%d first=%s last=%s", stateMax, len(f.Entries), f.Entries[0].Idem, f.Entries[len(f.Entries)-1].Idem)
	}
}

func TestState_DamagedOrOversizedFilesAreTreatedAsEmpty(t *testing.T) {
	cases := map[string]string{
		"不是 JSON": "not json at all",
		"空文件":     "",
		"类型不对":    `{"v":1,"entries":"x"}`,
		"过大": `{"v":1,"entries":[{"idem":"k","op":"resume","at":` + fmt.Sprint(newFakeClock().now().Unix()) +
			`,"done":true}],"pad":"` + strings.Repeat("a", 4<<20) + `"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, stateFileName), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			s := newStateStore(dir, newFakeClock().now)
			if _, started, err := s.begin("k", termproto.GuiOpResume); !started || err != nil {
				t.Fatalf("损坏的文件应当当作空表继续工作：%v %v", started, err)
			}
			var f stateFile
			raw, _ := os.ReadFile(filepath.Join(dir, stateFileName))
			if json.Unmarshal(raw, &f) != nil || len(f.Entries) != 1 {
				t.Fatalf("下一次写入应当把文件修好：%s", raw)
			}
		})
	}
}

func TestState_EntriesWithoutAKeyAreDropped(t *testing.T) {
	dir := t.TempDir()
	clk := newFakeClock()
	body := fmt.Sprintf(`{"v":1,"entries":[{"idem":"","op":"resume","at":%d,"done":true}]}`, clk.now().Unix())
	if err := os.WriteFile(filepath.Join(dir, stateFileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newStateStore(dir, clk.now)
	if _, started, _ := s.begin("", termproto.GuiOpResume); !started {
		t.Fatal("没有键的条目不应被当作命中")
	}
}

func TestState_AWriteFailureIsReportedAndNothingIsRegistered(t *testing.T) {
	dir := t.TempDir()
	// 让状态文件的位置是一个非空目录：临时文件写得出来，但改名覆盖不了它
	blocker := filepath.Join(dir, stateFileName)
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := newStateStore(dir, newFakeClock().now)
	prev, started, err := s.begin("k", termproto.GuiOpResume)
	if err == nil || !errors.Is(err, errStateWrite) || started || prev != nil {
		t.Fatalf("写不进去时必须报错并且不算登记成功：%v %v %v", prev, started, err)
	}
	// 失败的写入不应留下临时文件
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("留下了临时文件 %s", e.Name())
		}
	}
}

func TestState_FinishForAnUnknownKeyChangesNothing(t *testing.T) {
	dir := t.TempDir()
	s := newStateStore(dir, newFakeClock().now)
	s.finish("never-begun", termproto.GuiRes{Outcome: termproto.GuiOutcomeSent})
	if _, err := os.Stat(filepath.Join(dir, stateFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("不应凭空建出状态文件：%v", err)
	}
}

func TestState_FileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上的权限位语义不同")
	}
	dir := t.TempDir()
	s := newStateStore(dir, newFakeClock().now)
	if _, _, err := s.begin("k", termproto.GuiOpResume); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dir, stateFileName))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("权限=%v，应为 0600", st.Mode().Perm())
	}
}

func TestState_ConcurrentBeginsOfTheSameKeyStartExactlyOne(t *testing.T) {
	dir := t.TempDir()
	s := newStateStore(dir, newFakeClock().now)
	var wg sync.WaitGroup
	var mu sync.Mutex
	starts := 0
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, started, err := s.begin("same", termproto.GuiOpResume); err == nil && started {
				mu.Lock()
				starts++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if starts != 1 {
		t.Fatalf("同一个键并发登记，只应有一个成功，得到 %d 个", starts)
	}
}

// ---- 审计日志 ----

func readLog(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, auditFileName))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAudit_RecordsLengthAndFingerprintNeverTheText(t *testing.T) {
	dir := t.TempDir()
	a := newAuditLog(dir)
	text := "密码是 hunter2，请勿记录这一段"
	err := a.write(auditEntry{At: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC), Idem: "idem-1", Op: "resume", Conv: idA, Text: text,
		Outcome: "sent", Code: "", Ms: 1234})
	if err != nil {
		t.Fatal(err)
	}
	log := readLog(t, dir)
	sum := sha256.Sum256([]byte(text))
	for _, want := range []string{
		"2026-10-30T12:00:00Z", "idem=idem-1", "op=resume", "conv=11111111 ", fmt.Sprintf("text_len=%d", utf8.RuneCountInString(text)),
		"text_sha=" + hex.EncodeToString(sum[:])[:8], "outcome=sent", "code=- ", "ms=1234",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("审计行缺少 %q：%s", want, log)
		}
	}
	for _, banned := range []string{"hunter2", "密码", "请勿记录", "1111-4111", idA} {
		if strings.Contains(log, banned) {
			t.Errorf("审计行不应包含 %q：%s", banned, log)
		}
	}
	if strings.Count(log, "\n") != 1 {
		t.Fatalf("一次动作应当恰好一行：%q", log)
	}
}

func TestAudit_FieldsAreSanitizedSoALineCannotBeForged(t *testing.T) {
	dir := t.TempDir()
	a := newAuditLog(dir)
	_ = a.write(auditEntry{At: time.Now(), Idem: "a b\nidem=evil", Op: "resume\noutcome=sent", Conv: "../../etc/passwd",
		Outcome: "ok\n2026-01-01T00:00:00Z idem=x", Code: "x y"})
	log := readLog(t, dir)
	if strings.Count(log, "\n") != 1 {
		t.Fatalf("不能被注入出第二行：%q", log)
	}
	if strings.Count(log, "idem=") != 1 || strings.Count(log, "outcome=") != 1 {
		t.Fatalf("不能被注入出多余的字段：%q", log)
	}
	if !strings.Contains(log, "conv=- ") {
		t.Fatalf("非法的会话编号应当写成 -：%q", log)
	}
}

func TestAudit_EmptyFieldsBecomeADash(t *testing.T) {
	dir := t.TempDir()
	_ = newAuditLog(dir).write(auditEntry{At: time.Now()})
	log := readLog(t, dir)
	for _, want := range []string{"idem=- ", "op=- ", "conv=- ", "text_len=0 ", "outcome=- ", "code=- "} {
		if !strings.Contains(log, want) {
			t.Errorf("缺少 %q：%s", want, log)
		}
	}
}

func TestAudit_LongTokensAreCapped(t *testing.T) {
	dir := t.TempDir()
	_ = newAuditLog(dir).write(auditEntry{At: time.Now(), Idem: strings.Repeat("k", 500)})
	log := readLog(t, dir)
	if !strings.Contains(log, "idem="+strings.Repeat("k", 40)+" ") {
		t.Fatalf("幂等键应当截到 40 个字符：%s", log)
	}
}

func TestShortConv(t *testing.T) {
	cases := map[string]string{
		idA:                                      "11111111",
		"ABCDEF12-aaaa-bbbb-cccc-dddddddddddd":   "ABCDEF12",
		"1234567":                                "-",
		"":                                       "-",
		"1234567g-0000-0000-0000-000000000000":   "-",
		"../../etc/passwd":                       "-",
		"12345678":                               "12345678",
		"conv-id-with-text-that-is-not-hex-form": "-",
	}
	for in, want := range cases {
		if got := shortConv(in); got != want {
			t.Errorf("shortConv(%q)=%q，想要 %q", in, got, want)
		}
	}
}

func TestAudit_AppendsAndStaysWellFormedUnderConcurrency(t *testing.T) {
	dir := t.TempDir()
	a := newAuditLog(dir)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = a.write(auditEntry{At: time.Now(), Idem: fmt.Sprintf("i%02d", i), Op: "probe", Outcome: "read"})
		}(i)
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSuffix(readLog(t, dir), "\n"), "\n")
	if len(lines) != 40 {
		t.Fatalf("应当有 40 行，得到 %d", len(lines))
	}
	for _, l := range lines {
		if !strings.Contains(l, " op=probe ") || !strings.HasSuffix(l, " ms=0") {
			t.Fatalf("有一行被写坏了：%q", l)
		}
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(filepath.Join(dir, auditFileName))
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("权限=%v，应为 0600", st.Mode().Perm())
		}
	}
}

func TestAudit_RotatesAtOneMiB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, auditFileName)
	if err := os.WriteFile(path, []byte(strings.Repeat("x", auditMaxBytes)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".1", []byte("older generation"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := newAuditLog(dir).write(auditEntry{At: time.Now(), Idem: "after-rotation", Op: "probe"}); err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(path + ".1")
	if len(old) != auditMaxBytes {
		t.Fatalf("旧日志应当改名为 .1（并覆盖更早的一份），得到 %d 字节", len(old))
	}
	cur := readLog(t, dir)
	if strings.Count(cur, "\n") != 1 || !strings.Contains(cur, "idem=after-rotation") {
		t.Fatalf("新日志应当只有刚写的一行：%q", cur)
	}
	// 没到上限就不轮转
	if err := newAuditLog(dir).write(auditEntry{At: time.Now(), Idem: "second"}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(readLog(t, dir), "\n") != 2 {
		t.Fatal("没到上限时应当继续追加")
	}
}

func TestAudit_AWriteFailureIsReturnedNotPanicked(t *testing.T) {
	dir := t.TempDir()
	// 日志的位置是个目录：打不开，write 返回错误，由调用方决定是否忽略（Do 里忽略，不影响动作结果）
	if err := os.Mkdir(filepath.Join(dir, auditFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := newAuditLog(dir).write(auditEntry{At: time.Now()}); err == nil {
		t.Fatal("应当返回错误")
	}
}
