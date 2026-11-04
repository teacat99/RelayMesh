package model

import "time"

// PageDiagReport 是网页「诊断模式」上报的一条记录（#290）：页面发现上一次异常退出（疑似渲染进程崩溃）之后，
// 把崩溃前最后几百条「面包屑」（填充批次、滚动位置、堆内存、节点数、长任务……）交给服务端留存，方便事后读。
//
// 只存数字与短标记，不含会话正文；新增时自动清掉更旧的（见 store.AddPageDiagReport）：页面自己交来的几类共留最近 PageDiagKeep 条，
// 浏览器自报的崩溃（browser-crash）另外留最近 BrowserCrashKeep 条，两边各算各的，谁也挤不掉谁。
// 这是排障用的诊断设施：用户复测稳定后决定保留（#5190）；将来真要拿掉，整张表与对应接口可以一并拿掉。
type PageDiagReport struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	CreatedAt time.Time `gorm:"index" json:"created_at"`
	// Kind 是上报的缘由：crash-suspect（检测到上一次没有正常收尾）、manual（用户在诊断条上手动点了上报）、
	// record（用户在诊断条上录了一次卡顿——帧节奏、长帧归因、动画清单、视口与焦点事件——并上报，#296）、
	// browser-crash（浏览器自己经 Reporting API 报的崩溃：渲染进程内存不足 / 无响应 / 其它崩溃，#290；走匿名只写入口，字段经白名单整理）。
	Kind string `gorm:"size:32" json:"kind"`
	// Flags 是上报时开着的诊断开关，逗号分隔（如 "tail,ime"）；没有开关时为空。
	Flags     string `gorm:"size:64" json:"flags"`
	UserAgent string `gorm:"size:256" json:"user_agent"`
	// Payload 是页面交来的原始 JSON（对象），整段原样保存；读取时按 json.RawMessage 原样给出，不在这一层解析。
	Payload string `gorm:"type:text" json:"-"`
}
