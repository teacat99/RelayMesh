package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge"
	"github.com/teacat99/RelayMesh/v2/internal/sdkbridge/bridgeinst"
)

// `agents` 子命令（#406）：列出一个工作目录里的本地 SDK 会话（agent id、名称、最近使用时间），给 Hub 的「会话」栏用，也方便手工排查。
//
//	relaymesh-sdk-agent agents [--json] [--workspace <dir>] [--limit N] [Key / 状态目录 / 桥的位置等与 models 相同的参数]
//
// 只读：不创建、不续接、不删除、不归档任何会话，不读对话内容；要 Key（与 models 一样，真桥是否必须带 Key 没有验证过）；不占并发名额。
// --json 时与 `bridge` 子命令同一套事件行（stdout 一行一个对象）：成功最后一行是
// {"event":"done","action":"agents","result":{"workspace":…,"agents":[{"agent_id","name","last_modified","created_at","archived"}],"truncated":…}}，
// 失败最后一行是 {"event":"error","action":"agents","code":…,"message":…}。错误码（稳定）：
// no_key | invalid_key_file | key_ticket_rejected | workspace_missing | timeout | bridge_missing | bridge_incompatible | bridge_start_timeout |
// bridge_crashed | unauthenticated | permission_denied | unavailable | invalid_argument | failed。
// 退出码：0 成功；1 失败；2 参数错误；130 被取消。不带 --json 时给人看的文字（失败写 stderr）。

// agentsMain 跑 `agents`：o 已由 parseArgs 解析（cmd == cmdAgents）。Key 的解析也在这里做，这样取 Key 失败同样能按 --json 的格式输出。
func agentsMain(ctx context.Context, o *options, getenv func(string) string, env []string, home string, stdout, stderr io.Writer) int {
	em := bridgeinst.NewEmitter(stdout, o.json, nil)
	red := sdkbridge.NewRedactor()
	fail := func(err error) int { return agentsFail(em, o.json, red, stderr, err) }

	key, err := resolveRunKey(ctx, o, getenv, home)
	if err != nil {
		return fail(err)
	}
	red.Add(key)
	cfg, err := buildRunConfig(o, key, getenv, env, home, io.Discard, stderr)
	if err != nil {
		return fail(err)
	}
	if !filepath.IsAbs(cfg.Workspace) {
		abs, aerr := filepath.Abs(cfg.Workspace)
		if aerr != nil {
			return fail(usageErr("工作目录 %q 不合法", cfg.Workspace))
		}
		cfg.Workspace = abs
	}
	res, err := sdkbridge.ListAgents(ctx, cfg, o.limit)
	if err != nil {
		return fail(err)
	}
	em.Done("agents", res, agentsText(res))
	return sdkbridge.ExitOK
}

// agentsFail 输出失败并返回退出码：被取消 130；用法错误 2；其余 1。
func agentsFail(em *bridgeinst.Emitter, jsonMode bool, red *sdkbridge.Redactor, stderr io.Writer, err error) int {
	f := sdkbridge.Classify(err)
	if f.Cancelled {
		return sdkbridge.ExitCancelled
	}
	code := agentsCode(err, f)
	msg := red.String(f.Message)
	if msg == "" {
		msg = red.String(err.Error())
	}
	exit := sdkbridge.ExitFailure
	var me *sdkbridge.ModelError
	if errors.As(err, &me) {
		exit = sdkbridge.ExitUsage
	}
	if jsonMode {
		em.Fail("agents", &bridgeinst.Error{Code: code, Message: msg})
		return exit
	}
	fmt.Fprintf(stderr, "[relaymesh-sdk-agent] %s（%s）\n", msg, code)
	return exit
}

// agentsCode 给失败一个稳定的错误码：垫片自己的几类先认，其余用 Classify 的码（桥的 Connect 码或本地原因码），再认不出就是 failed。
func agentsCode(err error, f sdkbridge.Failure) string {
	switch {
	case errors.Is(err, sdkbridge.ErrNoKey):
		return "no_key"
	case errors.Is(err, sdkbridge.ErrWorkspaceMissing):
		return "workspace_missing"
	case errors.Is(err, sdkbridge.ErrAgentsTimeout):
		return "timeout"
	case f.Code != "":
		return f.Code
	}
	return "failed"
}

// agentsText 是不带 --json 时给人看的文字（也是 JSON 模式下 done 行的人话备注，不进 JSON）。
func agentsText(res sdkbridge.AgentsResult) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "工作目录 %s 里的本地 SDK 会话（共 %d 个", res.Workspace, len(res.Agents))
	if res.Truncated {
		sb.WriteString("，还有更多没列出")
	}
	sb.WriteString("）")
	for _, a := range res.Agents {
		fmt.Fprintf(&sb, "\n  %s  %s", a.AgentID, a.LastModified)
		if a.Archived {
			sb.WriteString("  [已归档]")
		}
		if a.Name != "" {
			fmt.Fprintf(&sb, "  %s", a.Name)
		}
	}
	return sb.String()
}
