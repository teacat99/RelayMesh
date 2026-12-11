package supervise

import (
	"reflect"
	"strings"
	"testing"
)

func TestChildEnv(t *testing.T) {
	agentArgv := []string{"/usr/local/bin/relaymesh-agent", "run", "--server", "https://hub.example"}
	base := []string{"PATH=/usr/bin", "HOME=/root"}
	with := func(extra ...string) []string { return append(append([]string(nil), base...), extra...) }

	cases := []struct {
		name     string
		environ  []string
		argv     []string
		dataDir  string
		wantEnv  []string // nil：不用改，子进程照常继承
		wantNote []string // 日志说明里必须出现的片段；nil：不说话
	}{
		{
			name:    "清单没写数据目录：什么也不动",
			environ: base, argv: agentArgv, dataDir: "",
		},
		{
			name:    "环境里没有：补上清单里的数据目录",
			environ: base, argv: agentArgv, dataDir: "/var/lib/relaymesh-agent",
			wantEnv:  with(DataDirEnv + "=/var/lib/relaymesh-agent"),
			wantNote: []string{"数据目录按清单设为 /var/lib/relaymesh-agent", DataDirEnv},
		},
		{
			name:    "环境里是空值：当作没设，补上；追加在最后，同名的空项挡不住它",
			environ: with(DataDirEnv + "="), argv: agentArgv, dataDir: "/d",
			wantEnv:  with(DataDirEnv+"=", DataDirEnv+"=/d"),
			wantNote: []string{"数据目录按清单设为 /d"},
		},
		{
			name:    "环境里同名出现多次，最后一次是空的：补上",
			environ: with(DataDirEnv+"=/a", DataDirEnv+"="), argv: agentArgv, dataDir: "/d",
			wantEnv:  with(DataDirEnv+"=/a", DataDirEnv+"=", DataDirEnv+"=/d"),
			wantNote: []string{"/d"},
		},
		{
			name:    "环境里已经是清单里的值：不动，也不说",
			environ: with(DataDirEnv + "=/d"), argv: agentArgv, dataDir: "/d",
		},
		{
			name:    "写法不同但是同一个目录（多一个斜杠、多一个点）：算一样",
			environ: with(DataDirEnv + "=/d/./sub/.."), argv: agentArgv, dataDir: "/d/",
		},
		{
			name:    "同名出现多次，最后一次与清单一致：不动",
			environ: with(DataDirEnv+"=/a", DataDirEnv+"=/d"), argv: agentArgv, dataDir: "/d",
		},
		{
			name:    "环境里是另一个目录：启动者的明确选择，不覆盖，但要在日志里说一声",
			environ: with(DataDirEnv + "=/explicit"), argv: agentArgv, dataDir: "/d",
			wantNote: []string{DataDirEnv, "/explicit", "/d", "按环境变量走"},
		},
		{
			name:    "命令行里写了 --data-dir X：命令行优先，不动，也不说",
			environ: base, argv: append(append([]string(nil), agentArgv...), "--data-dir", "/x"), dataDir: "/d",
		},
		{
			name:    "命令行里写了 --data-dir=X",
			environ: base, argv: append(append([]string(nil), agentArgv...), "--data-dir=/x"), dataDir: "/d",
		},
		{
			name:    "命令行里写了 -data-dir X（flag 包认单横线）",
			environ: base, argv: append(append([]string(nil), agentArgv...), "-data-dir", "/x"), dataDir: "/d",
		},
		{
			name:    "命令行里写了 -data-dir=X",
			environ: base, argv: append(append([]string(nil), agentArgv...), "-data-dir=/x"), dataDir: "/d",
		},
		{
			name:    "名字只是以 --data-dir 开头的别的参数：不算",
			environ: base, argv: append(append([]string(nil), agentArgv...), "--data-directory", "/x"), dataDir: "/d",
			wantEnv:  with(DataDirEnv + "=/d"),
			wantNote: []string{"数据目录按清单设为 /d"},
		},
		{
			name:    "名字相近的环境变量不算：前缀不同、后缀不同、没有等号",
			environ: with("X"+DataDirEnv+"=/a", DataDirEnv+"_X=/b", DataDirEnv), argv: agentArgv, dataDir: "/d",
			wantEnv:  with("X"+DataDirEnv+"=/a", DataDirEnv+"_X=/b", DataDirEnv, DataDirEnv+"=/d"),
			wantNote: []string{"数据目录按清单设为 /d"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotEnv, gotNote := childEnv(c.environ, c.argv, c.dataDir)
			if !reflect.DeepEqual(gotEnv, c.wantEnv) {
				t.Errorf("env = %q，想要 %q", gotEnv, c.wantEnv)
			}
			if c.wantNote == nil && gotNote != "" {
				t.Errorf("本来不该有日志说明，实际：%q", gotNote)
			}
			for _, w := range c.wantNote {
				if !strings.Contains(gotNote, w) {
					t.Errorf("日志说明里应有 %q，实际：%q", w, gotNote)
				}
			}
			if c.wantNote != nil && gotNote == "" {
				t.Error("应当有日志说明")
			}
		})
	}
}

// 补一项时不能改调用者手里的切片：即使底层数组还有空位，也不能写进去。
func TestChildEnvDoesNotTouchCallersSlice(t *testing.T) {
	backing := make([]string, 2, 8)
	backing[0], backing[1] = "PATH=/usr/bin", "HOME=/root"
	environ := backing[:2]

	env, _ := childEnv(environ, []string{"/bin/agent"}, "/d")
	if len(env) != 3 || env[2] != DataDirEnv+"=/d" {
		t.Fatalf("env = %q", env)
	}
	if backing[:3][2] != "" {
		t.Errorf("不该写进调用者切片的底层数组：%q", backing[:3])
	}
	if len(environ) != 2 {
		t.Errorf("调用者的切片长度不该变：%d", len(environ))
	}
}

func TestLookupEnv(t *testing.T) {
	env := []string{"A=1", "B=", "A=2", "NOEQ", "C=x=y"}
	for key, want := range map[string]string{"A": "2", "B": "", "NOEQ": "", "C": "x=y", "MISSING": ""} {
		if got := lookupEnv(env, key); got != want {
			t.Errorf("lookupEnv(%q) = %q，想要 %q", key, got, want)
		}
	}
}
