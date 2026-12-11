//go:build !windows

package supervise

// 清单里写的是 POSIX 绝对路径与权限位（0600 / 0700）：Windows 的 filepath.IsAbs 不认 /usr/... 这样的路径、文件也没有权限位。
// 看护本身只在 Linux 上实现（其它系统的运行时一律返回「不支持」，macOS 有 launchd、Windows 有计划任务），所以这批用例不在 Windows 上跑。

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func goodManifest() Manifest {
	return Manifest{
		Version:  ManifestVersion,
		Name:     NameAgent,
		Argv:     []string{"/usr/local/bin/relaymesh-agent", "run", "--server", "https://hub.example"},
		DataDir:  "/home/deck/.relaymesh",
		StateDir: "/home/deck/.local/state/relaymesh",
	}
}

func TestManifestValidate(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*Manifest)
		want string // 空 = 应当通过；否则是错误信息里应包含的片段
	}{
		{"合法", func(*Manifest) {}, ""},
		{"数据目录可以为空", func(m *Manifest) { m.DataDir = "" }, ""},
		{"守护进程名合法", func(m *Manifest) { m.Name = NameHolder }, ""},
		{"版本不认识", func(m *Manifest) { m.Version = ManifestVersion + 1 }, "版本"},
		{"版本为零", func(m *Manifest) { m.Version = 0 }, "版本"},
		{"服务名为空", func(m *Manifest) { m.Name = "" }, "服务名"},
		{"服务名大写", func(m *Manifest) { m.Name = "Agent" }, "服务名"},
		{"服务名想跳目录", func(m *Manifest) { m.Name = "../evil" }, "服务名"},
		{"服务名含斜杠", func(m *Manifest) { m.Name = "a/b" }, "服务名"},
		{"服务名数字开头", func(m *Manifest) { m.Name = "1agent" }, "服务名"},
		{"服务名恰好 32 个字符", func(m *Manifest) { m.Name = "a" + strings.Repeat("b", 31) }, ""},
		{"服务名 33 个字符", func(m *Manifest) { m.Name = "a" + strings.Repeat("b", 32) }, "服务名"},
		{"命令行为空", func(m *Manifest) { m.Argv = nil }, "命令行"},
		{"可执行文件不是绝对路径", func(m *Manifest) { m.Argv[0] = "relaymesh-agent" }, "绝对路径"},
		{"可执行文件是相对路径", func(m *Manifest) { m.Argv[0] = "./relaymesh-agent" }, "绝对路径"},
		{"参数里有空字符", func(m *Manifest) { m.Argv[1] = "ru\x00n" }, "空字符"},
		{"状态目录不是绝对路径", func(m *Manifest) { m.StateDir = "state" }, "状态目录"},
		{"状态目录为空", func(m *Manifest) { m.StateDir = "" }, "状态目录"},
		{"数据目录不是绝对路径", func(m *Manifest) { m.DataDir = "data" }, "数据目录"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := goodManifest()
			c.mut(&m)
			err := m.Validate()
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("应当通过，却报错：%v", err)
			case c.want != "" && err == nil:
				t.Fatalf("应当报错（含 %q），却通过了", c.want)
			case c.want != "" && !strings.Contains(err.Error(), c.want):
				t.Fatalf("错误信息应含 %q，实际：%v", c.want, err)
			}
		})
	}
}

func TestManifestMarshalParseRoundTrip(t *testing.T) {
	m := goodManifest()
	// 路径里的斜杠、中文与 HTML 敏感字符都要原样出现在文件里：升级流程按路径文本在清单里查找可执行文件。
	m.Argv = append(m.Argv, "--note=中文 路径<a>&b", "--url=https://hub.example/a?b=c&d=e")
	data, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"/usr/local/bin/relaymesh-agent", "中文 路径<a>&b", "a?b=c&d=e"} {
		if !strings.Contains(text, want) {
			t.Errorf("清单里应原样含有 %q：\n%s", want, text)
		}
	}
	if strings.Contains(text, `\u003c`) || strings.Contains(text, `\u0026`) {
		t.Errorf("不应对 < > & 做 HTML 转义：\n%s", text)
	}
	if !strings.HasSuffix(text, "\n") {
		t.Errorf("清单应以换行结尾")
	}
	back, err := ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, m) {
		t.Fatalf("往返之后不一致：\n%+v\n%+v", back, m)
	}
}

