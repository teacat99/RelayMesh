// Package supervise 是没有 systemd / launchd / procd 的 Linux 主机上的轻量看护（#347）：
// 一个常驻的小进程，负责把 Agent（或会话守护进程）拉起来，崩溃 / 退出后按退避重新拉起，
// 并且可以被「重启 / 停止」；状态与日志都落在数据目录里。
//
// 它存在的原因：类 SteamOS 桌面、Android 上的 chroot / proot、没启用 systemd 的 WSL 等环境里，安装器找不到任何服务管理器，
// 以前只能报错让使用者自己托管。看护让这些主机也能「装一次、开机或登录后自己起来、崩了自己拉起」。
//
// 设计要点：
//   - 清单（Manifest）是唯一真相：看护每次（重新）拉起子进程前都重新读清单，所以重新安装改了参数、升级换了程序文件，
//     只要「重启」一下子进程就生效，看护本身不用换；
//   - 单实例靠 flock：看护活着就一直持有锁文件的锁，进程死了（包括被 kill -9）内核自动释放，不会留下「假运行」；
//   - 身份靠「进程号 + 启动时刻」：状态文件里同时记两样，读的一方核对启动时刻，进程号被回收给别的进程也不会误伤；
//   - 子进程自成一个进程组，停止时整组先 SIGTERM、超时再 SIGKILL，不会留下孤儿。
//
// 只在 Linux 上实现真正的看护（用到 flock、/proc 与进程组）；其它系统只有这里的纯逻辑，运行时返回 ErrUnsupported。
package supervise

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ManifestVersion 是清单的格式版本；看护读到不认识的版本就拒绝启动，而不是去猜。
const ManifestVersion = 1

// 清单里的服务名：Agent 与会话守护进程各一份看护，互不相干。
const (
	NameAgent  = "agent"
	NameHolder = "holder"
)

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ErrUnsupported 表示这个系统上没有看护（只有 Linux 实现了）。
var ErrUnsupported = errors.New("看护只支持 Linux")

// Manifest 描述要看护什么：服务名、完整命令行、状态目录。
type Manifest struct {
	Version int `json:"version"`
	// Name 是服务名（agent / holder），决定状态目录里的文件名。
	Name string `json:"name"`
	// Argv 是要运行的完整命令行；第一项必须是可执行文件的绝对路径。
	Argv []string `json:"argv"`
	// DataDir 是 Agent 的数据目录（身份文件所在）。升级之后要写的同意文件等以它为准；可以为空。
	DataDir string `json:"data_dir,omitempty"`
	// StateDir 放看护自己的文件：锁、状态、子进程记录、日志。必须是绝对路径。
	StateDir string `json:"state_dir"`
}

// Validate 检查清单是否可以安全地交给看护执行。
func (m Manifest) Validate() error {
	if m.Version != ManifestVersion {
		return fmt.Errorf("清单版本 %d 不认识（这个程序只认识 %d）", m.Version, ManifestVersion)
	}
	if !nameRE.MatchString(m.Name) {
		return fmt.Errorf("服务名 %q 不合法（小写字母开头，只含小写字母、数字、连字符，最长 32 个字符）", m.Name)
	}
	if len(m.Argv) == 0 || !filepath.IsAbs(m.Argv[0]) {
		return errors.New("命令行为空，或者第一项不是可执行文件的绝对路径")
	}
	for _, a := range m.Argv {
		if strings.ContainsAny(a, "\x00") {
			return errors.New("命令行参数里含有空字符")
		}
	}
	if !filepath.IsAbs(m.StateDir) {
		return fmt.Errorf("状态目录 %q 不是绝对路径", m.StateDir)
	}
	if m.DataDir != "" && !filepath.IsAbs(m.DataDir) {
		return fmt.Errorf("数据目录 %q 不是绝对路径", m.DataDir)
	}
	return nil
}

// Ref 是看护实例的标识：只要知道服务名和状态目录，就能找到它的锁、状态与日志（清单被删掉之后也能停掉它）。
func (m Manifest) Ref() Ref { return Ref{Name: m.Name, StateDir: m.StateDir} }

// Marshal 生成清单文件内容（带缩进与结尾换行，方便人看；升级时按路径字符串查找可执行文件，所以路径原样出现）。
func (m Manifest) Marshal() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	// 路径里的 / 与中文都不转义：升级流程要在清单文本里查找可执行文件的路径。
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

// ParseManifest 解析并校验清单内容。
func ParseManifest(data []byte) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("清单不是有效的 JSON：%w", err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// ReadManifest 读取并校验清单文件。
func ReadManifest(path string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	m, err := ParseManifest(data)
	if err != nil {
		return Manifest{}, fmt.Errorf("%s：%w", path, err)
	}
	return m, nil
}

// Ref 标识一个看护实例。
type Ref struct {
	Name     string
	StateDir string
}

// Validate 检查标识能不能用来拼出安全的路径。
func (r Ref) Validate() error {
	if !nameRE.MatchString(r.Name) {
		return fmt.Errorf("服务名 %q 不合法", r.Name)
	}
	if !filepath.IsAbs(r.StateDir) {
		return fmt.Errorf("状态目录 %q 不是绝对路径", r.StateDir)
	}
	return nil
}

func (r Ref) file(suffix string) string { return filepath.Join(r.StateDir, r.Name+suffix) }

// LockPath 是单实例锁文件（看护活着就持有它的 flock）。
func (r Ref) LockPath() string { return r.file(".lock") }

// StatePath 是状态文件（看护写、状态 / 停止 / 重启读）。
func (r Ref) StatePath() string { return r.file(".state.json") }

// ChildPath 是子进程记录（进程号 + 启动时刻）：看护被 kill -9 之后，下一个看护靠它清掉孤儿。
func (r Ref) ChildPath() string { return r.file(".child.json") }

// LogPath 是日志文件：子进程的输出与看护自己的事件都写在这里，超过大小自动轮转为 .1。
func (r Ref) LogPath() string { return r.file(".log") }

// StartErrPath 是看护「起来之前」的启动报错文件（起来之后它什么也不写）。
func (r Ref) StartErrPath() string { return r.file(".start.err") }

// RequestPath 是 Agent 交给看护的升级器请求文件（#359）：Agent 写好再给看护发 SIGUSR2，看护校验后拉起升级器并删掉它。
// 文件名与 internal/agent 里的 PosixUserlandRequestBase 钉在一起（internal/agent/cli 有测试核对）。
func (r Ref) RequestPath() string { return r.file(".updater-request") }

// UpdaterPath 是升级器侧子进程的记录（进程号 + 启动时刻）：看护被 kill -9 之后，下一个看护靠它清掉孤儿升级器。
func (r Ref) UpdaterPath() string { return r.file(".updater.json") }

// Paths 列出这个实例在状态目录里的全部文件（卸载时清理用）。
func (r Ref) Paths() []string {
	return []string{r.LockPath(), r.StatePath(), r.ChildPath(), r.StartErrPath(), r.LogPath(), r.LogPath() + ".1", r.RequestPath(), r.UpdaterPath()}
}

// writeFileAtomic 先写同目录临时文件再原子替换：读的一方永远看不到半截内容。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return err
	}
	return nil
}
