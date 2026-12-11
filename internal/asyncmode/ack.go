package asyncmode

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// 重点消息「已确认」的静默回执文案（#377，D-568）。
//
// 用户在网页上滑动确认了智能体发的重点消息（level:"key"），异步会话里的智能体会在下一次回执里读到一行 ack:——
// 只出现一次（store.ClaimKeyNoticeAcks 认领即「已告知」），同一次回执里的多条确认合并成一行。
// 它只是「用户已读到」的知悉，不是消息：不进收件箱、不计未读、不触发 hook 提醒与 stop 追问、不是收尾门的条件，
// 更不是批准——文案里写明「不等于批准，也无需回复」，免得智能体把一次已读确认当成对某个不可逆操作的放行（INV-3）。
//
// 这里只做纯文案（可单测）；认领、异步是否生效的判定与回执的拼装在 internal/mcp/key_ack.go。
// 内置契约 Contract 已用到 759 / 760 字、没有余量，所以这行自带说明，契约不改（#376 重写契约时再并入一句）。

const (
	// AckPrefix 是确认回执行的统一开头。
	AckPrefix = "ack: "
	// AckNamesMax 是回执里最多点名几条（其余只给总数）；AckTitleRunes 是点名时单个标题的字数上限；AckLineRunes 是整行的字数上限。
	AckNamesMax   = 3
	AckTitleRunes = 24
	AckLineRunes  = 320
)

// AckItem 是一条被确认的重点消息：标题与用户确认它的时间。
type AckItem struct {
	Title string
	At    time.Time
}

// ackTitle 把标题压成适合放进回执行的一小段：折叠空白与换行（回执行必须单行）、超长截断、空标题给占位。
func ackTitle(title string) string {
	t := strings.Join(strings.Fields(title), " ")
	if t == "" {
		return "（无标题）"
	}
	return truncateRunes(t, AckTitleRunes)
}

// AckLine 把一批刚被确认的重点消息写成回执里的一行：
//
//	ack: 用户已确认 2 条重点消息：「部署完成」（3 分钟前）、「迁移通过」（不到 1 分钟前）；只表示用户已读到，不等于批准，也无需回复。
//
// 超过 AckNamesMax 条时只点名前几条（调用方按确认时间从早到晚传入），开头仍写总数。没有任何一条时返回空串（回执里不出这一行）。
func AckLine(items []AckItem, now time.Time) string {
	n := len(items)
	if n == 0 {
		return ""
	}
	shown := items
	if n > AckNamesMax {
		shown = items[:AckNamesMax]
	}
	parts := make([]string, 0, len(shown))
	for _, it := range shown {
		ago := now.Sub(it.At)
		if ago < 0 {
			ago = 0
		}
		parts = append(parts, fmt.Sprintf("「%s」（%s前）", ackTitle(it.Title), FormatIdle(ago)))
	}
	lead := fmt.Sprintf("用户已确认 %d 条重点消息", n)
	if n > AckNamesMax {
		lead += fmt.Sprintf("（列出前 %d 条）", AckNamesMax)
	}
	// 字数上限只裁点名的那一段：「不等于批准」的说明永远完整地留在行尾（现在的常量下最坏也只有 160 字上下，远不到上限，这里是防以后改常量）。
	body := truncateRunes(lead+"："+strings.Join(parts, "、"), AckLineRunes-utf8.RuneCountInString(AckPrefix)-utf8.RuneCountInString(ackNotice))
	return AckPrefix + body + ackNotice
}

// ackNotice 是行尾的固定说明：只是知悉，不是批准，也不用回复。
const ackNotice = "；只表示用户已读到，不等于批准，也无需回复。"
