package supervise

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseUpdaterRequest(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mk := func(v int, job string, at time.Time) []byte {
		data, _ := json.Marshal(UpdaterRequest{V: v, Job: job, At: at.Unix()})
		return data
	}
	long := strings.Repeat("a", 65)
	cases := []struct {
		name string
		data []byte
		want string // 空串表示应该通过，否则是错误里应出现的片段
	}{
		{"正常", mk(1, "job-1", now), ""},
		{"作业标识带点与下划线", mk(1, "a1b2.c3_d4-e5", now), ""},
		{"六十四位的作业标识", mk(1, long[:64], now), ""},
		{"恰好两分钟前", mk(1, "j", now.Add(-2*time.Minute)), ""},
		{"恰好三十秒后", mk(1, "j", now.Add(30*time.Second)), ""},
		{"超过两分钟前", mk(1, "j", now.Add(-2*time.Minute-time.Second)), "过期"},
		{"超过三十秒后", mk(1, "j", now.Add(31*time.Second)), "未来"},
		{"版本不认识", mk(2, "j", now), "版本"},
		{"版本为零", mk(0, "j", now), "版本"},
		{"作业标识为空", mk(1, "", now), "作业标识"},
		{"作业标识太长", mk(1, long, now), "作业标识"},
		{"作业标识含路径分隔符", mk(1, "../x", now), "作业标识"},
		{"作业标识含空格", mk(1, "a b", now), "作业标识"},
		{"作业标识以点开头", mk(1, ".hidden", now), "作业标识"},
		{"没有时间", []byte(`{"v":1,"job":"j"}`), "请求时间"},
		{"多余字段", []byte(`{"v":1,"job":"j","at":1800000000,"cmd":"rm -rf /"}`), "JSON"},
		{"不是 JSON", []byte("not json"), "JSON"},
		{"空文件", nil, "大小"},
		{"太大", []byte(strings.Repeat(" ", updaterRequestMaxSize+1)), "大小"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := ParseUpdaterRequest(c.data, now)
			if c.want == "" {
				if err != nil {
					t.Fatalf("应通过：%v", err)
				}
				if r.V != 1 || r.Job == "" {
					t.Errorf("解析结果不对：%+v", r)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("应报错且包含 %q：%v", c.want, err)
			}
		})
	}
}

// 请求文件的大小上限是 1 KiB：上限本身是协议的一部分（Agent 与看护都按它办事），测试里用字面值而不是常量，
// 常量被改动时才会被发现。
func TestParseUpdaterRequestSizeLimitIsOneKiB(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	base, _ := json.Marshal(UpdaterRequest{V: 1, Job: "job-1", At: now.Unix()})
	pad := func(n int) []byte { // 合法 JSON 后面补空白到 n 字节
		b := append([]byte(nil), base...)
		for len(b) < n {
			b = append(b, ' ')
		}
		return b
	}
	if _, err := ParseUpdaterRequest(pad(1024), now); err != nil {
		t.Errorf("恰好 1024 字节应被接受：%v", err)
	}
	if _, err := ParseUpdaterRequest(pad(1025), now); err == nil || !strings.Contains(err.Error(), "大小不对") {
		t.Errorf("1025 字节应以「大小不对」被拒绝：%v", err)
	}
	if _, err := ParseUpdaterRequest(pad(1<<20), now); err == nil {
		t.Error("1 MiB 的请求应被拒绝")
	}
	if _, err := ParseUpdaterRequest(nil, now); err == nil {
		t.Error("空请求应被拒绝")
	}
}

func TestWriteUpdaterRequestRoundTrip(t *testing.T) {
	ref := Ref{Name: NameAgent, StateDir: filepath.Join(t.TempDir(), "state")}
	now := time.Unix(1_800_000_000, 0)
	if err := WriteUpdaterRequest(ref, "job-9", now); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(ref.RequestPath())
	if err != nil {
		t.Fatal(err)
	}
	// Windows 没有 POSIX 权限位（统一报 0666），权限位只在其它系统上核对。
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Errorf("请求文件权限应为 0600：%v", info.Mode().Perm())
	}
	data, _ := os.ReadFile(ref.RequestPath())
	r, err := ParseUpdaterRequest(data, now)
	if err != nil || r.Job != "job-9" || r.At != now.Unix() {
		t.Fatalf("读回来应一致：%+v %v", r, err)
	}
	RemoveUpdaterRequest(ref)
	if _, err := os.Stat(ref.RequestPath()); !os.IsNotExist(err) {
		t.Errorf("应已删除：%v", err)
	}
	for _, bad := range []string{"", "../x", "a b", strings.Repeat("a", 65)} {
		if err := WriteUpdaterRequest(ref, bad, now); err == nil {
			t.Errorf("作业标识 %q 不该写得进去", bad)
		}
	}
}

