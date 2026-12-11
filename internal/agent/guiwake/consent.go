package guiwake

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/termproto"
)

// ConsentFileName 是主机所有者的同意文件，放在 Agent 的数据目录里。它是 GUI 唤醒唯一的开关与唯一的配置入口：
// Hub、网页、任何远程调用方都不能写它——只有在这台主机上能写。每次请求都重读（改了立刻生效，删了立刻失效）。
const ConsentFileName = "gui-wake.json"

// maxConsentBytes 是同意文件的大小上限；超过就当作损坏（关闭）。
const maxConsentBytes = 64 << 10

// DefaultPageTitle 与 DefaultPageURLPattern 是「Cursor Agents」窗口的识别规则：标题恰好等于它，且地址是 Cursor 安装目录里的 workbench 页面。
const (
	DefaultPageTitle      = "Cursor Agents"
	DefaultPageURLPattern = `(?i)^vscode-file://vscode-app/.*/cursor/resources/app/`
)

// ValidMaintain 报告同意文件里 maintain 的取值是否合法（空串等同 off）。maintain 是实验档位，默认 off；observe 只做一件事：
// Agent 在后台低频率读被唤醒窗口所在进程树的 CPU / 内存 / 运行时长（见 proc.go），用来在「New Agent」前判断这个客户端是否
// 过载或刚启动。它只读，不执行任何动作、不重启任何东西。取值写错整份同意文件无效（与 allow 里写错动作同一个道理：
// 不让一个错键悄悄变成别的意思）。
func ValidMaintain(s string) bool { return s == "" || s == MaintainOff || s == MaintainObserve }

// PageSpec 覆盖窗口识别规则（主机所有者的本机配置；测试里用它指向本机的假页面）。
type PageSpec struct {
	Title      string `json:"title,omitempty"`
	URLPattern string `json:"url_regexp,omitempty"`
}

// Consent 是同意文件的内容。**严格解析**：未知字段、尾随内容、超大文件、符号链接一律视为无效（GUI 唤醒关闭），
// 这样一个写错的键不会悄悄变成更宽松的授权。
type Consent struct {
	Enabled bool `json:"enabled"`
	// Endpoint 必须是 http://127.0.0.1:<端口>（不接受 localhost、IPv6、主机名、https、路径）。
	Endpoint string `json:"endpoint"`
	// Allow 是允许的动作；缺省只允许 probe（只读）。要让 Hub 能真的唤醒，所有者必须显式写上 resume / new。
	Allow []string `json:"allow,omitempty"`
	// Selectors 逐项覆盖选择器与界面文案（键见 Selectors 的 JSON 字段名）。
	Selectors map[string]string `json:"selectors,omitempty"`
	Page      *PageSpec         `json:"page,omitempty"`
	// RestoreAfterResume：续聊发送完后，把用户原来选中的会话选回来（默认 true）。
	RestoreAfterResume *bool `json:"restore_after_resume,omitempty"`
	// RestoreAfterNew：新建发送完后，把用户原来选中的会话选回来（默认 false：新会话留在眼前更符合预期）。
	RestoreAfterNew *bool `json:"restore_after_new,omitempty"`
	// Maintain 是维护档位：off（缺省）| observe，见 MaintainObserve。
	Maintain string `json:"maintain,omitempty"`
}

// 同意文件读取的几类结果。
var (
	// ErrConsentMissing：文件不存在 —— GUI 唤醒没有开启。
	ErrConsentMissing = errors.New("gui-wake.json 不存在：这台主机没有开启 GUI 唤醒")
	// ErrConsentDisabled：文件里 enabled=false。
	ErrConsentDisabled = errors.New("gui-wake.json 里 enabled=false：GUI 唤醒已关闭")
)

// ConsentError 表示同意文件存在但无效；Code 是要回给 Hub 的稳定错误码。
type ConsentError struct {
	Code string
	Msg  string
}

func (e *ConsentError) Error() string { return e.Msg }

var endpointPattern = regexp.MustCompile(`^http://127\.0\.0\.1:([0-9]{1,5})$`)

// ParseEndpoint 校验端点写法并返回端口。
func ParseEndpoint(s string) (int, error) {
	m := endpointPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, errors.New("endpoint 必须是 http://127.0.0.1:<端口>（不接受 localhost、IPv6、主机名、https 与路径）")
	}
	port, _ := strconv.Atoi(m[1])
	if port < 1 || port > 65535 || (len(m[1]) > 1 && m[1][0] == '0') {
		return 0, errors.New("endpoint 的端口不合法")
	}
	return port, nil
}

// ConsentPath 是同意文件的路径。
func ConsentPath(dataDir string) string { return filepath.Join(dataDir, ConsentFileName) }

// Resolved 是校验过、可直接使用的配置。
type Resolved struct {
	Port      int
	Endpoint  string
	Allow     map[string]bool
	Selectors Selectors
	Title     string
	URLRegexp *regexp.Regexp

	RestoreAfterResume bool
	RestoreAfterNew    bool

	// Maintain 是规范化后的维护档位（MaintainOff | MaintainObserve），永远非空。
	Maintain string
}

// Observes 报告同意文件是否打开了 observe 档（Agent 才会采样进程树）。
func (r *Resolved) Observes() bool { return r.Maintain == MaintainObserve }

// Allows 报告同意文件是否允许这个动作。
func (r *Resolved) Allows(op string) bool { return r.Allow[op] }

// AllowList 返回规范顺序的允许动作（逗号分隔），用于 hello 自报。
func (r *Resolved) AllowList() string {
	var ops []string
	for op := range r.Allow {
		ops = append(ops, op)
	}
	return termproto.CanonGuiOps(strings.Join(ops, ","))
}

