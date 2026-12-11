package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/agent"
	"github.com/teacat99/RelayMesh/v2/internal/agent/supervise"
)

// 数据目录与身份核对（#370 F2）。
//
// 数据目录里放着 Agent 的身份、升级开关与同意文件。服务读写的是「服务清单 / 单元里写明的那个目录」，而命令行工具取的是
// 「--data-dir、环境变量，或按当前身份猜的默认目录」。两者不一致时，status、web-upgrade status、auto-upgrade status 给出的
// 就是另一个目录里的内容；同一台主机上还可能因此出现两个身份（两个机器码）。以前这些命令都不说，使用者只能自己发现。
//
// 这里的一切都不创建、不修改任何东西：读清单 / 单元、读各处的身份文件（读到自己的身份文件权限过宽时，沿用原有行为顺手收紧到 0600）；
// 一切正常时什么也不打印。

// declaredDataDir 是已安装服务的清单或单元里写明的一个数据目录。
type declaredDataDir struct {
	Dir  string // 写明的数据目录（绝对路径）
	From string // 它写在哪个文件里
}

// declaredDataDirs 列出已安装服务（系统级与用户级、Agent 与会话守护进程）写明的数据目录；没写明、读不到的跳过。
// 清单与单元是 0644，普通用户也读得到系统级的那份，所以这里不要求管理员权限。
func (s sysOps) declaredDataDirs() []declaredDataDir {
	if s.goos != "linux" && s.goos != "darwin" {
		return nil // Windows 的服务流程完全独立（wintask.go）
	}
	var scopes []serviceScope
	if sc, ok := s.systemScope(); ok {
		scopes = append(scopes, sc)
	}
	if sc, err := s.scopeFor(true); err == nil {
		scopes = append(scopes, sc)
	}
	var out []declaredDataDir
	for _, sc := range scopes {
		for _, p := range []string{sc.unitPath, sc.holderUnitPath} {
			if p == "" {
				continue
			}
			raw, err := os.ReadFile(s.p(p))
			if err != nil {
				continue
			}
			dir := declaredDataDirOf(raw)
			if dir == "" {
				continue
			}
			d := declaredDataDir{Dir: dir, From: p}
			if !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
	}
	return out
}

// declaredDataDirOf 取出一份服务配置里写明的数据目录：看护清单（JSON）有专门的字段；其余（systemd 单元）从 ExecStart 里找 --data-dir。
func declaredDataDirOf(raw []byte) string {
	if m, err := supervise.ParseManifest(raw); err == nil {
		return m.DataDir
	}
	return systemdUnitDataDir(string(raw))
}

// defaultDataDirFor 取管理员 / 普通用户身份各自的默认数据目录；测试里替换成临时目录，免得读到开发机上真实的身份。
var defaultDataDirFor = agent.DataDirFor

// identityDir 是一处放着（或可能放着）本机身份的目录。
type identityDir struct {
	Dir   string
	Roles []string // 为什么要看它
	Code  string   // 机器码；这里没有身份时为空
	Err   error    // 读不了（比如没有权限）；没有身份文件不算错误
}

// identityDirs 列出本机上可能放着身份的目录，并读出各自的机器码（只读，不创建身份）：
// 本命令用的目录、已安装服务写明的目录，以及管理员 / 普通用户两种身份各自的默认位置——服务可能由两种身份中的任何一种启动。
func (s sysOps) identityDirs(cmdDir string) []identityDir {
	var out []identityDir
	add := func(dir, role string) {
		if dir == "" {
			return
		}
		dir = filepath.Clean(dir)
		for i := range out {
			if out[i].Dir == dir {
				if !slices.Contains(out[i].Roles, role) {
					out[i].Roles = append(out[i].Roles, role)
				}
				return
			}
		}
		out = append(out, identityDir{Dir: dir, Roles: []string{role}})
	}
	add(cmdDir, "本命令使用的目录")
	// Agent 与会话守护进程各有一份清单、常常写着同一个目录：合成一条说明，免得同一句话重复。
	var declaredOrder []string
	declaredFrom := map[string][]string{}
	for _, d := range s.declaredDataDirs() {
		if _, ok := declaredFrom[d.Dir]; !ok {
			declaredOrder = append(declaredOrder, d.Dir)
		}
		declaredFrom[d.Dir] = append(declaredFrom[d.Dir], d.From)
	}
	for _, dir := range declaredOrder {
		add(dir, "已安装服务写明的数据目录，见 "+strings.Join(declaredFrom[dir], "、"))
	}
	add(defaultDataDirFor(true), "以管理员身份运行时的默认位置")
	add(defaultDataDirFor(false), "以普通用户身份运行时的默认位置")
	for i := range out {
		code, _, err := peekMachineCode(out[i].Dir)
		switch {
		case err == nil:
			out[i].Code = code
		case errors.Is(err, agent.ErrNoIdentity):
		default:
			out[i].Err = err
		}
	}
	return out
}

// reportIdentityCheck 是 status 里的身份核对：同一台主机上出现两个以上不同的机器码时说清楚是哪几个、在哪里；
// 只有一个身份时，若服务写明的数据目录与本命令用的不同，也提醒一句（本命令显示的就不是服务那边的身份）；其余情况什么也不打印。
func reportIdentityCheck(env Env, s sysOps, cmdDir string) {
	dirs := s.identityDirs(cmdDir)
	var codes []string
	for _, d := range dirs {
		if d.Code != "" && !slices.Contains(codes, d.Code) {
			codes = append(codes, d.Code)
		}
	}
	if len(codes) < 2 {
		reportDataDirMismatch(env, s, cmdDir)
		return
	}
	env.printf("⚠ 这台主机上有 %d 个不同的身份（机器码），对服务端来说是不同的主机：\n", len(codes))
	for _, d := range dirs {
		roles := strings.Join(d.Roles, "；")
		switch {
		case d.Code != "":
			env.printf("    %s : %s（%s）\n", d.Code, d.Dir, roles)
		case d.Err != nil:
			env.printf("    读不了 : %s（%s）：%s\n", d.Dir, roles, describeIdentityErr(d.Err))
		}
	}
	env.printf("  常见原因是服务换了一个身份启动（比如安装时用了 sudo，之后由普通用户的桌面会话自启）：旧版看护不把清单里的数据目录交给服务，服务就按启动者的身份另选了默认目录。\n")
	env.printf("  新版看护会让服务一直用清单写明的目录；怎么固定用哪一个、怎么收拾服务端多出来的那一台，见 docs/terminal-operations.md 里「没有 systemd 的 Linux」一节。\n")
}

// reportDataDirMismatch 在已安装服务写明的数据目录与本命令用的不同时提醒一句：身份、升级开关与同意文件都以服务写明的目录为准，
// 本命令读到的是另一个目录里的内容。同一个目录只说一次；没有不一致时什么也不打印。
func reportDataDirMismatch(env Env, s sysOps, cmdDir string) {
	var shown []string
	for _, d := range s.declaredDataDirs() {
		if filepath.Clean(d.Dir) == filepath.Clean(cmdDir) || slices.Contains(shown, d.Dir) {
			continue
		}
		shown = append(shown, d.Dir)
		env.printf("⚠ 数据目录不一致：本命令用的是 %s；已安装的服务（%s）写明的是 %s。\n", cmdDir, d.From, d.Dir)
		env.printf("  服务的身份、升级开关与同意文件以它写明的目录为准；想看服务那边的情况，请在命令后面加上这个选项：%s\n", cmdLine("--data-dir "+d.Dir))
	}
}

func describeIdentityErr(err error) string {
	if errors.Is(err, agent.ErrIdentityNotOwned) {
		// 属主是别的用户（常见的是 root 装的服务，普通用户来看）：不是身份有问题，只是读不了。
		return "身份文件属于别的用户，读不了（root 的身份用 sudo 再看一次）"
	}
	if errors.Is(err, os.ErrPermission) {
		return "没有权限读取（用 sudo 再看一次）"
	}
	return "读取失败：" + err.Error()
}
