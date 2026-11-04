package archive

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// Verify 核对一个压缩包：清单存在且格式对、清单列出的每个文件都在、SHA-256 / 字节数 / jsonl 记录数都对得上、
// 包里没有清单没列出的文件、各类记录数与 counts 一致。返回清单（读得出来时）和问题清单；没有问题 = 包是完整的。
//
// 它是「导出」的对偶：测试用它证明导出自洽，以后的 import-archive 也要先过它。
// 增量包（格式版本 2）按它自己的规则核对：文件里的记录数对 delta，而不是对 counts（counts 是整个项目的状态）。
func Verify(r io.ReaderAt, size int64) (*Manifest, []Problem) {
	pr, probs := openZipPkg(r, size)
	if pr == nil {
		return nil, probs
	}
	m, _, vp := verifyPackage(pr)
	return m, vp
}

// verifyPackage 是 Verify 的实现，对 zip 和目录通用；返回清单、清单的原始字节和问题清单。
func verifyPackage(pr pkgReader) (*Manifest, []byte, []Problem) {
	names := pr.Names()
	have := make(map[string]bool, len(names))
	for _, n := range names {
		have[n] = true
	}
	if !have[ManifestName] {
		return nil, nil, []Problem{{Path: ManifestName, Reason: "缺少清单（导出被中断的包没有它）"}}
	}
	raw, err := pr.Read(ManifestName)
	if err != nil {
		return nil, nil, []Problem{{Path: ManifestName, Reason: err.Error()}}
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, raw, []Problem{{Path: ManifestName, Reason: "清单不是有效的 JSON：" + err.Error()}}
	}
	var probs []Problem
	if m.Format != FormatName {
		probs = append(probs, Problem{Path: ManifestName, Reason: fmt.Sprintf("format 应为 %q，实际是 %q", FormatName, m.Format)})
	}
	incremental := m.FormatVersion == FormatVersionIncremental
	switch m.FormatVersion {
	case FormatVersion:
		if m.Mode != "" {
			probs = append(probs, Problem{Path: ManifestName, Reason: fmt.Sprintf("格式版本 %d 是完整包，不应带 mode=%q", FormatVersion, m.Mode)})
		}
	case FormatVersionIncremental:
		if m.Mode != ModeIncremental {
			probs = append(probs, Problem{Path: ManifestName, Reason: fmt.Sprintf("格式版本 %d 是增量包，mode 应为 %q，实际是 %q", FormatVersionIncremental, ModeIncremental, m.Mode)})
		}
	default:
		probs = append(probs, Problem{Path: ManifestName, Reason: fmt.Sprintf("format_version 是 %d，这个版本只认识 %d（完整包）与 %d（增量包）", m.FormatVersion, FormatVersion, FormatVersionIncremental)})
	}
	listed := make(map[string]bool, len(m.Files))
	jsonlRecords := map[string]int{}
	for _, fe := range m.Files {
		if listed[fe.Path] {
			probs = append(probs, Problem{Path: fe.Path, Reason: "清单里重复列出"})
			continue
		}
		listed[fe.Path] = true
		if _, err := cleanZipName(fe.Path); err != nil {
			probs = append(probs, Problem{Path: fe.Path, Reason: "清单里的路径不合法（必须是相对路径，不含 .. 与反斜杠）"})
			continue
		}
		if !have[fe.Path] {
			probs = append(probs, Problem{Path: fe.Path, Reason: "清单列出了，但压缩包里没有"})
			continue
		}
		data, err := pr.Read(fe.Path)
		if err != nil {
			probs = append(probs, Problem{Path: fe.Path, Reason: err.Error()})
			continue
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != fe.SHA256 {
			probs = append(probs, Problem{Path: fe.Path, Reason: "SHA-256 对不上（文件被改过或不完整）"})
		}
		if int64(len(data)) != fe.Bytes {
			probs = append(probs, Problem{Path: fe.Path, Reason: fmt.Sprintf("字节数对不上：清单 %d，实际 %d", fe.Bytes, len(data))})
		}
		if strings.HasSuffix(fe.Path, ".jsonl") {
			n := bytes.Count(data, []byte("\n"))
			if len(data) > 0 && data[len(data)-1] != '\n' {
				probs = append(probs, Problem{Path: fe.Path, Reason: "jsonl 最后一行没有换行结尾"})
				n++
			}
			if n != fe.Records {
				probs = append(probs, Problem{Path: fe.Path, Reason: fmt.Sprintf("记录数对不上：清单 %d，实际 %d 行", fe.Records, n)})
			}
			jsonlRecords[fe.Path] = n
		}
	}
	for _, name := range names {
		if name != ManifestName && !listed[name] {
			probs = append(probs, Problem{Path: name, Reason: "压缩包里有，但清单没列出"})
		}
	}
	if incremental {
		probs = append(probs, verifyIncremental(&m, jsonlRecords)...)
	} else {
		probs = append(probs, verifyCounts(&m, jsonlRecords)...)
	}
	sort.SliceStable(probs, func(i, j int) bool {
		if probs[i].Path != probs[j].Path {
			return probs[i].Path < probs[j].Path
		}
		return probs[i].Reason < probs[j].Reason
	})
	return &m, raw, probs
}

// verifyCounts 把完整包里各 jsonl 的记录数与清单 counts 对账。
func verifyCounts(m *Manifest, jsonlRecords map[string]int) []Problem {
	var probs []Problem
	check := func(path string, want int) {
		if got, ok := jsonlRecords[path]; ok && got != want {
			probs = append(probs, Problem{Path: path, Reason: fmt.Sprintf("counts 写的是 %d 条，文件里是 %d 条", want, got)})
		}
	}
	check("workflows.jsonl", m.Counts.Workflows)
	check("groups.jsonl", m.Counts.Groups)
	check("tasks.jsonl", m.Counts.Tasks)
	check("task-modules.jsonl", m.Counts.TaskModules)
	check("confirms.jsonl", m.Counts.Confirms)
	check("inbox-user.jsonl", m.Counts.Inbox)
	var msgs, sess int
	for p, n := range jsonlRecords {
		switch {
		case strings.HasPrefix(p, "groups/"):
			msgs += n
		case strings.HasPrefix(p, "sessions/"):
			sess += n
		}
	}
	if msgs != m.Counts.GroupMessages {
		probs = append(probs, Problem{Path: "groups/", Reason: fmt.Sprintf("counts.group_messages 写的是 %d，文件里合计 %d", m.Counts.GroupMessages, msgs)})
	}
	if sess != m.Counts.Sessions {
		probs = append(probs, Problem{Path: "sessions/", Reason: fmt.Sprintf("counts.sessions 写的是 %d，文件里合计 %d", m.Counts.Sessions, sess)})
	}
	return probs
}

func isSHA256Hex(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// verifyIncremental 核对增量包自身：必需的字段、文件的种类与登记信息、各类文件里的记录数与 delta 一致、墓碑条数与 delta.deleted 一致。
func verifyIncremental(m *Manifest, jsonlRecords map[string]int) []Problem {
	var probs []Problem
	bad := func(path, reason string) { probs = append(probs, Problem{Path: path, Reason: reason}) }
	if m.BasedOn == nil || m.BasedOn.BaselineID == "" || !isSHA256Hex(m.BasedOn.ManifestSHA256) {
		bad(ManifestName, "增量包必须带 based_on（基线编号与上一个包的 manifest SHA-256）")
	}
	if m.Before == nil {
		bad(ManifestName, "增量包必须带 before（基线那一刻的水位）")
	}
	if m.Scope.AfterSeq != 0 || len(m.Scope.Groups) != 0 {
		bad(ManifestName, "增量包的范围必须是整个项目（scope.after_seq 为 0、没有 group 过滤）")
	}
	if m.Delta == nil {
		bad(ManifestName, "增量包必须带 delta")
		return probs
	}
	known := map[string]bool{deltaWorkflows: true, deltaGroups: true, deltaGroupMessages: true, deltaTasks: true,
		deltaTaskModules: true, deltaConfirms: true, deltaInbox: true, deltaSessions: true, deltaDocs: true}
	for k := range *m.Delta {
		if !known[k] {
			bad(ManifestName, fmt.Sprintf("delta 里有不认识的类别 %q", k))
		}
	}

	got := map[string]int{} // delta 类别 → 文件里的记录数 / 文件数
	tombs := 0
	for _, fe := range m.Files {
		p := fe.Path
		if fe.Kind == KindMarkdown {
			bad(p, "增量包里不应有给人读的 .md 渲染（合并时才重新生成）")
		}
		perSubject := strings.HasPrefix(p, "groups/") || strings.HasPrefix(p, "sessions/")
		switch fe.Op {
		case "":
		case OpReplace:
			if !perSubject {
				bad(p, "只有群消息 / 会话文件可以整份替换（op=replace）")
			}
		default:
			bad(p, fmt.Sprintf("不认识的 op %q", fe.Op))
		}
		if perSubject && fe.Subject == "" {
			bad(p, "增量包里的群消息 / 会话文件必须登记 subject（它属于哪个群 / 工作流）")
		}
		if !perSubject && fe.Subject != "" {
			bad(p, "这个文件不应登记 subject")
		}
		switch {
		case p == "workflows.jsonl":
			got[deltaWorkflows] += jsonlRecords[p]
		case p == "groups.jsonl":
			got[deltaGroups] += jsonlRecords[p]
		case p == "tasks.jsonl":
			got[deltaTasks] += jsonlRecords[p]
		case p == "task-modules.jsonl":
			got[deltaTaskModules] += jsonlRecords[p]
		case p == "confirms.jsonl":
			got[deltaConfirms] += jsonlRecords[p]
		case p == "inbox-user.jsonl":
			got[deltaInbox] += jsonlRecords[p]
		case strings.HasPrefix(p, "groups/"):
			got[deltaGroupMessages] += jsonlRecords[p]
		case strings.HasPrefix(p, "sessions/"):
			got[deltaSessions] += jsonlRecords[p]
		case strings.HasPrefix(p, "docs/"):
			got[deltaDocs]++
		case p == TombstonesName:
			tombs += jsonlRecords[p]
		case p == "README.md":
		default:
			bad(p, "增量包里不应有这个文件")
		}
	}
	deleted := 0
	for _, kind := range []string{deltaWorkflows, deltaGroups, deltaGroupMessages, deltaTasks, deltaTaskModules, deltaConfirms, deltaInbox, deltaSessions, deltaDocs} {
		c := (*m.Delta)[kind]
		if c.Added < 0 || c.Changed < 0 || c.Deleted < 0 {
			bad(ManifestName, fmt.Sprintf("delta.%s 里有负数", kind))
		}
		if want := c.Added + c.Changed; got[kind] != want {
			bad(ManifestName, fmt.Sprintf("delta.%s 写的是新增 %d + 改动 %d，文件里合计 %d", kind, c.Added, c.Changed, got[kind]))
		}
		deleted += c.Deleted
	}
	if tombs != deleted {
		bad(TombstonesName, fmt.Sprintf("delta 里各类删除合计 %d，tombstones.jsonl 里是 %d 条", deleted, tombs))
	}
	return probs
}

// ChainItem 是链上的一个包（已经单包校验过）。
type ChainItem struct {
	Name           string
	Manifest       *Manifest
	ManifestSHA256 string
}

// VerifyChain 核对一串包能不能接成一条链：第一个必须是完整包，其后每个必须是增量包，并且
// 每个增量包基于它前面那一个（基线编号与 manifest SHA-256 对得上、before 水位等于前一个包的水位），
// 项目与范围不变、导出时刻不倒退。包少一环、顺序错、被换成别的包，这里都会报出来。
func VerifyChain(items []ChainItem) []Problem {
	var probs []Problem
	bad := func(name, reason string) { probs = append(probs, Problem{Path: name, Reason: reason}) }
	if len(items) == 0 {
		return []Problem{{Reason: "没有给出任何包"}}
	}
	for i, it := range items {
		if it.Manifest == nil {
			bad(it.Name, "清单读不出来，没法串成链")
			return probs
		}
		m := it.Manifest
		if i == 0 {
			if m.FormatVersion != FormatVersion || m.Mode != "" {
				bad(it.Name, "链上的第一个包必须是完整包")
			}
			continue
		}
		prev := items[i-1]
		if prev.Manifest == nil {
			return probs
		}
		if m.FormatVersion != FormatVersionIncremental || m.Mode != ModeIncremental || m.BasedOn == nil || m.Before == nil {
			bad(it.Name, "链上第一个包之后的每个包都必须是增量包")
			continue
		}
		if m.BasedOn.ManifestSHA256 != prev.ManifestSHA256 {
			bad(it.Name, fmt.Sprintf("它基于的包（manifest SHA-256 %s）不是它前面的 %s（%s）——中间少了一个包、顺序不对，或者前一个包被换过", short(m.BasedOn.ManifestSHA256), prev.Name, short(prev.ManifestSHA256)))
		}
		if prev.Manifest.Baseline == nil || prev.Manifest.Baseline.ID != m.BasedOn.BaselineID {
			bad(it.Name, fmt.Sprintf("它基于基线 %s，但前一个包 %s 登记的基线不是它", m.BasedOn.BaselineID, prev.Name))
		}
		if m.Baseline != nil && m.Baseline.Parent != "" && m.Baseline.Parent != m.BasedOn.BaselineID {
			bad(it.Name, "清单里 baseline.parent 与 based_on.baseline_id 不一致")
		}
		if !sameJSON(*m.Before, prev.Manifest.Watermark) {
			bad(it.Name, "before 水位与前一个包的 watermark 对不上（水位线被跳过或改过）")
		}
		if m.Project.ID != prev.Manifest.Project.ID || m.Project.Slug != prev.Manifest.Project.Slug {
			bad(it.Name, "项目与前一个包不是同一个")
		}
		if !sameJSON(m.Scope, prev.Manifest.Scope) {
			bad(it.Name, "导出范围（scope）与前一个包不一致")
		}
		a, errA := time.Parse(time.RFC3339Nano, prev.Manifest.ExportedAt)
		b, errB := time.Parse(time.RFC3339Nano, m.ExportedAt)
		if errA != nil || errB != nil {
			bad(it.Name, "exported_at 不是有效的时间")
		} else if b.Before(a) {
			bad(it.Name, "导出时刻早于前一个包")
		}
	}
	return probs
}

func sameJSON(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

func short(sum string) string {
	if len(sum) > 12 {
		return sum[:12] + "…"
	}
	return sum
}