func TestManifestMarshalRefusesInvalid(t *testing.T) {
	m := goodManifest()
	m.Argv = nil
	if _, err := m.Marshal(); err == nil {
		t.Fatal("非法清单不该能被写出去")
	}
}

func TestParseManifestRejectsJunk(t *testing.T) {
	good, err := goodManifest().Marshal()
	if err != nil {
		t.Fatal(err)
	}
	withExtra := strings.Replace(string(good), `"name"`, `"extra": 1, "name"`, 1)
	cases := []struct{ name, in, want string }{
		{"不是 JSON", "not json", "JSON"},
		{"空内容", "", "JSON"},
		{"多了不认识的字段", withExtra, "extra"},
		{"字段合法但内容不合法", `{"version":1,"name":"agent","argv":["rel"],"state_dir":"/x"}`, "绝对路径"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(c.in))
			if err == nil {
				t.Fatal("应当报错")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("错误信息应含 %q，实际：%v", c.want, err)
			}
		})
	}
}

func TestReadManifest(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadManifest(filepath.Join(dir, "missing.json")); !os.IsNotExist(err) {
		t.Fatalf("文件不存在应返回 not-exist 错误，实际：%v", err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(bad); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("坏清单的错误信息应带上文件路径，实际：%v", err)
	}
	data, _ := goodManifest().Marshal()
	ok := filepath.Join(dir, "ok.json")
	if err := os.WriteFile(ok, data, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := ReadManifest(ok)
	if err != nil || m.Name != NameAgent {
		t.Fatalf("读取失败：%+v %v", m, err)
	}
}

func TestRefPathsAndValidate(t *testing.T) {
	ref := goodManifest().Ref()
	if ref.Name != NameAgent || ref.StateDir != "/home/deck/.local/state/relaymesh" {
		t.Fatalf("Ref 不对：%+v", ref)
	}
	if err := ref.Validate(); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, p := range ref.Paths() {
		if filepath.Dir(p) != ref.StateDir && filepath.Dir(p) != filepath.Clean(ref.StateDir) {
			t.Errorf("%s 不在状态目录里", p)
		}
		if seen[p] {
			t.Errorf("路径重复：%s", p)
		}
		seen[p] = true
	}
	if len(seen) != 8 {
		t.Errorf("应列出 8 个文件（锁、状态、子进程记录、启动报错、日志、轮转日志、升级器请求、升级器记录），实际 %d 个", len(seen))
	}
	if !seen[ref.StartErrPath()] {
		t.Errorf("启动报错文件 %s 应在清理清单里（否则卸载会留下它）", ref.StartErrPath())
	}
	for _, p := range []string{ref.RequestPath(), ref.UpdaterPath()} {
		if !seen[p] {
			t.Errorf("升级器通道的文件 %s 应在清理清单里（否则卸载会留下它，#359）", p)
		}
	}
	// 不同服务名互不相干。
	other := Ref{Name: NameHolder, StateDir: ref.StateDir}
	for _, p := range other.Paths() {
		if seen[p] {
			t.Errorf("agent 与 holder 的文件不应重叠：%s", p)
		}
	}
	for _, bad := range []Ref{{Name: "../x", StateDir: "/a"}, {Name: "agent", StateDir: "rel"}, {}} {
		if bad.Validate() == nil {
			t.Errorf("%+v 应当不合法", bad)
		}
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	path := filepath.Join(dir, "f.json")
	if err := writeFileAtomic(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "two" {
		t.Fatalf("内容不对：%q %v", got, err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("权限应为 0600，实际 %v", st.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("目录里不应留下临时文件：%v", entries)
	}
}
