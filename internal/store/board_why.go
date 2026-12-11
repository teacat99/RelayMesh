package store

import (
	"fmt"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// 归板原因的说明文字。这里只写事实（落在哪张板、为什么）与各出口共用的「下一步」；
// 具体怎么调工具、点哪个按钮，由各个出口（branch list、任务页、指派被拒）按自己的场景补。

// boardPhrase 把工作流落的那张板说成人话：项目板写项目名；独立板通常是自己的，写「自己的独立任务板」。
// 独立板属于别的工作流时（#284：分支沿用主会话的独立板建了任务，之后主会话才登记目录、换去了项目板，分支的任务仍钉在那张独立板上）写明是谁的，
// 免得把「主会话的板」说成「自己的」。
func (w BoardWhy) boardPhrase() string {
	if isProjectBoard(w.Key) {
		if w.KeyProject != "" {
			return "项目 " + w.KeyProject + " 的任务板"
		}
		return "项目任务板（" + w.Key + "）"
	}
	if _, owner, ok := ParseBoardKey(w.Key); ok && owner != "" && w.self != "" && owner != w.self {
		return "工作流 " + owner + " 的独立任务板"
	}
	return "自己的独立任务板"
}

// dirPhrase 说「按目录现在的归属」：只在被钉住时用来对照。
func (w BoardWhy) dirPhrase() string {
	switch w.DirReason {
	case BoardWhyProjectDir:
		return "会话目录现在属于项目 " + w.DirProject
	case BoardWhyNoSessionDir:
		return "会话现在没有带目录"
	default:
		if w.Archived != "" {
			return "会话目录现在属于已归档的项目 " + w.Archived
		}
		return "会话目录现在没有登记进任何项目"
	}
}

// Text 返回一句话事实说明：who 是句子的主语（如「这个分支」「主会话」「这个工作流」「它」），原因里写明被钉住的任务 / 规划节点个数与
// 按目录现在该落的项目，不写「应当」。读不出原因（Code 为空）返回空串。
func (w BoardWhy) Text(who string) string {
	switch w.Code {
	case BoardWhyProjectDir:
		return who + "的会话目录属于项目 " + w.DirProject + "，在这个项目的任务板上"
	case BoardWhyNoSessionDir:
		return who + "还没有带目录的会话（里面的 Agent 连上 RelayMesh 之后才有），所以暂时落在自己的独立任务板上"
	case BoardWhyDirNotRegistered:
		if w.Archived != "" {
			return who + "的会话目录属于已归档的项目 " + w.Archived + "（归档的项目不再算项目任务板），所以落在自己的独立任务板上"
		}
		return who + "的会话目录没有登记进任何项目，所以落在自己的独立任务板上"
	case BoardWhyOwnBoard:
		return who + "是主会话 " + w.From + " 的分支，用户把它的任务板设成了「独立」，所以用自己的独立任务板（不和主会话共用，也派不了单；" +
			"要共用，需要用户在分支的任务页切回「继承主会话任务板」）"
	case BoardWhyInherited:
		board := "项目任务板（" + w.Key + "）"
		switch {
		case isProjectBoard(w.Key) && w.KeyProject != "":
			board = "项目 " + w.KeyProject + " 的任务板"
		case !isProjectBoard(w.Key):
			board = "主会话自己的独立任务板"
		}
		if w.Mode == model.BoardModeInherit {
			return who + "是主会话 " + w.From + " 的分支，用户把它的任务板设成了「继承主会话」，所以用主会话所在的任务板（" + board + "）"
		}
		return who + "是主会话 " + w.From + " 的分支，会话目录没有登记进别的项目，所以沿用主会话所在的任务板（" + board + "）"
	case BoardWhyPinnedByTasks, BoardWhyPinnedByModules:
		what := fmt.Sprintf("%d 个任务", w.Pinned)
		if w.Code == BoardWhyPinnedByModules {
			what = fmt.Sprintf("%d 个规划节点", w.Pinned)
		}
		return fmt.Sprintf("%s名下已有 %s 钉在%s上，所以一直用这张板（%s的%s）；已有的任务不会因为目录归属变化而自动换板——"+
			"换板会改任务编号，只能经用户确认的显式合并，这个功能目前还没有",
			who, what, w.boardPhrase(), who, w.dirPhrase())
	}
	return ""
}

// NotSharedAdvice 是「分支与主会话不在同一张项目板上」时的下一步（只写能做的事）：proj 是「主会话所在的项目」的说法
// （写给主会话的智能体用「你所在的项目」，写进就绪度的用「主会话所在的项目」）。原因读不出来时给出通用的一句。
func (a *BranchAssign) NotSharedAdvice(proj string) string {
	if a.MainBoardReason != "" {
		if IsBoardPinned(a.MainBoardReason) {
			return "主会话自己名下已有任务把它钉在别的板上，目录登记也换不了板：要派单需要用户决定，" +
				"把主会话与分支放到同一个项目的板上（比如清空主会话名下的任务和规划节点后重建，旧编号作废）"
		}
		if a.BoardReason == BoardWhyInherited {
			// 分支沿用主会话的板：只要主会话落到项目板上，没有自己任务的分支就跟着到同一张板，不用再登记分支的目录。
			return "请用户在项目页把主会话的会话目录登记进项目；分支名下没有自己的任务时会自动沿用主会话的板，不需要再登记分支的目录。" +
				"登记完成之前，不要让主会话或分支先建任务或规划节点——已有任务会把工作流钉在独立板上，之后登记目录也不会自动换板"
		}
		return "请用户在项目页把主会话的会话目录登记进项目，并把分支的会话目录登记进同一个项目，之后才能派单"
	}
	switch a.BoardReason {
	case BoardWhyOwnBoard:
		// 用户显式选的（#379）：问题不在目录登记，登记也改不了；只有用户在分支的任务页切回「继承」才共板。
		return "用户把这个分支的任务板设成了「独立」，所以它和主会话不共用任务板、派不了单；要派单需要用户在分支的任务页把任务板切回「继承主会话任务板」" +
			"（切换时它独立板上已有的任务，由用户选择合并进主会话的板或删除）"
	case BoardWhyInherited:
		return "分支沿用的是主会话的板，而主会话自己不在项目任务板上：请用户在项目页把主会话的会话目录登记进项目，之后才能派单"
	case BoardWhyNoSessionDir:
		return "分支里的 Agent 连上 RelayMesh 之后才有会话目录；请用户在项目页把它的目录登记进" + proj + "，之后才能派单。" +
			"登记完成之前，不要让它先建任务或规划节点——已有任务会把它钉在独立板上，之后登记目录也不会自动换板"
	case BoardWhyDirNotRegistered:
		return "请用户在项目页把它的会话目录登记进" + proj + "，之后才能派单。" +
			"登记完成之前，不要让它先建任务或规划节点——已有任务会把它钉在独立板上，之后登记目录也不会自动换板"
	case BoardWhyProjectDir:
		return "请用户在项目页把它的会话目录改登记到" + proj + "（它现在登记在另一个项目里），之后才能派单"
	case BoardWhyPinnedByTasks, BoardWhyPinnedByModules:
		return "登记目录换不了板（已有任务不会自动搬家），这个分支暂时派不了单；要让它能被派单需要用户决定：" +
			"清空它名下的任务和规划节点后重建（旧编号作废），或等「并入项目板」功能上线"
	}
	return "请用户在项目页把它的会话目录登记进" + proj + "（分支名下已有任务或规划节点时，目录登记之后也不会自动换板）"
}
