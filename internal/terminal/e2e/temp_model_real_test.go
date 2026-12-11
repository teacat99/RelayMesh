//go:build e2e && !windows

package e2e

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teacat99/RelayMesh/v2/internal/terminal"
)

// 临时身份（run --temp）的模型执行与文件访问（#352，Q281 选 a）的真实进程端到端：
// Hub 与 Agent 是两个独立的操作系统进程；Agent 用 --temp（内嵌守护、不落盘），模型一侧是真实的 MCP HTTP 调用。
//
// 串起整条链：默认关闭 → 授权令牌（主机开关仍关）→ 打开主机开关 → 执行与文件都通 → 撤销与再授权 → 本机一票否决 →
// 审计 → 运行输出目录的生命周期（运行期间有、--data-dir 里没有、正常退出后消失、被强杀后由下一次临时 Agent 启动清掉）。

const tempRunsDirPrefix = "relaymesh-temp-runs-"

type tempLab struct {
	t        *testing.T
	h        *hub
	agentBin string
	d        hostDirs
	home     string // Agent 进程的 HOME；令牌的允许目录 ~/work 在它下面
	tmp      string // Agent 进程的 TMPDIR：临时身份的运行输出目录建在这里
	credID   int
	m        *mcpClient // 终端 + 文件权限、不绑定任何主机的令牌
}

func newTempLab(t *testing.T) *tempLab {
	t.Helper()
	hubBin, agentBin := binaries(t)
	h := startHub(t, hubBin, filesOn()...)
	mk := func(pattern string) string {
		p, err := os.MkdirTemp("", pattern)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(p) })
		if p, err = filepath.EvalSymlinks(p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	l := &tempLab{t: t, h: h, agentBin: agentBin, d: newHostDirs(t), home: mk("rmth"), tmp: mk("rmtt")}
	if err := os.MkdirAll(filepath.Join(l.home, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	// 令牌的主机名单是空的（空表示无）：只有把临时主机授权给它，才会有目标可用。
	var out struct {
		Token      string `json:"token"`
		Credential struct {
			ID int `json:"id"`
		} `json:"credential"`
	}
	body := map[string]any{
		"name": "temp-model-e2e", "permissions": map[string]any{"terminal": true, "terminal_files": true},
		"terminal_limits": map[string]any{"allowed_paths": []string{"~/work"}}, "terminal_mode_cap": "auto",
	}
	if c := h.api.raw("POST", "/api/v1/credentials", body, &out, true); c != 200 || out.Token == "" {
		t.Fatalf("创建令牌失败: HTTP %d", c)
	}
	l.credID = out.Credential.ID
	l.m = &mcpClient{t: t, base: h.base(), token: out.Token, hc: &http.Client{Timeout: 90 * time.Second}}
	return l
}

// launchTemp 以临时身份启动一个 Agent（HOME / TMPDIR 指到本实验的目录；--data-dir 必须始终保持为空）。
func (l *tempLab) launchTemp(name string, extra ...string) *proc {
	l.t.Helper()
	args := []string{"run", "--server", l.h.agentURL(), "--pin", l.h.pin, "--temp",
		"--data-dir", l.d.data, "--config-dir", l.d.cfg, "--log-file", filepath.Join(l.d.logs, name+".log")}
	return startProc(l.t, name, l.agentBin, []string{"HOME=" + l.home, "TMPDIR=" + l.tmp}, append(args, extra...)...)
}

// enrollTemp 启用唯一一台待启用的临时主机，等它在线，返回机器码。
func (l *tempLab) enrollTemp() string {
	l.t.Helper()
	code := l.h.api.enrollOnly()
	waitHost(l.t, l.h, code, "临时主机上线", func(v terminal.HostView) bool { return v.Temporary && v.Online })
	return code
}

// runDirs 列出 Agent 的系统临时目录里的运行输出目录。
func (l *tempLab) runDirs() []string {
	ents, _ := os.ReadDir(l.tmp)
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), tempRunsDirPrefix) {
			out = append(out, e.Name())
		}
	}
	return out
}

// target 在令牌的 terminal_targets 里找这台主机。
func (l *tempLab) target(code string) (toolRes, bool) {
	l.t.Helper()
	tg, isErr := l.m.tool("terminal_targets", map[string]any{})
	if isErr {
		l.t.Fatalf("terminal_targets: %v", tg)
	}
	list, _ := tg["targets"].([]any)
	for _, it := range list {
		if tr := toolRes(it.(map[string]any)); tr.str("machine_code") == code {
			return tr, true
		}
	}
	return nil, false
}

