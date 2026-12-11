package guide

// registry 是手册的主题登记表（按阅读顺序）。docs/ 下每新增一个 .md 都必须在这里登记（guide_test 守着）：
// 这样「哪些文档算手册、它回答什么问题」永远是一次有意识的决定，而不是目录里碰巧多了个文件。
//
// Summary 写成读者会怎么问的样子：智能体靠 list 的摘要决定读哪一篇，靠 search 的关键词找小节。
var registry = []Topic{
	{
		ID: "overview", File: "overview.md", Title: "功能地图",
		Summary:  "RelayMesh 是什么、按权限有哪些 MCP 工具、每件事去 Web 的哪里做、该读哪一篇手册。不知道从哪里开始时先读它。",
		Keywords: []string{"总览", "入门", "介绍", "功能地图", "能做什么", "工具列表", "tools", "从哪里开始", "入口", "页面", "导航"},
	},
	{
		ID: "faq", File: "faq.md", Title: "常见问题与排错",
		Summary:  "智能体接入后最常遇到的问题：看不到某个工具、被拒绝（403 / 不允许）、等不到回复、收件箱 / 任务板 / 文档怎么用、该去问谁。",
		Keywords: []string{"问题", "报错", "排错", "troubleshooting", "not allowed", "denied", "拒绝", "看不到", "怎么办", "不会用"},
	},
	{
		ID: "projects-and-access", File: "projects-and-access.md", Title: "项目、知识库与授权",
		Summary:  "项目是什么（把目录归成一组）、项目知识库与模块、访问控制三档（关闭 / 仅审计 / 强制执行）、授权范围与角色、谁是项目管理 Agent。",
		Keywords: []string{"project", "项目", "acl", "grant", "授权", "访问控制", "审计", "enforce", "audit", "role", "角色", "管理 Agent", "知识库", "模块", "权限不足"},
	},
	{
		ID: "shared-task-board", File: "shared-task-board.md", Title: "共享任务板",
		Summary:  "任务与规划树（模块 / 功能）、任务状态与阶段（含「评审」：等用户评审 / 拍板或评估中的活跃任务，不挡收尾但一直被点名，与进行中 / 验证中 / 暂缓的分工；暂缓必须写明怎么回来（resume_when / 前置 / 不早于），决定不做了就置「已废弃」abandoned：不计入完成度与分母、默认折叠）、同一项目的工作流共用一张板、工作流在哪张板上（由会话目录决定；名下有了任务就钉在原来的板上，之后登记目录也不会自动换板）、指派 / 接取 / 交付 / 验收协议、管理 Agent 与普通 Agent 各能做什么；任务的计划字段（截止 due_at、不早于 not_before、前置 blocked_by，以及现算的已逾期 / 被阻塞 / 可开工状态，只改计划字段不算进展）；digest 动作（确定性的 Markdown 任务摘要，截止与前置写绝对值）与异步会话回执 / inbox 里的 track: 追踪行（进行中久未更新、临近或已逾期的截止、可开工的任务、父任务待收口、在等用户的确认卡，阈值与开关在通知偏好里）。",
		Keywords: []string{"task_board", "任务", "任务板", "看板", "task", "指派", "分配", "派任务", "认领", "assign", "assignee", "claim", "接取", "交付", "deliver", "验收", "board", "module", "规划", "workflow_context", "独立任务板", "钉住", "换板", "归板", "board_reason", "评审", "user_review", "等你", "评估中", "任务状态", "暂缓", "shelved", "废弃", "已废弃", "abandoned", "不做了", "恢复条件", "resume_when", "怎么回来", "父任务", "子任务", "awaiting_user", "digest", "摘要", "STATE", "OPEN", "track:", "追踪行", "久未更新", "待收口", "孤儿父任务", "stale_working", "orphan_parents", "pending_asks", "track_off", "track_stale_minutes", "due_at", "not_before", "blocked_by", "截止", "逾期", "不早于", "前置", "可开工", "due_watch", "ready_tasks", "overdue", "due_state", "blocked_on", "计划字段", "队列视图", "队列", "queue", "next:", "下一步", "先做哪个", "优先级", "排序规则", "久无更新"},
	},
	{
		ID: "credentials-and-permissions", File: "credentials-and-permissions.md", Title: "凭据与权限位",
		Summary:  "MCP 令牌（凭据）有哪些权限位、每一位开放哪些工具、令牌档位、能力 URL、弱令牌规则、运行预设权限位；工具看不到或不允许时先查这里。",
		Keywords: []string{"token", "令牌", "credential", "凭据", "permission", "permissions", "权限", "权限位", "tools/list", "capability", "能力 URL", "launcher", "preset_run", "运行预设", "弱令牌", "weak", "usage_guide"},
	},
	{
		ID: "confirm-items", File: "confirm-items.md", Title: "确认项（async_ask）",
		Summary:  "不阻塞的提问、计划确认与文档决策卡：怎么提问、风险分级与硬规则、用户在哪里回答、答复怎么回到你手里。",
		Keywords: []string{"async_ask", "确认项", "确认", "提问", "question", "plan", "决策卡", "default_option", "Q12", "ask"},
	},
	{
		ID: "async-mode", File: "async-mode.md", Title: "异步对话模式",
		Summary:  "发完进度就继续干活：wait:false 与收尾判定（回执 wrapup: 行、stop hook 追问、本次放行；没有回复窗口）、什么时候该等什么时候不该等、严格收尾门（本会话名下未完成任务清零才能收尾；评审 / 暂缓不挡收尾、要写缘由，评审会一直被点名）、授权档位、界面里能看到什么。",
		Keywords: []string{"async", "异步", "回复窗口", "wait", "window", "interactive_feedback", "非阻塞", "进度通知", "notice", "收尾门", "收尾", "暂缓", "shelved", "评审", "user_review", "等你", "strict_wrapup", "release-gate", "本次放行", "wrapup_gate", "next:", "下一步", "wrapup", "收尾判定", "stop hook", "stop_followup", "追问"},
	},
	{
		ID: "inbox", File: "inbox.md", Title: "追加指令收件箱",
		Summary:  "用户在你工作期间追加的消息怎么送达：inbox 读取、inbox_ack 确认、inbox_get 按编号重读、三层提醒、引用某条回复、Cursor hook 的安装与排错。",
		Keywords: []string{"inbox", "inbox_ack", "inbox_get", "追加", "收件箱", "hook", "提醒", "撤回", "reminder"},
	},
	{
		ID: "branch-sessions", File: "branch-sessions.md", Title: "分支会话",
		Summary:  "把岔出去的一块工作做成独立会话：主会话与分支的关系规则（一层、数量与限额）、向主会话开放的范围（含「改参数」四个档位：放宽要验证密码、收紧不要，总闸关着时放宽的项被压回）、branch 工具（list / create / say / read / close，以及主会话处理分支请示用的 answer / escalate）、决策路由（分支的 async_ask 请示先送主会话定夺、转交、超时自动转交、L2 兜底、先到先得）、session_params 工具（主会话在用户开放的档位内改分支的常驻规则 / 阶段 / 标题 / 唤醒词 / 异步开关：全有或全无、每小时 30 项、分支回执里的 params: 行、用户登录即可撤销）、主会话唤醒分支（用户在分支面板里打开「启动」并且有指向分支的续聊预设，主会话才能用 preset_run 运行它；没打开时预设仍列出但 can_run 为否、branch_launch_closed；别的管理 Agent 看不到；每次调用现查、关掉立刻被拒）、branch list 里每个分支的状态一览（agent_state / open_tasks / launch）、主会话给分支派任务（用户在分支面板里打开「任务」派单——不用再验证密码——并且两边在同一张项目任务板上，主会话才能用 assignee 把自己建的任务派给自己的活动分支；分支接取、交付后由主会话验收；派单不会叫醒分支；每次调用现查；结束分支时没做完的任务退回主会话；branch list 里的 assign 与分支一侧的 tasks_from_main；不在同一张板时 assign 的 board_reason / board_note 写明真实原因——分支沿用的主会话自己没落在项目板上、登记在别的项目、已有任务或规划节点钉住了原来的板，后一种登记目录也换不了板）、分支默认沿用主会话的任务板（目录没登记进别的项目的分支不用登记目录就和主会话同板；对主会话和别人建的任务只读，能新建自己的任务、往规划树追加节点、接手派给自己的任务，与项目权限档位无关；结束之后仍是只读别人的客人）、分支任务页顶部的「任务板」开关（用户在网页上选「继承主会话任务板」或「独立任务板」：独立模式下分支有自己的任务单、主会话不能给它派单，board_reason 是 own_board；从独立切回继承时独立板上的内容要处理——并入主会话的板（任务接在现有编号之后重新编号、旧编号作废）或永久删除（无法恢复、二次确认、编号不复用）；只在关系生效期间有效、只能在网页上切、留审计）、分支的内容只显示在分支自己的页面上、主会话页头只给「待答 N」徽标、回执里的 branch: 行、分支消息在收件箱里的样子、用户发言抄送主会话、branch-link 运维命令。",
		Keywords: []string{"branch", "分支", "分支会话", "主会话", "拆分", "岔出去", "并行会话", "子会话", "say", "请示", "抄送", "branch-link", "branch-unlink", "开放范围", "visible", "collab", "managed", "answer", "escalate", "定夺", "决策路由", "转交", "代答", "分支请示", "pending_asks", "async_ask", "session_params", "改参数", "参数档位", "resident_phase", "压回", "params:", "preset_run", "branch_launch_closed", "唤醒分支", "分支启动", "状态一览", "agent_state", "open_tasks", "派单", "派任务", "任务派单", "分支任务", "assignee", "tasks_from_main", "returned_tasks", "board_shared", "board_reason", "board_note", "board_tip", "main_board_reason", "pinned_by_tasks", "pinned_by_modules", "dir_not_registered", "no_session_dir", "project_dir", "钉住", "归板", "换板", "不在这张任务板上", "不同板", "inherited", "沿用主会话", "沿用任务板", "继承任务板", "board_why", "分支只读", "客人", "待答", "任务板开关", "board_mode", "own_board", "继承主会话任务板", "切换任务板", "并入主会话", "永久删除"},
	},
	{
		ID: "session-prompts", File: "session-prompts.md", Title: "会话提示词：常驻规则与唤醒词",
		Summary:  "用户为某个会话写的常驻规则：回执头里的 resident: 行、改过后只提醒一次、上下文压缩后的恢复路径、resident_get 只读取回、不能放宽 auth: 授权、在 Web 哪里写、模板与历史版本；以及唤醒词（Hub 叫醒你或接入新对话时发给你的那段话）：四类、预设 > 会话模板 > 全局覆盖 > 内置默认四层、%变量清单、预览与限制。",
		Keywords: []string{"resident", "resident_get", "常驻", "常驻规则", "常驻指令", "会话提示词", "会话规范", "提示词", "模板", "刚更新", "上下文压缩", "规矩", "rev", "唤醒词", "唤醒", "wake", "续聊", "新开对话", "启动提示词", "%workflow", "%inbox", "变量"},
	},
	{
		ID: "project-docs", File: "project-docs.md", Title: "项目文档库",
		Summary:  "project_docs 工具：保存设计 / 决策 / 运行手册，按路径与章节读写，决策卡、历史版本与链接，老文档并入项目知识库。",
		Keywords: []string{"project_docs", "文档", "design", "决策", "section", "expected_rev", "知识库", "export", "import", "artifact"},
	},
	{
		ID: "notifications", File: "notifications.md", Title: "手机 / 桌面推送（ntfy）",
		Summary:  "给用户发推送：快速开始、自建 ntfy 与访问控制、推送内容与时机、防打扰与可靠性、常见问题。",
		Keywords: []string{"ntfy", "推送", "通知", "push", "手机", "notification"},
	},
	{
		ID: "capsule-reminder", File: "capsule-reminder.md", Title: "恢复胶囊提醒",
		Summary:  "恢复胶囊久没更新时怎么提醒：四条触发规则（距上次保存多久、累计多少轮、每天固定时刻、阶段 / 交付又变了）、三个渠道（智能体回执里的 capsule: 行、会话页黄条、手机推送）、冷却、生效时段 / 星期 / 时区、稍后提醒与「提醒智能体」、对单个会话单独设置、设置页的实时清单、接口与排错。",
		Keywords: []string{"恢复胶囊", "胶囊", "checkpoint_save", "capsule", "capsule:", "capsule_due", "主动提醒", "提醒保存", "久没更新", "黄条", "稍后提醒", "今天不再提醒", "提醒智能体", "冷却", "生效时段", "静默时段", "固定时刻", "定点", "时区", "上下文压缩", "压缩", "没存", "忘了存", "capsule-reminders", "capsule_reminder_changed", "RELAYMESH_CAPSULE_SCAN_MS"},
	},
	{
		ID: "terminal-operations", File: "terminal-operations.md", Title: "远程终端与模型执行（运维手册）",
		Summary:  "ExecMesh：升级与回滚、数据放在哪里、SSH 网关、终端启动器（含项目管理 Agent 运行预设 8.12、预设的对话来源 新会话 / 最近会话 / 指定会话 8.13）、长任务、输出追赶、Android 手机 / 平板上的 Agent（第 12 节：侧载 APK 接入、本机开关、保持在线、没有真机验证的项）、第三种启动器的实验原型 Cursor SDK 垫片 relaymesh-sdk-agent（第 13 节：桥就是 @cursor/sdk、Key、Max 守卫——Max 是变体的属性、默认严格核对公开目录、会话续接、禁用子 Agent、没有逐条审批、内存与并发——默认不限、真桥实测数据、hook 实测、退出码）等。很长，请用 search 找小节或用 section 读。",
		Keywords: []string{"terminal", "ExecMesh", "exec", "终端", "ssh", "启动器", "launcher", "preset", "预设", "headless", "无人值守", "启用 Agent", "agent", "主机", "升级", "回滚", "data", "数据目录", "android", "安卓", "手机", "apk", "特权主机", "root 主机", "su", "Magisk", "KernelSU", "DroidDeck", "proot", "sudo", "假 root", "fake root", "仅当前用户", "--user", "--yes", "身份", "机器码", "relaymesh-sdk-agent", "cursor sdk", "sdk bridge", "cursor-sdk-bridge", "垫片", "第三种启动器", "Max 开关", "RELAYMESH_SDK_MAX", "RELAYMESH_SDK_KEY_FILE", "RELAYMESH_SDK_MODEL", "RELAYMESH_SDK_MAX_RUNS", "RELAYMESH_SDK_RSS_LIMIT_MB", "RELAYMESH_SDK_MAX_CHECK", "RELAYMESH_SDK_BACKEND_URL", "RELAYMESH_SDK_KEY_IN_ENV", "Max Mode", "isMaxMode", "Max 守卫", "local_memory_limit", "local_queue_timeout", "disallowedTools"},
	},
	{
		ID: "execmesh-migration", File: "execmesh-migration.md", Title: "从独立 ExecMesh 迁移",
		Summary:  "三种令牌档位、原生与兼容工具名、人工批准流程、能力 URL、SSH 主机、远程文件（terminal_files）、命令在主机上如何执行。",
		Keywords: []string{"execmesh", "terminal_exec", "terminal_files", "兼容命名", "能力 URL", "capability", "ssh", "批准", "approval", "目标", "target"},
	},
	{
		ID: "oauth", File: "oauth.md", Title: "OAuth 2.1 授权服务器",
		Summary:  "为只能填网址的连接器提供 OAuth：环境变量、发现端点、范围、用户批准、客户端注册，以及授权后在凭据管理里调整权限、撤销授权。",
		Keywords: []string{"oauth", "授权服务器", "connector", "连接器", "discovery", "客户端注册", "撤销授权", "凭据管理", "oauth_credential_no_token"},
	},
	{
		ID: "project-migration", File: "project-migration.md", Title: "项目迁移与工作流改绑",
		Summary:  "目录或主机变了、工作流「丢了」时怎么迁移与改绑、安全与回滚、注意事项。",
		Keywords: []string{"迁移", "改绑", "workflow", "目录变了", "rebind", "项目目录", "丢了"},
	},
	{
		ID: "project-archive", File: "project-archive.md", Title: "项目归档（导出）",
		Summary:  "怎么把一个项目的群聊、任务、确认项、追加指令、会话汇报和文档完整导出成压缩包：网页与接口入口、给脚本与智能体用的 MCP 工具 project_archive（定时备份、一次性下载网址、限额）、整项目增量备份（since、基线、离线 relaymesh archive verify / merge）、包里有什么、清单与校验、按群续导、不包含什么、限制与排错。",
		Keywords: []string{"归档", "archive", "导出", "export", "备份", "backup", "manifest", "清单", "after_seq", "续导", "jsonl", "_unmigrated", "离开 RelayMesh", "脱离", "重建", "project.export", "project_archive", "定时备份", "脚本备份", "下载网址", "ticket", "archive.grant", "增量", "增量备份", "incremental", "since", "基线", "baseline", "tombstones", "墓碑", "archive verify", "archive merge", "baseline_missing", "since_conflict"},
	},
	{
		ID: "search", File: "search.md", Title: "全文搜索",
		Summary:  "一个入口（Ctrl+K / ⌘K）同时搜项目文档、任务、确认项、会话汇报与群消息：范围与类型筛选、查询写法（中英文怎么匹配、单个汉字为什么搜不了）、排序与片段、搜哪些字段、索引怎么建与怎么开关（RELAYMESH_SEARCH_INDEX）、性能与资源，以及可选的语义检索（默认关闭；在线嵌入服务的地址 / 模型 / 每日 token 上限、API Key 加密保管与 master.key、密钥绑定主机、出站防护与「允许 http 与内网地址」、测试连接与用量；总开关 + 逐个勾选项目 + 允许的内容类型才会发出内容、发出前隐去密钥、取消勾选立即删向量、暂停 / 继续 / 立即检查、模型或维度变了要确认重建、清除全部向量、状态与额度、哪些内容没有被完整嵌入（因过长只嵌入了前面一部分 / 补后半部分被拒绝 / 整条被拒绝 / 内容太短，设置页「查看未完整嵌入的条目」，单条上限 600 块）、全局搜索里的「意思相近」分组与覆盖率页脚），以及智能体自己的只读检索工具 search（在所属项目里一次查文档 / 任务 / 确认项 / 会话汇报，keyword / semantic / both 三种模式，只返回引用与不超过 200 字的片段；「设置 → 搜索 → 智能体检索」里的两个开关、限额、项目权限档位、审计、unavailable / throttled / no_project 怎么办）、页面里原有的搜索与全局搜索的规则差别、「页面搜索走全文索引」开关（页面里的搜索分阶段改用同一份索引：候选集上限 5000、页面自己的筛选求交、不能用索引时自动回退原来的搜索与 switch_off / index_off / building / too_short / too_many / no_candidates / error 七种原因、设置页如实列出已接入的页面；任务页是第一个接入的页面：搜索框搜整张任务板而不只是已载入的清单，整页换成检索结果，#编号直达、命中词高亮与命中片段、各状态的命中数、加载更多，检索失败时退回本地筛选并可重试），REST 接口（/api/v1/work-items/search（任务页检索，只有登录的人能调）、/api/v1/search、/api/v1/search/semantic 及其 status / incomplete / enabled / scope / query 等）、权限与排错。",
		Keywords: []string{"搜索", "全文搜索", "全局搜索", "检索", "全文检索", "全文索引", "search", "fts5", "ctrl+k", "⌘k", "快捷键", "索引", "RELAYMESH_SEARCH_INDEX", "search_unavailable", "too_short", "单个汉字", "整词", "前缀", "搜不到", "找不到", "含已归档", "语义检索", "语义搜索", "向量检索", "嵌入", "embedding", "嵌入服务", "API Key", "master.key", "主机不一致", "测试连接", "每日 token 上限", "允许 http 与内网地址", "/api/v1/search/semantic", "mcp_token_forbidden", "总开关", "勾选项目", "向量库", "意思相近", "覆盖率", "暂停", "继续", "立即检查", "重建", "需要重建", "清除全部向量", "额度用完", "取消勾选", "语义检索 · 运行", "未完整嵌入", "只嵌入了前面一部分", "单条上限", "查看未完整嵌入的条目", "/api/v1/search/semantic/incomplete", "智能体检索", "search 工具", "mode keyword", "允许智能体使用全文检索", "允许智能体使用语义检索", "/api/v1/search/agent-access", "unavailable", "throttled", "no_project", "retry_after_seconds", "search.agent", "页面搜索走全文索引", "页面搜索", "page_index_enabled", "page_index_pages", "候选集", "回退原来的搜索", "switch_off", "index_off", "no_candidates", "too_many", "mode legacy", "规则差别", "任务页搜索", "任务页的搜索", "搜整张任务板", "work_items", "/api/v1/work-items/search"},
	},
	{
		ID: "deploy-with-ai", File: "deploy-with-ai.md", Title: "部署、升级与备份",
		Summary:  "让 AI 助手帮用户部署 RelayMesh：Docker Compose / 单二进制 + systemd / stdio / 前台四条路径，验证脚本、升级、备份、回滚与排错；Docker 部署可选加「升级前置门」让升级那十来秒里的调用被按住后送达、不失败。",
		Keywords: []string{"deploy", "部署", "docker", "compose", "升级", "upgrade", "备份", "backup", "回滚", "安装", "install", "systemd", "升级前置门", "前置门", "relaymesh front", "升级中", "升级期间", "无感升级", "热更", "连接被拒绝", "502", "RELAYMESH_FRONT_ALLOW_OFFLINK"},
	},
}
