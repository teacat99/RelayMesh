package supervise

import (
	"fmt"
	"path/filepath"
	"strings"
)

// DataDirEnv 是 Agent 读取数据目录的环境变量名：命令行没给 --data-dir 时，Agent、会话守护进程与各个子命令都取它，
// 它也没有才落到「按用户 / 系统区分」的默认目录。internal/agent/cli 里有测试把它与那边的 envDataDir 钉在一起。
const DataDirEnv = "RELAYMESH_AGENT_DATA_DIR"

// childEnv 决定看护交给子进程的环境（#370 F1）。
//
// 背景：清单里的 data_dir 是安装时定下的数据目录，可是子进程自己不读清单——命令行里没有 --data-dir 的话，
// 它按「启动者是不是 root」去猜默认目录。同一份清单换一个身份来启动（比如安装时用 sudo、之后由桌面会话里的普通用户自启），
// 子进程就换了数据目录、找不到原来的身份，在服务端又冒出一台新主机。这里在子进程的环境里补上 DataDirEnv，让清单说了算。
//
// 返回的 env 为 nil 表示不用改，子进程照常继承看护的环境；note 是要写进看护日志的一句话（空串表示没什么可说的）：
//   - 清单没写数据目录：不动，也不说；
//   - 命令行里已经有 --data-dir：命令行优先，不动，也不说（安装器写清单与命令行时用的是同一个值）；
//   - 看护的环境里已经有非空的 DataDirEnv：那是启动者明确的选择，不去覆盖；与清单写的不同时在日志里说一声，免得以后查不出为什么；
//   - 其余情况：在继承的环境上追加一项，原来的切片不改。
func childEnv(environ, argv []string, dataDir string) (env []string, note string) {
	if dataDir == "" || argvHasDataDirFlag(argv) {
		return nil, ""
	}
	if cur := lookupEnv(environ, DataDirEnv); cur != "" {
		if filepath.Clean(cur) != filepath.Clean(dataDir) {
			return nil, fmt.Sprintf("环境变量 %s 已设为 %s，与清单里的数据目录 %s 不同：按环境变量走（要按清单走，请在启动看护的环境里去掉它）", DataDirEnv, cur, dataDir)
		}
		return nil, ""
	}
	// 追加在末尾：同名变量出现多次时，exec 以最后一次为准，所以原来那个空值的同名项不会挡住它。
	env = make([]string, 0, len(environ)+1)
	env = append(env, environ...)
	env = append(env, DataDirEnv+"="+dataDir)
	return env, fmt.Sprintf("数据目录按清单设为 %s（环境变量 %s）", dataDir, DataDirEnv)
}

// lookupEnv 在 KEY=VALUE 形式的环境里取一个变量：同名多次出现时以最后一次为准（与 os/exec 交给子进程的口径一致）。
func lookupEnv(environ []string, key string) string {
	val := ""
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			val = v
		}
	}
	return val
}

// argvHasDataDirFlag 判断命令行里有没有写明 --data-dir（Go 的 flag 包认 -data-dir / --data-dir 两种前缀，值可以跟在空格或等号后面）。
func argvHasDataDirFlag(argv []string) bool {
	for _, a := range argv {
		for _, p := range []string{"--data-dir", "-data-dir"} {
			if a == p || strings.HasPrefix(a, p+"=") {
				return true
			}
		}
	}
	return false
}
