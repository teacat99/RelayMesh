package archive

import (
	"fmt"
	"strings"
)

// 这个文件把记录渲染成给人读的 Markdown。渲染只依赖记录本身（不读库、不看时钟），所以同样的记录得到同样的字节。
// 凡是来自用户或智能体的正文，一律放进引用块（每行前加 "> "）：正文里的标题、列表、围栏代码都不会冲掉文档本身的结构。

// quote 把一段正文放进引用块；空行写成单独的 ">"。
func quote(s string) string {
	s = strings.ReplaceAll(strings.TrimRight(s, "\n"), "\r\n", "\n")
	lines := strings.Split(s, "\n")
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		if l == "" {
			b.WriteByte('>')
		} else {
			b.WriteString("> ")
			b.WriteString(l)
		}
	}
	return b.String()
}

// oneLine 把可能多行的短文本压成一行（标题、选项名这类放在列表项里的字段用）。
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func yn(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}

// ---------------------------------------------------------------- 群聊

// writeGroupMessageMD 写一条群消息的 Markdown 块。每块都以「### m:<id>」开头、自成一体，
// 所以「旧文件 + 续导的文件 = 全量文件」对 .md 同样成立（文件里没有总标题）。
func writeGroupMessageMD(e *entry, r GroupMessageRecord) error {
	if err := e.printf("### %s · seq %d · %s · %s\n\n", r.ID, r.Seq, r.At, oneLine(r.Sender.Name)); err != nil {
		return err
	}
	var meta []string
	if r.ReplyTo != "" {
		meta = append(meta, "↩ 回复 "+r.ReplyTo)
	}
	if len(r.Mentions) > 0 {
		meta = append(meta, "@ "+strings.Join(r.Mentions, "、"))
	}
	if len(meta) > 0 {
		if err := e.printf("%s\n\n", strings.Join(meta, "　")); err != nil {
			return err
		}
	}
	text := r.Text
	if r.Kind == "system" {
		text = "（系统事件）" + text
	}
	return e.printf("%s\n\n", quote(text))
}

// ---------------------------------------------------------------- 任务

