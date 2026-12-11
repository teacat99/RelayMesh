// Package deeplink 统一生成站内深链：推送（ntfy）、浏览器通知、群聊提醒点开之后落在哪里，都由这里出地址。
//
// 它是 Hub 与网页之间「链接契约」的 Go 一侧；另一侧是网页的路由表与各页面读的查询参数。契约一览（同一份写在 docs/notifications.md）：
//
//	/?wf=<工作流>&s=<会话>        主界面：选中工作流，再选中其中那一条会话（只给 s 也行）   useNotifyRuntime.openDeepLink
//	/?wf=<工作流>&q=Q<N>          主界面：选中工作流并点名那张确认卡（q 只认 Q 加整数）       同上
//	/group/<群>                   群聊页
//	/work/<工作流>?task=<编号>    项目任务页，打开那个任务的详情（编号是数据库编号，不是界面上的 #N）  WorkPage.consumeTaskQuery
//	/work/<工作流>?quick=offered  项目任务页，套上「待接取」筛选                             WorkPage.consumeQuickQuery
//	/exec                         ExecMesh 终端页
//	/exec/r/<线程键>?run=<运行>   模型线程页，展开并滚到那次运行的卡片                       ExecThreadView.focusRequested
//
// 约定的两头各有一道守卫：本包的 golden 用例逐条核对「生成出来的地址」，frontend/src/lib/deepLinks.test.ts 读同一份 golden，
// 核对网页的路由表里有这些路径、对应页面确实在读这些参数——任何一头改了名字，另一头的测试先红。
package deeplink

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Exec 是 ExecMesh（终端与模型执行）的入口页。
const Exec = "/exec"

// confirmRef 与网页一致（lib/notifyBus.ts deepLinkTarget 里的 /^Q[1-9]\d{0,5}$/）：确认项引用只认「Q 加不带前导 0 的整数」，
// 别的写法网页不点名；这里同样不带，免得发出去一个点不开的参数。
var confirmRef = regexp.MustCompile(`^Q[1-9][0-9]{0,5}$`)

// Home 打开主界面：给了工作流就选中它，再给会话就选中那一条（只给会话也行）。都没有就是首页本身。
func Home(workflowID, sessionID string) string {
	return withQuery("/", "wf", workflowID, "s", sessionID)
}

// Confirm 打开主界面里的某个工作流并点名一张确认卡（ref 形如 Q23）；ref 不是「Q 加整数」时只打开工作流。
func Confirm(workflowID, ref string) string {
	ref = strings.TrimSpace(ref)
	if !confirmRef.MatchString(ref) {
		ref = ""
	}
	return withQuery("/", "wf", workflowID, "q", ref)
}

// Group 打开群聊页；没有群编号时打开群列表。
func Group(groupID string) string {
	id := strings.TrimSpace(groupID)
	if id == "" {
		return "/group"
	}
	return "/group/" + url.PathEscape(id)
}

// WorkTask 打开项目任务页并弹出一个任务的详情。taskID 是任务的数据库编号（API 里的 id），不是界面上写的 #N（板内序号）：
// 用错了会打开别的任务。taskID 为 0 时只打开任务页。
func WorkTask(workflowID string, taskID uint64) string {
	link := workPath(workflowID)
	if taskID == 0 {
		return link
	}
	return link + "?task=" + strconv.FormatUint(taskID, 10)
}

// WorkOffered 打开项目任务页并套上「待接取」快捷筛选（多个指派久无人接时用）。
func WorkOffered(workflowID string) string {
	return workPath(workflowID) + "?quick=offered"
}

// ExecRun 打开模型线程页并点名一次运行：展开那张卡片、滚到视野中央。没有线程键时退回 ExecMesh 入口页（线程页没有键打不开）。
func ExecRun(threadKey, runID string) string {
	key := strings.TrimSpace(threadKey)
	if key == "" {
		return Exec
	}
	return withQuery(Exec+"/r/"+url.PathEscape(key), "run", runID)
}

// Join 把站内路径接到「点击打开的地址」后面：一般填控制台的外部访问地址，也可以带子路径与查询串。
//
//   - base 为空：返回空串（点击没有动作）；link 不是站内路径（空、不以单个 / 开头）：原样返回 base；
//   - 两段路径各自保持原来的转义形式再接起来——link 里已经转义过的部分（%E4%B8%AD、%20、%2F）不会被再转义一遍，
//     否则「工作流编号里有空格或中文」的链接会变成 %25E4…，点开找不到项目；
//   - 查询串接在 base 自带的查询串后面（用 & 连接）；base 无法解析时不拼接。
func Join(base, link string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return ""
	}
	if link == "" || link[0] != '/' || strings.HasPrefix(link, "//") {
		return base
	}
	bu, err := url.Parse(base)
	if err != nil {
		return base
	}
	lu, err := url.Parse(link)
	if err != nil {
		return base
	}
	rawPath := strings.TrimRight(bu.EscapedPath(), "/") + lu.EscapedPath()
	path, err := url.PathUnescape(rawPath)
	if err != nil {
		return base
	}
	bu.Path, bu.RawPath = path, rawPath
	switch {
	case lu.RawQuery == "":
	case bu.RawQuery == "":
		bu.RawQuery = lu.RawQuery
	default:
		bu.RawQuery += "&" + lu.RawQuery
	}
	return bu.String()
}

func workPath(workflowID string) string {
	id := strings.TrimSpace(workflowID)
	if id == "" {
		return "/work"
	}
	return "/work/" + url.PathEscape(id)
}

// withQuery 在 path 后面按给定顺序接 key=value 查询串：值为空（或只有空白）的键整个省略，值先去首尾空白再转义。
// 固定顺序（而不是 url.Values.Encode 的按键名排序）让生成的链接稳定、好读：先工作流，再会话 / 确认项。
func withQuery(path string, kv ...string) string {
	var b strings.Builder
	b.WriteString(path)
	sep := byte('?')
	for i := 0; i+1 < len(kv); i += 2 {
		v := strings.TrimSpace(kv[i+1])
		if v == "" {
			continue
		}
		b.WriteByte(sep)
		sep = '&'
		b.WriteString(kv[i])
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(v))
	}
	return b.String()
}
