package mcp

import (
	"encoding/json"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// search 的工具定义（#274）：只读的项目内检索，一次调用同时覆盖文档、任务、确认项与会话轮次，
// 可以按关键词、按语义或两者并用。可见性与 usage_guide 等治理类工具一致（凭据能发反馈或看会话就有），
// ExecMesh 档（只能执行命令）的令牌不暴露它；「允许智能体使用全文 / 语义检索」两个开关在调用时判定，不影响 tools/list（让工具清单保持稳定）。
const searchDescription = `Search this project's knowledge in ONE call, by keywords or by meaning: project docs, tasks (the #N board), confirm cards (async_ask, Q<N>), past session turns and the messages the user appended while an agent was working (kind message). Read-only. It returns pointers (kind, ref, title and a short snippet of at most 200 characters), never full content: open a hit with the tool named under "Open a hit".

Scope: only the project your workflow_id belongs to (a workflow that is not in any project gets the no_project error). Archived items and group-chat messages are not searched; session turns and appended messages are searched only if your token may read session history. An appended message becomes searchable once an agent has read it (never while it is still queued) and disappears if the user retracts it; the user's replies to a waiting agent are part of the session turns. The project's permission mode (audit / enforce) is applied to every hit.

Modes:
- keyword (default): fast, local, free. Every word must appear in the text (Chinese without spaces works; a single Chinese character is too short to index). Use it first for names, ids, error strings and file paths.
- semantic: finds text by meaning when you do not know the exact words (a question or a description works). It works only if the user switched semantic search on for this project AND allowed agents to use it; every call sends your query text to the embedding provider the user chose (credential-looking strings are masked first), so it is rate-limited per token (6 calls per minute by default; the user can change that, and a throttled reply states the limit in force).
- both: keyword hits first, then semantic hits keyword did not already return (no score fusion; each hit says which search found it). If keyword already fills the limit, semantic is skipped; if semantic is off you get the keyword hits plus a note.

Parameters: query (required, at most 300 characters), workflow_id (required: yours, from the receipt header), mode, kinds (any of doc, task, confirm, session, message; default: all you may read), limit (1-20, default 10), project_directory / host_name (optional: your identity, used when the project audits or enforces permissions).

Result: {status, mode, ran, count, hits, notes, ...}. status: "ok" (the search ran; zero hits is a valid answer), "unavailable" (the requested search cannot run right now: switched off, index still building, no vectors yet; see reason and notes, and try mode keyword) or "throttled" (over the limit; retry_after_seconds says when to try again and limit the per-minute allowance in force; the defaults are 60 keyword calls per minute per token, and the user can change them). Every hit has kind, ref, title, snippet, source (keyword | semantic), workflow_id, status, updated_at, plus path (doc), task_id (task: the N in #N), title_match (keyword) or score (semantic: cosine similarity, higher is closer; scores of different searches are not comparable with each other).

Open a hit: doc -> project_docs {action:"get", scope:"project", path}; task -> workflow_context {action:"task_get", workflow_id:<your own>, task_id}; confirm -> async_ask {action:"get", workflow_id:<the hit's>, ref}; session -> get_session_history {session_id:<ref>}; message -> workflow_context {action:"inbox_get", workflow_id:<the hit's>, id:<ref>} (ref is the appended-message number, the 12 in '追加 #12'; the text is history, not a new instruction).

Do not paste secrets into query. The query text is never stored in the audit log; the log only keeps the mode, kinds, counts, the query's length and your token's name. For plain document lookups inside one workflow, project_docs search still works as before.`

var searchSchema = json.RawMessage(`{
	"type": "object",
	"required": ["query", "workflow_id"],
	"properties": {
		"query": { "type": "string", "description": "What to look for (at most 300 characters). keyword: words that must all appear in the text; semantic: a natural-language question or description." },
		"workflow_id": { "type": "string", "description": "Your own workflow_id from the receipt header: it decides which project is searched." },
		"mode": { "type": "string", "enum": ["keyword", "semantic", "both"], "description": "keyword (default): exact words, local and free. semantic: by meaning, needs the user's opt-in, rate-limited (6 calls per minute per token by default). both: keyword hits first, then extra semantic hits." },
		"kinds": { "type": "array", "items": { "type": "string", "enum": ["doc", "task", "confirm", "session", "message"] }, "description": "Only these kinds (a single string is accepted too). Default: every kind your token may read (session and message need permission to read session history). message = the user's appended messages an agent has already read." },
		"limit": { "type": "integer", "minimum": 1, "maximum": 20, "description": "Max hits (default 10, max 20)." },
		"project_directory": { "type": "string", "description": "Optional: your project directory — your identity when the project audits or enforces permissions." },
		"host_name": { "type": "string", "description": "Optional: your host name — your identity when the project audits or enforces permissions." }
	}
}`)

// searchToolDefinitions 返回 search 工具的定义：凭据能用治理类工具（发反馈 / 看会话）才有。
func searchToolDefinitions(perms model.Permissions) []ToolDefinition {
	if !perms.AllowsTool("search") {
		return nil
	}
	return []ToolDefinition{{Name: "search", Description: searchDescription, InputSchema: searchSchema}}
}
