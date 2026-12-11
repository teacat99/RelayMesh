package termproto

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// 每个错误码都要有一句「你要做什么」（或者明确写出为什么没有）：新增错误码时这里会失败，逼着补一句人话。
func TestGuiAdviceCoversEveryErrorCode(t *testing.T) {
	for code := range guiErrCodes {
		advice, why := GuiAdvice(code), guiAdviceNone[code]
		switch {
		case advice == "" && why == "":
			t.Errorf("错误码 %q 没有建议，也没有写明为什么不需要：在 gui_advice.go 补一句", code)
		case advice != "" && why != "":
			t.Errorf("错误码 %q 既有建议又在「不需要建议」名单里", code)
		}
	}
	for code := range guiAdvice {
		if !ValidGuiErr(code) {
			t.Errorf("建议表里有不认识的错误码 %q", code)
		}
	}
	for code := range guiAdviceNone {
		if !ValidGuiErr(code) {
			t.Errorf("「不需要建议」名单里有不认识的错误码 %q", code)
		}
	}
	if GuiAdvice("no_such_code") != "" || GuiAdvice("") != "" {
		t.Error("不认识的码不该有建议")
	}
}

// 建议会原样显示在网页与命令行里：一句话、中文句号结尾、没有换行与首尾空白、不夹 Markdown 反引号、长度有限。
func TestGuiAdviceIsOneTidySentence(t *testing.T) {
	for code, text := range guiAdvice {
		switch {
		case strings.TrimSpace(text) != text:
			t.Errorf("%s：首尾有空白：%q", code, text)
		case strings.ContainsAny(text, "\r\n\t"):
			t.Errorf("%s：不该有换行或制表符：%q", code, text)
		case strings.Contains(text, "`"):
			t.Errorf("%s：不要用反引号（网页里不会渲染成代码）：%q", code, text)
		case !strings.HasSuffix(text, "。"):
			t.Errorf("%s：应以「。」结尾：%q", code, text)
		case utf8.RuneCountInString(text) > 160:
			t.Errorf("%s：太长（%d 个字）：%q", code, utf8.RuneCountInString(text), text)
		case strings.Count(text, "。") != 1:
			t.Errorf("%s：只写一句话：%q", code, text)
		}
	}
}

// 建议里提到的命令必须是真的存在的命令与选项（别写成已经改名的）。
func TestGuiAdviceMentionsOnlyRealCommands(t *testing.T) {
	for code, text := range guiAdvice {
		if strings.Contains(text, "gui-wake") && !strings.Contains(text, "relaymesh-agent gui-wake") && !strings.Contains(text, "gui-wake.json") {
			t.Errorf("%s：提到 gui-wake 命令时要写全 relaymesh-agent gui-wake …：%q", code, text)
		}
	}
	if !strings.Contains(GuiAdvice(GuiErrDisabled), "--allow probe,resume,new") {
		t.Errorf("gui_disabled 的建议要给出完整的 enable 命令：%q", GuiAdvice(GuiErrDisabled))
	}
}
