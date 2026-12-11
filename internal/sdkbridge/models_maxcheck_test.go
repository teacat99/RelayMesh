//go:build unix

package sdkbridge

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// models 子命令（ListModelsText）在核对开着时的行为：桥的目录补上公开目录的 Max 标记再排版；
// 公开目录取不到时命令不失败（列表是只读的参考信息），只是不标 Max，并在 stderr 说明。

// modelBlock 取输出里一个模型那一段（从模型 id 行到下一个空行）。
func modelBlock(t *testing.T, out, id string) string {
	t.Helper()
	for _, block := range strings.Split(out, "\n\n") {
		if strings.HasPrefix(strings.TrimSpace(block), id+"\n") || strings.HasPrefix(strings.TrimSpace(block), id+"  ") {
			return block
		}
	}
	t.Fatalf("输出里没有模型 %q 的段落：\n%s", id, out)
	return ""
}

func TestListModelsTextStrictMarksMaxFromThePublicCatalog(t *testing.T) {
	lab := newMaxLab(t, nil)
	var buf bytes.Buffer
	if code := ListModelsText(context.Background(), lab.strictCfg("", MaxOff), &buf); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	out := buf.String()
	if !strings.Contains(out, "Max 状态取自公开目录") {
		t.Errorf("表头应说明 Max 状态的来源：\n%s", out)
	}
	mixed := modelBlock(t, out, "claude-sonnet-5-5")
	if !strings.Contains(mixed, "Max：非 Max 档位 ") || !strings.Contains(mixed, "；Max 档位 ") {
		t.Errorf("混合模型应同时列出非 Max 与 Max 档位：\n%s", mixed)
	}
	if plain := modelBlock(t, out, "gpt-5-mini"); !strings.Contains(plain, "Max：没有 Max 变体") {
		t.Errorf("没有 Max 变体的模型应这样写：\n%s", plain)
	}
	reqs := lab.rest.requests()
	if len(reqs) != 1 || reqs[0].Auth != "Bearer "+testKey || reqs[0].Path != "/v1/models" {
		t.Errorf("公开目录应只被问一次且带 Key：%+v", reqs)
	}
	if all := out + lab.errb.String(); strings.Contains(all, testKey) {
		t.Errorf("输出里出现了 Key")
	}
	if lab.count(mCreate) != 0 || lab.count(mSend) != 0 {
		t.Errorf("列模型不该创建智能体或发消息：%v", lab.methods())
	}
	lab.assertBridgesGone()
}

func TestListModelsTextStrictSurvivesAFailingPublicCatalog(t *testing.T) {
	lab := newMaxLab(t, serveBody(500, `{"message":"boom"}`))
	var buf bytes.Buffer
	if code := ListModelsText(context.Background(), lab.strictCfg("", MaxOff), &buf); code != ExitOK {
		t.Fatalf("公开目录取不到时 models 也应成功（只是不标 Max），退出码 = %d\n%s", code, lab.errb.String())
	}
	out := buf.String()
	if strings.Contains(out, "Max 状态取自公开目录") || strings.Contains(out, "    Max：") {
		t.Errorf("没取到公开目录就不能标 Max：\n%s", out)
	}
	if !strings.Contains(out, "claude-sonnet-5-5") || !strings.Contains(out, "gpt-5-mini") {
		t.Errorf("桥给的目录照样要列出来：\n%s", out)
	}
	if !strings.Contains(lab.errb.String(), "没有取到公开目录，Max 状态没有标出") || !strings.Contains(lab.errb.String(), "HTTP 500") {
		t.Errorf("stderr 应说明没取到及原因：\n%s", lab.errb.String())
	}
	lab.assertBridgesGone()
}

func TestListModelsTextOffNeverAsksThePublicCatalog(t *testing.T) {
	lab := newMaxLab(t, nil)
	cfg := lab.strictCfg("", MaxOff)
	cfg.MaxCheck = MaxCheckOff
	var buf bytes.Buffer
	if code := ListModelsText(context.Background(), cfg, &buf); code != ExitOK {
		t.Fatalf("退出码 = %d\n%s", code, lab.errb.String())
	}
	if n := len(lab.rest.requests()); n != 0 {
		t.Errorf("核对关闭时不该访问公开目录，实际 %d 次", n)
	}
	if strings.Contains(buf.String(), "Max 状态取自公开目录") {
		t.Errorf("核对关闭时不该标 Max：\n%s", buf.String())
	}
	lab.assertBridgesGone()
}