func writeTasksMD(e *entry, project string, tasks []TaskRecord) error {
	if err := e.printf("# 任务清单：%s\n\n共 %d 条任务（含已完成与已搁置）。序号只在各自的任务板内唯一，所以每条任务都标了它所在的板（项目板是 p<项目编号>，独立板是 w:<工作流>）。\n", oneLine(project), len(tasks)); err != nil {
		return err
	}
	board := "\x00"
	for _, t := range tasks {
		if t.Board != board {
			board = t.Board
			if err := e.printf("\n## 任务板 %s\n", yn(board == "", "（未归板）", board)); err != nil {
				return err
			}
		}
		if err := e.printf("\n### %s %s\n\n", t.Ref, oneLine(t.Title)); err != nil {
			return err
		}
		head := []string{"状态：" + t.State}
		if t.Stage != "" {
			head = append(head, "阶段："+t.Stage)
		}
		head = append(head, "类型："+t.Kind)
		if t.Percent != nil {
			head = append(head, fmt.Sprintf("完成度：%d%%", *t.Percent))
		}
		if err := e.printf("- %s\n", strings.Join(head, " · ")); err != nil {
			return err
		}
		if t.Module != "" {
			if err := e.printf("- 模块：%s\n", t.Module); err != nil {
				return err
			}
		}
		life := fmt.Sprintf("- 创建：%s（%s，工作流 %s）· 更新：%s", t.CreatedAt, t.CreatedBy, t.Workflow, t.UpdatedAt)
		if t.ClosedAt != "" {
			life += " · 关闭：" + t.ClosedAt
		}
		if err := e.printf("%s\n", life); err != nil {
			return err
		}
		if t.ParentSeq > 0 {
			if err := e.printf("- 父任务：#%d\n", t.ParentSeq); err != nil {
				return err
			}
		}
		if t.Assignee != "" {
			line := "- 指派给：" + t.Assignee
			if t.AssignedBy != "" {
				line += "（派发者 " + t.AssignedBy + "）"
			}
			if t.ClaimState != "" {
				line += " · 接取状态：" + t.ClaimState
			}
			if err := e.printf("%s\n", line); err != nil {
				return err
			}
		}
		if len(t.Labels) > 0 {
			if err := e.printf("- 标签：%s\n", strings.Join(t.Labels, "、")); err != nil {
				return err
			}
		}
		if len(t.Refs) > 0 {
			if err := e.printf("- 引用：%s\n", strings.Join(t.Refs, "、")); err != nil {
				return err
			}
		}
		if t.Description != "" {
			if err := e.printf("\n%s\n", quote(t.Description)); err != nil {
				return err
			}
		}
		if t.Progress != "" {
			if err := e.printf("\n最新进度：\n\n%s\n", quote(t.Progress)); err != nil {
				return err
			}
		}
		if t.Conclusion != "" {
			if err := e.printf("\n结论：\n\n%s\n", quote(t.Conclusion)); err != nil {
				return err
			}
		}
		if len(t.Updates) > 0 {
			if err := e.printf("\n时间线：\n\n"); err != nil {
				return err
			}
			for _, u := range t.Updates {
				who := u.Actor
				if u.ActorWorkflow != "" {
					who += " " + u.ActorWorkflow
				}
				change := ""
				if u.From != "" || u.To != "" {
					change = fmt.Sprintf(" %s → %s", yn(u.From == "", "（无）", u.From), yn(u.To == "", "（无）", u.To))
				}
				if err := e.printf("- %s [%s]%s %s\n", u.At, who, change, oneLine(u.Text)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------- 确认项

func writeConfirmsMD(e *entry, project string, recs []ConfirmRecord) error {
	if err := e.printf("# 确认项：%s\n\n共 %d 条确认项（含待答与已答）。Q 编号只在各自的工作流内唯一。\n", oneLine(project), len(recs)); err != nil {
		return err
	}
	for _, c := range recs {
		if err := e.printf("\n## %s · %s\n\n", c.Ref, oneLine(c.Title)); err != nil {
			return err
		}
		head := fmt.Sprintf("- 工作流：%s · 类型：%s · 风险：%s · 状态：%s%s", c.Workflow, c.Kind, c.Risk, c.Status, yn(c.Multi, " · 多选", ""))
		if err := e.printf("%s\n- 创建：%s（%s）", head, c.CreatedAt, c.CreatedBy); err != nil {
			return err
		}
		if c.AnsweredAt != "" {
			if err := e.printf(" · 答复：%s", c.AnsweredAt); err != nil {
				return err
			}
		}
		if err := e.printf("\n"); err != nil {
			return err
		}
		if c.TaskSeq > 0 {
			if err := e.printf("- 关联任务：#%d\n", c.TaskSeq); err != nil {
				return err
			}
		}
		if c.DocKey != "" {
			if err := e.printf("- 关联文档：%s%s\n", c.DocKey, yn(c.Anchor != "", " "+c.Anchor, "")); err != nil {
				return err
			}
		}
		if c.Body != "" {
			if err := e.printf("\n%s\n", quote(c.Body)); err != nil {
				return err
			}
		}
		if len(c.Options) > 0 {
			if err := e.printf("\n选项：\n\n"); err != nil {
				return err
			}
			chosen := map[string]bool{}
			if c.Answer != nil {
				for _, id := range c.Answer.Options {
					chosen[id] = true
				}
			}
			for _, o := range c.Options {
				line := fmt.Sprintf("- [%s] `%s` %s", yn(chosen[o.ID], "x", " "), o.ID, oneLine(o.Label))
				if o.Recommended {
					line += "（推荐）"
				}
				if o.Detail != "" {
					line += " —— " + oneLine(o.Detail)
				}
				if err := e.printf("%s\n", line); err != nil {
					return err
				}
			}
		}
		if c.Answer != nil {
			parts := []string{}
			if len(c.Answer.Options) > 0 {
				parts = append(parts, "选 "+strings.Join(c.Answer.Options, "、"))
			}
			if c.Answer.Custom != "" {
				parts = append(parts, "自定义答复："+oneLine(c.Answer.Custom))
			}
			if c.Answer.Note != "" {
				parts = append(parts, "备注："+oneLine(c.Answer.Note))
			}
			parts = append(parts, "签字："+c.Answer.By)
			if err := e.printf("\n答复：%s\n", strings.Join(parts, "；")); err != nil {
				return err
			}
		}
		if c.Escalation != nil || c.Addressee != "" {
			line := "路由："
			if c.Addressee != "" {
				line += "曾送主会话（" + c.Addressee + "）"
			}
			if c.Escalation != nil {
				line += "；转交给用户（" + c.Escalation.By + "）：" + oneLine(c.Escalation.Note)
			}
			if err := e.printf("\n%s\n", line); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------- 会话轮次

func writeSessionMD(e *entry, r SessionRecord) error {
	title := oneLine(r.Title)
	if title == "" {
		title = "（无标题）"
	}
	if err := e.printf("### %s · %s · %s\n\n", r.At, title, r.Status); err != nil {
		return err
	}
	if r.GitCommit != "" {
		if err := e.printf("交付锚点：%s %s\n\n", r.GitCommit, oneLine(r.GitSubject)); err != nil {
			return err
		}
	}
	if err := e.printf("汇报（会话 %s）：\n\n%s\n\n", r.Session, quote(r.Report)); err != nil {
		return err
	}
	if r.Reply != "" || len(r.Messages) > 0 {
		when := ""
		if r.ReplyAt != "" {
			when = "（" + r.ReplyAt + "）"
		}
		if err := e.printf("用户答复%s：\n\n%s\n\n", when, quote(r.Reply)); err != nil {
			return err
		}
		for _, m := range r.Messages {
			if err := e.printf("%s\n\n", quote(m)); err != nil {
				return err
			}
		}
	}
	if len(r.Images) > 0 {
		names := make([]string, 0, len(r.Images))
		for _, im := range r.Images {
			names = append(names, imageLabel(im))
		}
		if err := e.printf("图片（仅元数据，本体不在包内）：%s\n\n", strings.Join(names, "；")); err != nil {
			return err
		}
	}
	return nil
}

func imageLabel(im ImageRecord) string {
	s := oneLine(im.Name)
	if s == "" {
		s = "（未命名）"
	}
	if im.Width > 0 && im.Height > 0 {
		s += fmt.Sprintf(" %dx%d", im.Width, im.Height)
	}
	if im.Format != "" {
		s += " " + im.Format
	}
	if im.Hash != "" {
		h := im.Hash
		if len(h) > 12 {
			h = h[:12]
		}
		s += " #" + h
	}
	return s
}
