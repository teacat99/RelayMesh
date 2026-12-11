package termproto

// GuiAdvice 返回「看到这个错误码，你要做什么」：一句中文，直接给在主机前 / 网页前的人看。没有可做的事的码返回空串
// （目前只有 bad_request：那是调用方写错了请求，不是用户能处理的事）。
//
// 文字刻意只写**人能做的下一步**，不重复错误本身（错误本身已经在 Msg / Detail 里）；不猜 Cursor 的内部原因，拿不准的写成「等几秒再试」
// 或「用 probe 校准选择器」。每个新增的错误码都必须在这里补一句（gui_advice_test.go 会检查）。
func GuiAdvice(code string) string { return guiAdvice[code] }

// guiAdviceNone 是明确不需要建议的码，以及为什么。
var guiAdviceNone = map[string]string{
	GuiErrBadRequest: "请求的形状不合规是调用方的问题，不是用户能处理的事",
}

const (
	adviceProbe = "在那台主机上运行 relaymesh-agent gui-wake probe 看哪几项自检偏离"
	adviceWait  = "等几秒再试"
)

var guiAdvice = map[string]string{
	GuiErrDisabled:     "这台主机还没有开启 GUI 唤醒：由主机所有者在那台主机上运行 relaymesh-agent gui-wake enable --allow probe,resume,new（Hub、网页都改不了它）。",
	GuiErrOpNotAllowed: "主机的同意文件没有允许这个动作：由主机所有者在那台主机上重新运行 relaymesh-agent gui-wake enable，用 --allow 列出要允许的动作（probe、resume、new）。",
	GuiErrDenied:       "这台主机用 --deny-model-exec 一票否决了模型访问：只有主机所有者去掉这个开关才能放开。",
	GuiErrBusy:         "这台主机正有另一个 GUI 动作在进行：等它结束再试。",
	GuiErrBadEndpoint:  "同意文件里的 endpoint 写法不对（必须是 http://127.0.0.1:<端口>）：在那台主机上重新运行 relaymesh-agent gui-wake enable --endpoint http://127.0.0.1:<端口>。",
	GuiErrNoEndpoint:   "连不上 Cursor 的调试端口：确认 Cursor 开着，并且是带 --remote-debugging-port=<端口>（与同意文件里的 endpoint 一致）启动的；改了启动方式要重启 Cursor。",
	GuiErrNoPage:       "端点上没有「Cursor Agents」窗口：在那台主机的 Cursor 里切到 Agents 窗口并保持打开，再试。",

	GuiErrAmbiguousPage:     "有多个「Cursor Agents」窗口，Agent 不会挑第一个：在那台主机上关掉多余的，只留一个。",
	GuiErrSelectorInvalid:   "同意文件 selectors 里有写法不对的选择器：在那台主机上检查 gui-wake.json 的 selectors，或删掉覆盖项。",
	GuiErrSelectorMissing:   "Cursor 界面里找不到必需的元素（可能改版了）：" + adviceProbe + "，再在 gui-wake.json 的 selectors 里校准。",
	GuiErrSelectorAmbiguous: "界面里本该唯一的元素匹配到了多个（Agent 不会挑一个）：先在窗口里把重复的东西关掉；一直这样就" + adviceProbe + "并校准选择器。",

	GuiErrNoSuchConversation: "侧栏里找不到这个会话：确认目标主机对不对；会话被删除或归档了就重新绑定目标。",
	GuiErrRepoMismatch:       "会话所在的仓库分组与目标里填的 repo 不一致：改目标里的 repo，或清空它。",
	GuiErrRepoNotFound:       "侧栏里没有这个仓库分组：先在那台主机的 Cursor 里把这个仓库的目录打开一次，让它出现在 Agents 侧栏里；或检查目标里 repo 的写法。",
	GuiErrNotSelected:        "点了会话但窗口没有选中它（Cursor 可能正忙）：" + adviceWait + "；一直这样就在窗口里手动点一下它，看它能不能被选中。",
	GuiErrShellNotMounted:    "会话面板没有在时限内加载出来（Cursor 可能正忙或卡住）：等它空闲后再试。",

	GuiErrConversationBusy:         "这个会话正在运行：等它停下来再唤醒（唤醒词只发给空闲的会话）。",
	GuiErrConversationStateUnknown: "读不到这个会话是在运行还是已停止（不会当作已停止）：在窗口里看一眼它的状态，必要时" + adviceProbe + "并校准选择器。",
	GuiErrDraftPresent:             "输入框里已有没发出去的内容（目标会话的草稿，或一个残留的新会话输入框）：先在那台主机上发送或清空它。",
	GuiErrForegroundDraft:          "你正在前台的会话输入框里写东西，Agent 不会抢焦点：先发送或清空它，或者切到别的会话再试。",
	GuiErrBlockedDialog:            "窗口里有对话框 / 确认框挡着：先在那台主机上处理掉它。",

	GuiErrFocusFailed:  "输入框没能获得焦点：把 Cursor 窗口放到前台，别让别的窗口抢走焦点，再试。",
	GuiErrInputFailed:  "输入的文字与期望不一致（没有发送）：等 Cursor 空闲再试；反复出现就" + adviceProbe + "并校准选择器。",
	GuiErrSendDisabled: "发送按钮没有变成可用（会话可能正在运行，或输入被拒绝）：看看窗口里的状态，再试。",

	GuiErrNewAgentMissing:    "该仓库分组里找不到「New Agent」按钮：在侧栏里把这个分组展开；Cursor 改版时需要校准选择器（" + adviceProbe + "）。",
	GuiErrNewAgentAmbiguous:  "该仓库分组里有多个「New Agent」按钮，Agent 不会挑一个：先在窗口里确认这个仓库只出现一个分组；仍然如此就校准选择器（" + adviceProbe + "）。",
	GuiErrNewAgentDisabled:   "该仓库分组里的「New Agent」按钮当前不可用（Cursor 正忙或还没加载完）：" + adviceWait + "。",
	GuiErrNewComposerMissing: "点了「New Agent」但没有出现新的输入框：等 Cursor 空闲再试；反复出现就" + adviceProbe + "并校准选择器。",
	GuiErrNewIDUnresolved:    "新会话可能已经发出，但认不出新的会话行：到那台主机的窗口里找一找（Agent 不会重试）。",
	GuiErrNewIDAmbiguous:     "新会话已经发出，但侧栏里多出不止一行，Agent 不按顺序猜：到窗口里找到它并核对。",

	GuiErrLocalIO: "主机上读写本地文件失败（幂等表写不进去时宁可不动手）：检查那台主机上 Agent 数据目录的剩余空间与权限。",

	GuiErrOutcomeUnknown: "点了发送，但没有取到发送证据：到那台主机的窗口里核对是否已经发出，不要重复发送。",
	GuiErrDuplicate:      "同一个请求已经开始过，结果不明：到那台主机的窗口里核对，不要重试。",
	GuiErrTimeout:        "动作超过了总时限（Cursor 可能很忙或卡住）：已经点过发送的先到窗口里核对；没点过的可以稍后再试。",
	GuiErrCDP:            "与 Cursor 的调试通道出错（连接、协议或页面脚本异常）：确认 Cursor 正常运行后再试；反复出现请看 Agent 日志。",
}