func TestRefFromEnv(t *testing.T) {
	dir := t.TempDir()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if ref, ok := RefFromEnv(env(map[string]string{EnvName: NameAgent, EnvStateDir: dir})); !ok || ref.Name != NameAgent || ref.StateDir != dir {
		t.Errorf("两项都有应还原出标识：%+v %v", ref, ok)
	}
	for name, m := range map[string]map[string]string{
		"都没有":     {},
		"缺状态目录":   {EnvName: NameAgent},
		"缺服务名":    {EnvStateDir: dir},
		"状态目录是相对": {EnvName: NameAgent, EnvStateDir: "relative/dir"},
		"服务名不合法":  {EnvName: "../agent", EnvStateDir: dir},
	} {
		if ref, ok := RefFromEnv(env(m)); ok {
			t.Errorf("%s：不该还原出标识：%+v", name, ref)
		}
	}
}

func TestStateHasCapAndLegacyStateCompat(t *testing.T) {
	if (State{}).HasCap(CapUpdater) {
		t.Error("没有 Caps 的状态（旧看护）不该有任何能力")
	}
	if !(State{Caps: []string{"x", CapUpdater}}).HasCap(CapUpdater) {
		t.Error("亮了能力应认得")
	}
	if (State{Caps: []string{"x", "y"}}).HasCap(CapUpdater) {
		t.Error("亮的是别的能力，不能当成升级器能力（旧看护不认得 SIGUSR2，收到会直接退出）")
	}
	// 新状态文件交给「只认旧字段」的读者（旧程序）解析：多出来的键必须被忽略，不能报错。
	type legacy struct {
		Proto         int    `json:"proto"`
		Name          string `json:"name"`
		SupervisorPID int    `json:"supervisor_pid"`
		ChildPID      int    `json:"child_pid,omitempty"`
	}
	data, _ := json.Marshal(State{Proto: stateProto, Name: NameAgent, SupervisorPID: 7, ChildPID: 8, Caps: []string{CapUpdater}, UpdaterPID: 9, UpdaterLastExit: "x"})
	var old legacy
	if err := json.Unmarshal(data, &old); err != nil || old.SupervisorPID != 7 || old.ChildPID != 8 {
		t.Fatalf("旧读者应能读新状态：%+v %v", old, err)
	}
}

func TestRefPathsCoverUpdaterFiles(t *testing.T) {
	ref := Ref{Name: NameAgent, StateDir: filepath.Join(string(filepath.Separator), "x", "state")} // 路径分隔符跟着系统走
	if ref.RequestPath() != filepath.Join(ref.StateDir, "agent.updater-request") || ref.UpdaterPath() != filepath.Join(ref.StateDir, "agent.updater.json") {
		t.Errorf("文件名不对：%s %s", ref.RequestPath(), ref.UpdaterPath())
	}
	have := map[string]bool{}
	for _, p := range ref.Paths() {
		have[p] = true
	}
	for _, p := range []string{ref.RequestPath(), ref.UpdaterPath()} {
		if !have[p] {
			t.Errorf("卸载清理的文件清单里应有 %s", p)
		}
	}
}

func TestUpdaterHooksDefaults(t *testing.T) {
	var nilHooks *UpdaterHooks
	if nilHooks.grace() != defaultUpdaterGrace || nilHooks.maxRuntime() != defaultUpdaterMaxRuntime {
		t.Error("nil 钩子应取默认值")
	}
	h := &UpdaterHooks{Grace: time.Second, MaxRuntime: time.Hour}
	if h.grace() != time.Second || h.maxRuntime() != time.Hour {
		t.Error("设了值就用设的")
	}
	if defaultUpdaterMaxRuntime < 10*time.Minute {
		t.Error("升级器最长运行时间要明显大于它自己的上线等待与还原预算，否则会被看护中途杀掉")
	}
	// 钩子在、但字段是零值（或误写成负数）：同样取默认，不能变成「立刻到期」——那会让每个升级器一启动就被收拾掉。
	for _, h := range []*UpdaterHooks{{}, {Grace: -time.Second, MaxRuntime: -time.Second}} {
		if h.grace() != defaultUpdaterGrace || h.maxRuntime() != defaultUpdaterMaxRuntime {
			t.Errorf("零值 / 负值的字段应取默认：%+v → %v %v", *h, h.grace(), h.maxRuntime())
		}
	}
	// 默认的宽限要给一次升级的收尾留足时间（看护退出时先等升级器自己结束，而不是立刻打断它）。
	if defaultUpdaterGrace < 5*time.Second {
		t.Errorf("默认宽限太短：%v", defaultUpdaterGrace)
	}
}

func TestUpdaterRecordRoundTrip(t *testing.T) {
	ref := Ref{Name: NameAgent, StateDir: t.TempDir()}
	if _, ok := readUpdater(ref); ok {
		t.Fatal("还没写时读不到")
	}
	if err := writeUpdater(ref, childRecord{PID: 42, Start: 99, Argv0: "/bin/x"}); err != nil {
		t.Fatal(err)
	}
	c, ok := readUpdater(ref)
	if !ok || c.PID != 42 || c.Start != 99 || c.Argv0 != "/bin/x" {
		t.Fatalf("读回来应一致：%+v %v", c, ok)
	}
	removeUpdater(ref)
	if _, ok := readUpdater(ref); ok {
		t.Error("删除之后读不到")
	}
	if err := os.WriteFile(ref.UpdaterPath(), []byte(`{"pid":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readUpdater(ref); ok {
		t.Error("进程号无效的记录当作没有")
	}
}
