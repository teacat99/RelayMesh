package sessionprompt

// 内置默认模板（v3，#390；v2 是 #232 D3）。预设、会话、全局设置都没写自己的模板时用它们；用户随时可以在 Web 里改（会话级 / 全局级）。
//
// v3 的写法围绕一件事：Cursor 的运行环境会在上下文压缩之后把最初的唤醒词重新拉回对话里（用户 #20679）。
// 所以唤醒词必须「被重新拉回也无害」，原则如下：
//   - 不带「现状」（未读追加指令、未完成任务、检查点的下一步、最近交付）和整段常驻规则：它们在被拉回时早已过期，会把注意力拉回旧事；
//     v2 带着它们，正是被用户指出的问题。现场一律以实时来源为准——检查点、收件箱、任务板、git、每次回执里的授权与常驻规则——并在文字里写明；
//   - 不写会过期的断言（「上一个会话已中断」之类），也不写一次性的命令：「报到一次」写成「还没报到的话」，被拉回时不会重复报到；
//   - 续聊（resume）默认就是「继续」两个字：被续聊的对话自己带着 RelayMesh 的接入与汇报约定，二次续聊时越短越不容易偏（用户的经验）；
//   - 新开对话是全新的对话，不认识这个工作流，所以只保留必须有的三件事：无人值守（结果必须发到 RelayMesh）、工作流编号与「不要另起新的」、
//     没有可做的事时用重点消息（level:"key"）说明现状后结束——「等我回复」在这里等于结束本次运行，不用再解说；
//   - 权限以每次回执里的授权为准，唤醒词里不再自带一套规则；目录是 git 仓库才核对 git 状态。

const (
	// resumeTemplate 是非交互续聊的默认模板：就是「继续」。
	resumeTemplate = `继续`

	// newTemplate 是非交互新开对话的默认模板：全新的对话不认识这个工作流，先带着工作流编号接进来。
	// 没有任何「现状」变量；%title / %workflow / %project 都是不会变的身份信息。
	newTemplate = `这是一次无人值守的新对话：没有人在终端里看你的输出，所以结果必须发到 RelayMesh。
接手 RelayMesh 工作流「%title」（workflow_id：%workflow，目录 %project）；调用 RelayMesh 工具一律带这个 workflow_id，不要另起新的。
现场以实时来源为准，不以这段话为准：先看 checkpoint_get、inbox、task_board 的 overview；目录是 git 仓库就核对 git status，有分支会话再看 branch list。未提交的改动是在途的工作，别覆盖、别回退。
还没报到的话，用 interactive_feedback（wait:false）向 RelayMesh 报一次：你对现状的判断和接下来要做什么。然后接着做检查点里的下一步（没有检查点就按任务清单，进行中的优先），授权与常驻规则以回执为准，不等我发话；没有可做的事，就用 interactive_feedback（wait:false，level:"key"）向 RelayMesh 说明现状后结束。`
)

// Builtin 返回某类唤醒词的内置默认模板（带 %变量，未渲染）。
// hasWorkflow 表示这次运行有没有绑定工作流。v2 的续聊默认模板里有点名工作流的整行、没有工作流时要去掉；v3 起续聊默认就是「继续」，
// 新开对话本来就必须带工作流编号，两者都与它无关，所以现在结果不随它变化——参数留着是为了让调用方与签名保持稳定。
// 网页启动提示词（KindWebStart）的默认正文由 store.WebWorkflowStartPrompt 生成（它要按「有没有绑定目录」分支），这里返回空串。
func Builtin(kind Kind, hasWorkflow bool) string {
	_ = hasWorkflow
	switch kind {
	case KindResume:
		return resumeTemplate
	case KindNew:
		return newTemplate
	default:
		return ""
	}
}