// Resolve 校验并展开配置。
func (c Consent) Resolve() (*Resolved, error) {
	port, err := ParseEndpoint(c.Endpoint)
	if err != nil {
		return nil, &ConsentError{Code: termproto.GuiErrBadEndpoint, Msg: err.Error()}
	}
	allow := map[string]bool{}
	list := c.Allow
	if len(list) == 0 {
		list = []string{termproto.GuiOpProbe}
	}
	for _, op := range list {
		if !termproto.ValidGuiOp(op) {
			return nil, &ConsentError{Code: termproto.GuiErrDisabled, Msg: fmt.Sprintf("allow 里有未知的动作 %q", op)}
		}
		allow[op] = true
	}
	sels, err := DefaultSelectors().WithOverrides(c.Selectors)
	if err != nil {
		return nil, &ConsentError{Code: termproto.GuiErrSelectorInvalid, Msg: err.Error()}
	}
	title, pattern := DefaultPageTitle, DefaultPageURLPattern
	if c.Page != nil {
		if c.Page.Title != "" {
			title = c.Page.Title
		}
		if c.Page.URLPattern != "" {
			pattern = c.Page.URLPattern
		}
	}
	if len(title) > maxSelectorBytes || len(pattern) > maxSelectorBytes {
		return nil, &ConsentError{Code: termproto.GuiErrDisabled, Msg: "page 的覆盖值过长"}
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, &ConsentError{Code: termproto.GuiErrDisabled, Msg: "page.url_regexp 不是合法的正则：" + err.Error()}
	}
	maintain := MaintainOff
	if !ValidMaintain(c.Maintain) {
		return nil, &ConsentError{Code: termproto.GuiErrDisabled, Msg: fmt.Sprintf("maintain 只能是 %s 或 %s，得到 %q", MaintainOff, MaintainObserve, c.Maintain)}
	}
	if c.Maintain == MaintainObserve {
		maintain = MaintainObserve
	}
	return &Resolved{
		Port: port, Endpoint: c.Endpoint, Allow: allow, Selectors: sels, Title: title, URLRegexp: re,
		RestoreAfterResume: c.RestoreAfterResume == nil || *c.RestoreAfterResume,
		RestoreAfterNew:    c.RestoreAfterNew != nil && *c.RestoreAfterNew,
		Maintain:           maintain,
	}, nil
}

// ReadConsent 读取同意文件的原始内容：严格解析（未知字段、尾随内容、超大文件、符号链接都是无效），
// 但不要求 enabled、也不展开校验。供命令行在重新开启时保留已有的选择器覆盖，以及 `status` 如实展示。
// 错误与 LoadConsent 一致：ErrConsentMissing（文件不存在）或 *ConsentError（存在但无效）。
func ReadConsent(dataDir string) (Consent, error) {
	if dataDir == "" {
		return Consent{}, ErrConsentMissing
	}
	path := ConsentPath(dataDir)
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return Consent{}, ErrConsentMissing
	case err != nil:
		return Consent{}, &ConsentError{Code: termproto.GuiErrDisabled, Msg: "读不了 gui-wake.json：" + err.Error()}
	case !st.Mode().IsRegular():
		return Consent{}, &ConsentError{Code: termproto.GuiErrDisabled, Msg: "gui-wake.json 不是普通文件（不接受符号链接）"}
	case st.Size() > maxConsentBytes:
		return Consent{}, &ConsentError{Code: termproto.GuiErrDisabled, Msg: "gui-wake.json 过大"}
	}
	f, err := os.Open(path)
	if err != nil {
		return Consent{}, &ConsentError{Code: termproto.GuiErrDisabled, Msg: "读不了 gui-wake.json：" + err.Error()}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConsentBytes+1))
	if err != nil || len(data) > maxConsentBytes {
		return Consent{}, &ConsentError{Code: termproto.GuiErrDisabled, Msg: "读不了 gui-wake.json"}
	}
	var c Consent
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Consent{}, &ConsentError{Code: termproto.GuiErrDisabled, Msg: "gui-wake.json 无效：" + err.Error()}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Consent{}, &ConsentError{Code: termproto.GuiErrDisabled, Msg: "gui-wake.json 无效：JSON 之后还有内容"}
	}
	return c, nil
}

// LoadConsent 读取并校验同意文件。返回值要么是可用的配置，要么是下面几类错误之一：
// ErrConsentMissing / ErrConsentDisabled（正常的「没开」），*ConsentError（文件存在但无效）。
func LoadConsent(dataDir string) (*Resolved, error) {
	c, err := ReadConsent(dataDir)
	if err != nil {
		return nil, err
	}
	if !c.Enabled {
		return nil, ErrConsentDisabled
	}
	return c.Resolve()
}

// WriteConsent 原子地写入同意文件（供 `relaymesh-agent gui-wake enable` 使用）。先校验再写，写不进无效内容。
func WriteConsent(dataDir string, c Consent) error {
	if dataDir == "" {
		return errors.New("数据目录为空")
	}
	if _, err := c.Resolve(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(ConsentPath(dataDir), append(data, '\n'), 0o600)
}

// RemoveConsent 删除同意文件（关闭 GUI 唤醒）。文件本来就不存在不算错。
func RemoveConsent(dataDir string) error {
	if dataDir == "" {
		return errors.New("数据目录为空")
	}
	if err := os.Remove(ConsentPath(dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// writeFileAtomic 先写同目录的临时文件再改名，读的人要么看到旧内容要么看到新内容。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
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
	_ = tmp.Chmod(perm) // Windows 上 Chmod 只影响只读位；失败不致命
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
