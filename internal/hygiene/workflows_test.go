package hygiene

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 镜像发布工作流的 latest 只能有一个出处：正式版标签那一轮。
//
// 历史缺陷：公开库发正式版时同时收到 main 与标签两次推送，docker-publish.yml 原先两轮都会写 latest
// （main 那一轮显式写，标签那一轮由元数据动作默认的 latest=auto 写），谁后结束谁生效。main 那一轮的版本串是
// dev-<提交前 7 位>，v2.3.0 与 v2.3.1 的 latest 都被它顶成了 dev 版本。这些工作流只有在公开库上才会真正跑起来，
// 发布前没有任何一道本机闸门碰得到它们，所以把「谁能写 latest」这条不变量钉在静态检查上。
//
// 这里只做文本层面的结构检查（不引入 YAML 依赖）；标签的实际产出另有一次性的离线演练核对过
// （真实的 docker/metadata-action 在各种触发场景下的输出），不进仓库。

// workflowText 读一份工作流文件。仓库根目录找不到（不是在仓库里跑）就跳过；
// 根目录在而文件不在，说明有人把工作流挪走或改了名——这时守卫不能悄悄跳过，直接失败。
func workflowText(t *testing.T, rel string) string {
	t.Helper()
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatalf("读不到 %s：%v（镜像工作流被挪走或改名了？守卫要跟着改）", rel, err)
	}
	return string(b)
}

// stripYAMLComments 去掉整行注释（含块标量里的 # 行：那种写法本来就不允许，见工作流里的提醒）。
func stripYAMLComments(text string) string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// topLevelBlock 返回顶层键 key（如 "on:"）下面缩进的内容，到下一个顶层键之前为止。
func topLevelBlock(text, key string) string {
	var out []string
	in := false
	for _, line := range strings.Split(text, "\n") {
		if !in {
			if strings.TrimRight(line, " \t") == key {
				in = true
			}
			continue
		}
		if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "#") {
			break // 下一个顶层键
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

var imageWorkflows = []string{
	".github/workflows/docker-publish.yml",       // Hub 镜像
	".github/workflows/docker-publish-agent.yml", // Agent 镜像
}

func TestImageWorkflowsWriteLatestOnlyForFormalTags(t *testing.T) {
	branchFilter := regexp.MustCompile(`(?m)^\s*(branches|branches-ignore):`)
	for _, rel := range imageWorkflows {
		rel := rel
		t.Run(filepath.Base(rel), func(t *testing.T) {
			text := stripYAMLComments(workflowText(t, rel))

			// 1. 不随分支推送触发：main / master 一动就重打镜像，正是 latest 被顶掉的来源。
			on := topLevelBlock(text, "on:")
			if strings.TrimSpace(on) == "" {
				t.Fatalf("%s 里找不到 on: 触发块", rel)
			}
			if branchFilter.MatchString(on) {
				t.Errorf("%s 的 on: 不该有 branches / branches-ignore：只随版本标签或手动触发，推送 main 不能重打镜像（latest 会被 dev 版本顶掉）:\n%s", rel, on)
			}
			if !strings.Contains(on, "'v*.*.*'") {
				t.Errorf("%s 应随 'v*.*.*' 标签触发:\n%s", rel, on)
			}

			// 2. 显式的 latest 规则恰有一条，且只在「正式版标签」时启用：是标签，并且标签名里没有 -（预览版带 -）。
			var rules []string
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(line, "type=raw,value=latest") {
					rules = append(rules, strings.TrimSpace(line))
				}
			}
			if len(rules) != 1 {
				t.Fatalf("%s 里 type=raw,value=latest 的规则应恰有 1 条，实际 %d 条: %q", rel, len(rules), rules)
			}
			for _, want := range []string{"startsWith(github.ref, 'refs/tags/v')", "!contains(github.ref_name, '-')"} {
				if !strings.Contains(rules[0], want) {
					t.Errorf("%s 的 latest 规则必须包含 %s（只有正式版标签才写 latest）: %s", rel, want, rules[0])
				}
			}
		})
	}

	// 3. Hub 镜像还要关掉元数据动作默认的 latest=auto：它会在语义化标签上另加 latest，让「谁写 latest」不再一眼看清。
	// Agent 镜像的工作流没有 main 触发，auto 与显式规则给出同一个结果（没有竞态），所以不强制。
	t.Run("hub-flavor", func(t *testing.T) {
		text := stripYAMLComments(workflowText(t, imageWorkflows[0]))
		if strings.Contains(text, "latest=auto") {
			t.Error("docker-publish.yml 不该打开 latest=auto")
		}
		indent := func(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }
		lines := strings.Split(text, "\n")
		var block []string
		base := -1
		for _, l := range lines {
			if base < 0 {
				if strings.HasPrefix(strings.TrimSpace(l), "flavor:") {
					base = indent(l)
				}
				continue
			}
			if strings.TrimSpace(l) != "" && indent(l) <= base {
				break // flavor 块结束
			}
			block = append(block, strings.TrimSpace(l))
		}
		if base < 0 {
			t.Fatal("docker-publish.yml 的元数据步骤应有 flavor: 块，并写 latest=false（关掉默认的 latest=auto）")
		}
		found := false
		for _, l := range block {
			if l == "latest=false" {
				found = true
			}
		}
		if !found {
			t.Errorf("flavor: 块里应写 latest=false，实际: %q", block)
		}
	})
}
