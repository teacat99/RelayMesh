package cli

import (
	"strings"
	"testing"
)

// 升级时没给 --data-dir：服务读的是单元里写明的那个目录，所以同意文件、守护进程的套接字都要以它为准（#349）。
// systemdUnitDataDir 是 systemdQuote 的逆运算：装服务时写进 ExecStart 的 --data-dir，原样读回来。

func TestSystemdUnitDataDirRoundTripsWhateverInstallWrote(t *testing.T) {
	skipOnWindows(t, "systemd 单元里写的是 POSIX 路径，这个函数只在 Linux 上用")
	for _, dir := range []string{
		"/var/lib/rmh-ui",
		"/data/my dir",
		`/data/quo"te`,
		"/data/100%",
		"/data/$HOME",
		`/data/back\slash`,
		"/data/中文 目录",
		"/data/it's",
	} {
		argv := []string{"/usr/local/bin/relaymesh-agent", "run", "--server", "https://relay.example.com", "--pin", "sha256:" + strings.Repeat("ab", 32), "--data-dir", dir}
		for _, userScope := range []bool{false, true} {
			unit, err := renderSystemdAgentUnit(argv, userScope)
			if err != nil {
				t.Fatal(err)
			}
			if got := systemdUnitDataDir(unit); got != dir {
				t.Errorf("目录 %q（用户级 %v）读回来是 %q\n%s", dir, userScope, got, unit)
			}
		}
	}
}

func TestSystemdUnitDataDirEdgeCases(t *testing.T) {
	skipOnWindows(t, "systemd 单元里写的是 POSIX 路径，这个函数只在 Linux 上用")
	unit := func(execStart string) string {
		return "[Unit]\nDescription=x\n\n[Service]\nType=simple\nExecStart=" + execStart + "\nRestart=always\n"
	}
	for name, tc := range map[string]struct{ unit, want string }{
		"没有 --data-dir（默认安装）":           {unit("/usr/local/bin/relaymesh-agent run --server https://x"), ""},
		"等号写法":                          {unit("/usr/local/bin/relaymesh-agent run --data-dir=/srv/agent --server https://x"), "/srv/agent"},
		"--data-dir 是最后一个且没有值":          {unit("/usr/local/bin/relaymesh-agent run --data-dir"), ""},
		"相对路径不采信":                       {unit("/usr/local/bin/relaymesh-agent run --data-dir ./data"), ""},
		"空值":                            {unit(`/usr/local/bin/relaymesh-agent run --data-dir ""`), ""},
		"别的 % 说明符没法求值，宁可不猜":             {unit("/usr/local/bin/relaymesh-agent run --data-dir %h/agent"), ""},
		"$ 变量没法求值，宁可不猜":                 {unit("/usr/local/bin/relaymesh-agent run --data-dir $DATA"), ""},
		"没闭合的引号":                        {unit(`/usr/local/bin/relaymesh-agent run --data-dir "/srv/agent`), ""},
		"引号外的反斜杠":                       {unit(`/usr/local/bin/relaymesh-agent run --data-dir /srv/a\ b`), ""},
		"只看第一条 ExecStart":               {"[Service]\nExecStart=/bin/true\nExecStart=/usr/local/bin/relaymesh-agent run --data-dir /srv/agent\n", ""},
		"别的指令里的 --data-dir 不算":          {"[Service]\nExecStartPre=/bin/x --data-dir /srv/pre\nExecStart=/usr/local/bin/relaymesh-agent run\n", ""},
		"单引号":                           {unit(`/usr/local/bin/relaymesh-agent run --data-dir '/srv/my agent'`), "/srv/my agent"},
		"空单元":                           {"", ""},
		"launchd 的 plist 不是 systemd 单元": {"<?xml version=\"1.0\"?><plist><dict><key>ProgramArguments</key><array><string>--data-dir</string><string>/x</string></array></dict></plist>", ""},
	} {
		if got := systemdUnitDataDir(tc.unit); got != tc.want {
			t.Errorf("%s：得到 %q，期望 %q", name, got, tc.want)
		}
	}
}