// grant 把临时主机授权给 / 撤销给令牌（REST，需要解锁）。
func (l *tempLab) grant(code string, on bool) terminal.HostView {
	l.t.Helper()
	var out struct {
		Host terminal.HostView `json:"host"`
	}
	c := l.h.api.call("PUT", "/hosts/"+code+"/model-tokens", map[string]any{"credential_id": l.credID, "granted": on}, &out)
	if c != 200 {
		l.t.Fatalf("授权 / 撤销令牌失败: HTTP %d", c)
	}
	return out.Host
}

// denyExec 要求 terminal_exec 被拒绝；返回错误码。
func (l *tempLab) denyExec(code, command string) string {
	l.t.Helper()
	res, isErr := l.m.tool("terminal_exec", map[string]any{"target": code, "command": command, "wait_seconds": 10})
	if !isErr {
		l.t.Fatalf("terminal_exec(%q) 应被拒绝，实际成功: %v", command, res)
	}
	return res.errCode()
}

// denyFile 要求 terminal_files 被拒绝；返回错误码。
func (l *tempLab) denyFile(code, action, path string) string {
	l.t.Helper()
	res, isErr := l.m.file(action, path, map[string]any{"target": code})
	if !isErr {
		l.t.Fatalf("terminal_files %s 应被拒绝，实际成功: %v", action, res)
	}
	return res.errCode()
}

func (l *tempLab) auditEntries() []auditEntry {
	l.t.Helper()
	var out struct {
		Logs []auditEntry `json:"logs"`
	}
	if c := l.h.api.raw("GET", "/api/v1/terminal/audit?limit=500", nil, &out, true); c != 200 {
		l.t.Fatalf("读取审计: HTTP %d", c)
	}
	return out.Logs
}

