package store

import (
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 模型运行记录（terminal_runs）里文本列的保护（#329）。
//
// 要防的是「拿到数据库文件的人」：备份、回滚点、磁盘镜像里能直接看到的命令副本、说明、目录与输出预览。做法：
//   - 写入时（开关开着且密钥可用）把 command / description / cwd / preview_head / preview_tail 五列加密成 `rmenc1:v1:<base64>`；
//     AAD 绑定「运行编号 + 列名」，密文被搬到别的行、别的列就解不开；
//   - 读取时凡是以 `rmenc1:` 开头的值都尝试解开，解不开（没有密钥 / 密钥不对 / 被篡改）显示占位文案，
//     绝不把密文当明文给出去；不带前缀的旧明文原样返回，所以新旧行可以混在同一页里；
//   - 开关关着（或没有保护器）时，写入与读取与此前**逐字节一致**；
//   - 加密失败时退回明文并告警（宁可告警也不丢运行），失败次数由保护器计数、设置页能看到。
//
// 不加密的列：运行编号、线程、目标主机、状态、时间、字节数、退出码、命令的 SHA-256、凭据名、项目目录、工具清单等元数据
// （列表、过滤、统计都靠它们）。运行结束时发到会话里的摘要与通知是聊天消息，不在这里的范围。

const (
	// runSealPrefix 标记「这个值是加密过的」。恰好以它开头的明文（几乎不可能）在读取时会被当成密文、显示占位文案。
	runSealPrefix = "rmenc1:"
	// RunTextUndecryptable 是加密的值解不开时显示的占位文案。
	RunTextUndecryptable = "[已加密，当前无法解开：密钥缺失或与加密时不一致]"
)

// RunTextCrypto 是运行记录文本列的保护器；internal/recordkey 的 Keeper 实现它。
type RunTextCrypto interface {
	// Active 报告新写入的文本是否应该加密。
	Active() bool
	Seal(plain, aad string) (string, error)
	Open(sealed, aad string) (string, error)
}

type runCryptoBox struct{ c RunTextCrypto }

// SetRunTextCrypto 装上运行记录文本列的保护器（启动时调用一次；nil = 不保护、读到密文只显示占位文案）。
func (s *Store) SetRunTextCrypto(c RunTextCrypto) { s.runCrypto.Store(runCryptoBox{c: c}) }

func (s *Store) runTextCrypto() RunTextCrypto {
	if b, ok := s.runCrypto.Load().(runCryptoBox); ok {
		return b.c
	}
	return nil
}

// runSealedColumn 把更新用的键（列名或 Go 字段名）归一成库里的列名；不在加密范围内的返回空串。
func runSealedColumn(key string) string {
	switch key {
	case "command", "Command":
		return "command"
	case "description", "Description":
		return "description"
	case "cwd", "Cwd":
		return "cwd"
	case "preview_head", "PreviewHead":
		return "preview_head"
	case "preview_tail", "PreviewTail":
		return "preview_tail"
	}
	return ""
}

func runAAD(runID, column string) string { return "terminal_runs|" + runID + "|" + column }

func sealRunText(c RunTextCrypto, runID, column, plain string) string {
	if plain == "" {
		return plain
	}
	sealed, err := c.Seal(plain, runAAD(runID, column))
	if err != nil {
		return plain // 保护器已计数并告警：这条记录保持明文，不阻断运行
	}
	return runSealPrefix + sealed
}

func openRunText(c RunTextCrypto, runID, column, v string) string {
	if !strings.HasPrefix(v, runSealPrefix) {
		return v
	}
	if c == nil {
		return RunTextUndecryptable
	}
	plain, err := c.Open(strings.TrimPrefix(v, runSealPrefix), runAAD(runID, column))
	if err != nil {
		return RunTextUndecryptable
	}
	return plain
}

// sealedRunCopy 返回写库用的副本（调用方手里的记录保持明文）；没有要加密的就返回 nil。
func (s *Store) sealedRunCopy(r *model.TerminalRun) *model.TerminalRun {
	c := s.runTextCrypto()
	if c == nil || !c.Active() {
		return nil
	}
	cp := *r
	cp.Command = sealRunText(c, r.RunID, "command", r.Command)
	cp.Description = sealRunText(c, r.RunID, "description", r.Description)
	cp.Cwd = sealRunText(c, r.RunID, "cwd", r.Cwd)
	cp.PreviewHead = sealRunText(c, r.RunID, "preview_head", r.PreviewHead)
	cp.PreviewTail = sealRunText(c, r.RunID, "preview_tail", r.PreviewTail)
	return &cp
}

// sealRunFields 把更新用的字段表里属于加密范围的字符串值加密；返回新表（不改调用方的表）。
func (s *Store) sealRunFields(runID string, fields map[string]any) map[string]any {
	c := s.runTextCrypto()
	if c == nil || !c.Active() {
		return fields
	}
	var out map[string]any
	for k, v := range fields {
		col := runSealedColumn(k)
		str, ok := v.(string)
		if col == "" || !ok || str == "" {
			continue
		}
		if out == nil {
			out = make(map[string]any, len(fields))
			for kk, vv := range fields {
				out[kk] = vv
			}
		}
		out[k] = sealRunText(c, runID, col, str)
	}
	if out == nil {
		return fields
	}
	return out
}

// openRunRecord 把一行里加密过的文本列就地解开。
func (s *Store) openRunRecord(r *model.TerminalRun) {
	c := s.runTextCrypto()
	r.Command = openRunText(c, r.RunID, "command", r.Command)
	r.Description = openRunText(c, r.RunID, "description", r.Description)
	r.Cwd = openRunText(c, r.RunID, "cwd", r.Cwd)
	r.PreviewHead = openRunText(c, r.RunID, "preview_head", r.PreviewHead)
	r.PreviewTail = openRunText(c, r.RunID, "preview_tail", r.PreviewTail)
}

func (s *Store) openRunRecords(rs []model.TerminalRun) {
	for i := range rs {
		s.openRunRecord(&rs[i])
	}
}
