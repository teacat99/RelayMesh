package mcp

import (
	"encoding/json"

	"github.com/teacat99/RelayMesh/v2/internal/model"
)

// project_archive 的工具定义（#272）。只有凭据带「项目归档导出」权限位时才出现在 tools/list 里。

const projectArchiveDescription = `Export a whole project's process information — workflows, group chats, the shared task board, confirm items, the user's inbox messages, the agents' session reports and the project docs — as a verifiable zip package, for backups and scripts. Only for a token the user has explicitly granted the "project archive export" permission AND selected projects on: every call is checked against that project list (the workflow_id / project_directory you may pass only sign the audit record; they are not a security boundary — the token is).

The package is NEVER returned into this conversation and the Hub never writes into your directories. Instead "export" registers one export and returns a one-time download URL; you (or your script) fetch it with curl, sending the SAME token in the Authorization header. The machine that runs curl must be able to reach the Hub and have that token in its environment (RELAYMESH_TOKEN): a backup script usually does, an editor agent usually does not — then do not improvise (do not read editor config files, do not ask for the token in chat); tell the user to export from the web page instead (Project page → 管理 → 设置 → 导出归档, which also covers every branch session of the project). Typical scheduled backup: plan (optional) → export → run the returned curl command → compare the downloaded file with the manifest SHA-256 → status.

Actions:
- plan (default) {project_id?, include?, group?, after_seq?}: read-only preview of what an export would contain: format and version, the categories, record counts, each group's last_seq (the watermark you can resume from), and what is never exported. Cheap; nothing is registered.
- export {project_id?, include?, group?, after_seq?, since?}: registers an export and returns export_id, state, expires_at (10 minutes), the one-time download_url, a ready-to-run curl command (the token is referenced as $RELAYMESH_TOKEN — never paste the real token into logs or chat), the file name and the expected counts. The package itself is produced when you download it, from the data at that moment; the watermark is written into its manifest.json (the last file in the zip; its SHA-256 covers every other file's checksum). A whole-project export (no group / after_seq) also registers a baseline_id that becomes usable once the download has completed.
- status {export_id?}: one export's state — issued, downloading, done, failed (retry the same URL until it expires) or expired — with bytes, manifest_sha256, the counts and watermark once it is done (and, for an incremental export, mode and the delta counts). Without export_id it lists your recent exports and your usable baselines.

Incremental backups (since): a baseline is a digest of what the project looked like when an earlier export finished (no content is stored). export with since=<baseline_id> returns a package that only holds what was added or changed since then, plus tombstones.jsonl listing what was deleted — its scope is the baseline's, so since cannot be combined with include / group / after_seq. An incremental package is not readable alone: keep the full package and every increment in order, verify and restore them offline with "relaymesh archive verify <full> <incr…>" and "relaymesh archive merge <full> <incr…> -o <dir>" (the merged files are byte-identical to a fresh full export made at the same moment). Only a baseline this token registered in this project can be used; at most the latest 5 per project and token are kept, for 30 days, and revoking the grant drops them. If the baseline is missing or expired the call fails with baseline_missing / baseline_expired — then run a full export (without since) and continue from its baseline_id; it never silently falls back to a full export. The Hub still reads the whole project to compute the digests: an increment saves transfer and storage, not Hub work.

Parameters: project_id is optional when your token allows exactly one project. include limits the categories (any of workflows, groups, tasks, confirms, inbox, sessions, docs; workflows is always in the package; omit = all). group (a group id, or a list) with after_seq resumes group messages: only messages with seq greater than after_seq of that group — seq is per group, so after_seq always needs group. Everything else is exported in full each time unless you pass since.

Limits: one export reads the database at a time (a second concurrent download gets 429 — retry shortly), at most 6 exports (and 60 plan previews) per hour per token and 3 unused download URLs at once; a download URL works once (until it completes), only for the token that obtained it, only for 10 minutes. A refused call returns {"error":{"code","message"}} — read the message and report it instead of retrying in a loop. Credentials, tokens, settings, terminal logs and image bodies are never exported. The package contains everything the project's chats and reports say: handle and store it like the project itself.`

var projectArchiveSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"action": { "type": "string", "enum": ["plan", "export", "status"], "description": "plan (default): read-only preview. export: register one export and get a one-time download URL. status: one export's state, or your recent exports." },
		"project_id": { "type": "integer", "description": "plan / export: the project to export. Optional when your token allows exactly one project." },
		"include": { "type": "array", "items": { "type": "string", "enum": ["workflows", "groups", "tasks", "confirms", "inbox", "sessions", "docs"] }, "description": "plan / export: only these categories (workflows is always included). Omit for everything." },
		"group": { "type": "array", "items": { "type": "string" }, "description": "plan / export: group ids to resume with after_seq, or to limit the export to those groups (a single id as a plain string is accepted too)." },
		"after_seq": { "type": "integer", "minimum": 0, "description": "plan / export: only group messages with seq greater than this (per group, so group is required)." },
		"since": { "type": "string", "description": "export only: a baseline_id this token registered in this project — export what was added / changed / deleted since then (an incremental package). Cannot be combined with include / group / after_seq. If it is missing or expired, run a full export first." },
		"export_id": { "type": "string", "description": "status: the export_id returned by export." },
		"workflow_id": { "type": "string", "description": "Optional: your own workflow id, recorded in the audit signature only." },
		"project_directory": { "type": "string", "description": "Optional: your project directory, recorded in the audit signature only." },
		"host_name": { "type": "string", "description": "Optional: your host name, recorded in the audit signature only." }
	}
}`)

// projectArchiveToolDefinitions 返回项目归档导出工具的定义：只由 Archive 位决定。
func projectArchiveToolDefinitions(perms model.Permissions) []ToolDefinition {
	if !perms.Archive {
		return nil
	}
	return []ToolDefinition{{Name: "project_archive", Description: projectArchiveDescription, InputSchema: projectArchiveSchema}}
}