func TestRealTempHostModelAccess(t *testing.T) {
	l := newTempLab(t)
	m := l.m
	data := []byte("temp host file\n")
	if err := os.WriteFile(filepath.Join(l.home, "work", "a.txt"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	ag1 := l.launchTemp("agent1")
	code := l.enrollTemp()

	// 运行输出目录在 Agent 启动时就建好（先于任何授权），此时系统临时目录里恰好一个；--data-dir 里什么都没有。
	waitUntil(t, 10*time.Second, "临时身份的运行输出目录", func() bool { return len(l.runDirs()) == 1 })
	first := l.runDirs()[0]
	if st, err := os.Stat(filepath.Join(l.tmp, first)); err != nil || st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("运行输出目录应只有本人可访问: %v %v", st, err)
	}

	// ① 默认关闭：令牌没被授权，看不到这台临时主机，执行与文件都被拒绝。
	if _, ok := l.target(code); ok {
		t.Fatal("默认关闭：未授权的令牌不应看到临时主机")
	}
	l.denyExec(code, "echo nope")
	l.denyFile(code, "stat", "~/work/a.txt")

	// ② 授权令牌、主机开关仍关：看得到，但用不了，原因是主机开关。
	if host := l.grant(code, true); len(host.ModelTokens) != 1 || int(host.ModelTokens[0]) != l.credID {
		t.Fatalf("授权后主机视图应列出这把令牌: %+v", host.ModelTokens)
	}
	tg, ok := l.target(code)
	if !ok || tg["usable"] != false || tg.str("blocked") != "host_model_off" {
		t.Fatalf("主机开关关着时应看得到但用不了（host_model_off）: %v", tg)
	}
	l.denyExec(code, "echo still-off")

	// ③ 打开主机开关：执行与文件都通。
	if c := l.h.api.call("POST", "/hosts/"+code+"/model", map[string]any{"allow_model": true, "exec_mode": "auto"}, nil); c != 200 {
		t.Fatalf("打开临时主机的模型开关失败: HTTP %d", c)
	}
	tg, ok = l.target(code)
	if !ok || tg["usable"] != true || tg["online"] != true || tg["files"] != true {
		t.Fatalf("打开之后临时主机应可用（执行与文件）: %v", tg)
	}
	// 输出里的标记由 shell 现算出来，命令文本里没有它：能对上说明命令真的在主机上跑过了。
	res := m.exec(code, "echo TEMPOUT_$((31*37))", map[string]any{"description": "临时主机的第一条命令"})
	if res.str("state") != "succeeded" || res.obj("stdout").str("text") != "TEMPOUT_1147\n" || res.num("exit_code") != 0 {
		t.Fatalf("临时主机上的执行结果不符: %v", res)
	}
	if st := m.mustOK("stat", "~/work/a.txt", map[string]any{"target": code}); st["exists"] != true || st.num("size") != int64(len(data)) {
		t.Fatalf("临时主机上的 stat 不符: %v", st)
	}
	if hs := m.mustOK("hash", "~/work/a.txt", map[string]any{"target": code}); hs.str("sha256") != sum256(data) {
		t.Fatalf("临时主机上的 hash 不符: %v", hs)
	}
	pp := m.mustOK("pull_prepare", "~/work/a.txt", map[string]any{"target": code})
	if status, _, body := httpGet(t, pp.str("url")); status != 200 || string(body) != string(data) {
		t.Fatalf("临时主机上的下载不符: HTTP %d %q", status, body)
	}

	// 运行输出落在私有临时目录里（不在 --data-dir）。
	if ents, err := os.ReadDir(filepath.Join(l.tmp, first, "runs")); err != nil || len(ents) == 0 {
		t.Fatalf("运行输出应保存在临时目录的 runs 里: %v %v", ents, err)
	}
	if ents, _ := os.ReadDir(l.d.data); len(ents) != 0 {
		t.Fatalf("临时身份不应在 --data-dir 里写任何文件: %v", ents)
	}

	// ④ 撤销：立刻看不到、用不了；再授权恢复。
	l.grant(code, false)
	if _, ok := l.target(code); ok {
		t.Fatal("撤销后令牌不应再看到临时主机")
	}
	l.denyExec(code, "echo revoked")
	l.denyFile(code, "stat", "~/work/a.txt")
	l.grant(code, true)
	if again := m.exec(code, "echo again", nil); again.str("state") != "succeeded" {
		t.Fatalf("再授权后应恢复: %v", again)
	}

	// ⑤ 本机一票否决：第二台临时 Agent 带 --deny-model-exec，Hub 两道闸都开、令牌也授权了，仍然用不了；
	// 它一个运行输出目录都不建（系统临时目录里仍只有第一台的那个）。
	l.launchTemp("agent2", "--deny-model-exec")
	code2 := l.enrollTemp()
	if c := l.h.api.call("POST", "/hosts/"+code2+"/model", map[string]any{"allow_model": true, "exec_mode": "auto"}, nil); c != 200 {
		t.Fatalf("打开第二台临时主机的模型开关失败: HTTP %d", c)
	}
	l.grant(code2, true)
	tg2, ok := l.target(code2)
	if !ok || tg2["usable"] != false || tg2.str("blocked") != "host_denied" {
		t.Fatalf("本机一票否决的临时主机应是 host_denied: %v", tg2)
	}
	if got := l.denyExec(code2, "echo vetoed"); got != "host_denied" {
		t.Fatalf("本机否决时执行的错误码 = %q，想要 host_denied", got)
	}
	l.denyFile(code2, "stat", "~/work/a.txt")
	if got := l.runDirs(); len(got) != 1 || got[0] != first {
		t.Fatalf("本机否决的临时 Agent 不应建运行输出目录: %v", got)
	}

	// ⑥ 审计：授权、撤销、主机开关都有记录，并标明是临时主机；运行记录里没有命令输出。
	var grants, revokes, hostModel int
	for _, e := range l.auditEntries() {
		switch {
		case e.Event == terminal.EvModelGrant && strings.Contains(e.Detail, "reason=temp_grant") && strings.Contains(e.Detail, "temp=true"):
			grants++
		case e.Event == terminal.EvModelGrant && strings.Contains(e.Detail, "reason=temp_revoke"):
			revokes++
		case e.Event == terminal.EvHostModel && strings.Contains(e.Detail, "temp=true"):
			hostModel++
		}
	}
	if grants < 3 || revokes != 1 || hostModel < 2 {
		t.Fatalf("审计缺少临时主机的授权记录: grant=%d revoke=%d host_model=%d", grants, revokes, hostModel)
	}

	// ⑦ 运行输出目录的生命周期：正常退出后消失；被强杀的留着，由下一次临时 Agent 启动时清掉。
	ag1.term(10 * time.Second)
	waitUntil(t, 10*time.Second, "正常退出后运行输出目录消失", func() bool { return len(l.runDirs()) == 0 })

	ag3 := l.launchTemp("agent3")
	waitUntil(t, 10*time.Second, "第三台临时 Agent 建好目录", func() bool { return len(l.runDirs()) == 1 })
	stale := l.runDirs()[0]
	ag3.kill9()
	if got := l.runDirs(); len(got) != 1 || got[0] != stale {
		t.Fatalf("被强杀的进程来不及清理，目录应留着: %v", got)
	}
	l.launchTemp("agent4")
	waitUntil(t, 10*time.Second, "新启动的临时 Agent 清掉被强杀遗留的目录", func() bool {
		got := l.runDirs()
		return len(got) == 1 && got[0] != stale
	})
	if ents, _ := os.ReadDir(l.d.data); len(ents) != 0 {
		t.Fatalf("临时身份不应在 --data-dir 里写任何文件: %v", ents)
	}
}
