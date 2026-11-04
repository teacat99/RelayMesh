# 项目归档（导出）

把一个项目在 RelayMesh 里产生的过程信息——工作流、群聊、任务、确认项、你发过的追加指令、智能体的会话汇报、项目文档——导出成**一个压缩包**。它能离开 RelayMesh 单独保存、能用脚本核对、也能被人直接阅读，适合放进代码仓库做备份，或在搬家、清理之前留一份完整的底稿。

导出是**只读**的：不改任何数据，不删除任何内容。

## 怎么导出

- **网页**：项目页「管理」页签的「设置」小节里有「导出归档」按钮。点一下，浏览器边接收边显示「已收到多少」，完成后把压缩包存成 `relaymesh-archive-<项目标识>-<UTC 时间>.zip`。导出途中离开这个页面会取消这次导出。网页上导出的永远是整份。
- **接口**：`GET /api/v1/projects/<项目编号>/archive`，项目编号就是项目页地址 `/projects/<数字>` 里的数字。只有**登录的人**能调：请求头带 `Authorization: Bearer <登录令牌>`，和网页用的是同一种令牌；没登录得到 401，智能体的 MCP 令牌得到 403（和其它 Web 接口一样）。

  ```bash
  curl -sS -H "Authorization: Bearer $RM_TOKEN" -OJ "http://localhost:18775/api/v1/projects/12/archive"
  ```

  `-OJ` 让 curl 直接用服务端给的文件名保存。令牌不要写进命令行历史或脚本里，从环境变量或密钥管理里取。
- **脚本与智能体（定时备份用）**：MCP 工具 `project_archive`——先登记一次导出，拿到一次性下载网址，再用 `curl` 取走；要用到专门的权限位，见下文「给智能体 / 脚本用」。

参数（都可选）：

| 参数 | 含义 |
|---|---|
| `group=<群编号>` | 只导这个群（可重复写多个）。不写 = 项目范围内的全部群 |
| `after_seq=<N>` | 只导序号大于 N 的群消息（按群续导，见下文）。**必须同时用 `group` 指明是哪个群** |

参数不合法返回 400 并带一句说明；项目不存在返回 404。

## 导出哪些内容

范围是**这个项目**：

- **工作流**：最近一条带目录的会话落在项目登记目录里的工作流，以及这些工作流名下的分支（分支会话可以建在别的目录里，但它的过程信息属于这个项目）。反过来，项目里的分支如果主会话在别的项目，主会话不会被拖进来，只在分支的记录里留下 `parent` 编号。
- **群**：绑定到这个项目的群，以及范围内的工作流做过成员的群（离开了也算）。群是一个整体——群里别的项目的成员发的话也在群里，会一起导出；把压缩包交给别人之前请想一想这一点。导出是**人**取全量历史，不做「离开的成员看不到离开之后的消息」那条只约束智能体读取的裁剪。
- **任务**：项目任务板，加上每个范围内工作流各自的独立任务板（项目建立之前留下的任务可能还在那里），含已完成、已搁置的任务、时间线与规划树。
- **确认项**：范围内工作流的全部确认项，含已答复、已过期的。
- **追加指令**：你对这些工作流发过的全部追加，状态可能是 `queued`（排队中）、`delivered`（已送达）、`acked`（已确认）、`revoked` / `retracted`（已撤回）、`expired`（已过期）。网页上的列表有 200 条上限，导出没有。
- **会话汇报**：智能体的每次汇报与你的答复。
- **项目文档**：项目知识库里的文档，以及还挂在工作流名下、没有并入项目的文档（见下文 `_unmigrated`）。

## 压缩包里有什么

| 路径 | 内容 |
|---|---|
| `README.md` | 压缩包自带的阅读说明（项目名、格式版本、各文件是什么） |
| `workflows.jsonl` | 每个工作流一行：标题、目录、主机、角色（有分支的主会话、分支、或没有分支关系）、分支的父会话与状态、会话轮次数、会话文件路径 |
| `groups.jsonl` | 每个群一行：标题、成员（含加入 / 退出时间）、导出时刻的最后序号 `last_seq`、这次导出了哪一段消息（`exported`） |
| `groups/<群>.jsonl`、`groups/<群>.md` | 群里的消息，按 `seq` 升序，含系统行；`.md` 是给人读的渲染 |
| `tasks.jsonl`、`tasks.md`、`task-modules.jsonl` | 任务（含时间线）、人读版、规划树；任务的序号 `seq`（`#N`）只在各自的任务板（记录里的 `board`）内唯一 |
| `confirms.jsonl`、`confirms.md` | 确认项：选项、答复、签字人、时间 |
| `inbox-user.jsonl` | 你的追加指令：编号、时刻、状态（已送达 / 已确认 / 已撤回） |
| `sessions/<工作流>.jsonl`、`.md` | 智能体的每次汇报（`report`）与你的答复（`reply`） |
| `docs/` | 项目文档，原样导出（决策卡的答复结果以表格附在文档末尾）；`docs/INDEX.md` 是导出时生成的目录 |
| `manifest.json` | **清单，最后写入**：导出时刻、水位、各类记录数与编号区间、每个文件的 SHA-256 与字节数、没包含什么 |

文件名只用字母、数字、`.`、`_`、`-`，编号里的其他字符换成 `-`（`grp:3d18931d` → `grp-3d18931d`）；不同编号撞名时（不分大小写）后来者补上编号 SHA-256 的前 8 位。**要看编号请看记录里的 `group` / `workflow` 字段，不要靠文件名反推。**

### 未并入项目的文档：`docs/_unmigrated/`

项目页「管理」页签的「迁移」小节（见 [项目迁移与工作流改绑](project-migration.md)）没做完时，有些文档还挂在工作流名下，不在项目知识库里。它们同样是项目的信息，不能在归档里悄悄消失，所以放在 `docs/_unmigrated/<工作流>/` 下：不同工作流可以有同路径的文档，所以多一层工作流目录；编号里含特殊字符时，目录名会把它们换成 `-` 并补上哈希后缀（编号只含字母、数字与 `.`、`_`、`-` 时原样使用）。已并入项目的文档在 `docs/` 下按项目内路径存放。

### 只差大小写的文档路径：`doc_renames`

如果两篇文档的路径只差大小写（例如 `Notes/A.md` 与 `notes/a.md`），在不分大小写的文件系统（macOS、Windows）上解压会互相覆盖。导出时后来者会在扩展名之前加上 `-<原路径 SHA-256 的前 8 位>`（`Notes/A.md` → `Notes/A-1a2b3c4d.md`），并记在清单的 `doc_renames`（`from` 是原路径，`to` 是 `docs/` 下的实际路径）里。没有这种文档时清单里没有这个字段。

## 格式约定

- `.jsonl`：每行一个 JSON 对象，字段名固定，字段顺序固定；文件以换行结尾。时间一律是 **UTC 的 RFC 3339**。
- **同样的数据导出两次，数据文件逐字节相同**（清单里每个文件的 SHA-256 一致）。清单里只有 `exported_at`、`hub_version` 会随导出变化。因此可以把导出结果直接提交进仓库，`git diff` 看到的只会是真实的变化。
- 群消息文件**只有消息、没有表头**：旧文件接上续导得到的文件，就等于重新全量导出的那个文件（`.md` 同理）。
- 导出是流式的：Hub 一边读库一边写出，不会先把整个包攒在内存里。
- 导出开始时先记下水位（每个群的最后序号、各类记录的最大编号），**之后新增的内容不在这个包里**，下次从水位接上不会漏也不会重。

### 核对压缩包

清单列出了其余每一个文件的 SHA-256 与字节数，包里不会有清单没列的文件。没有 `manifest.json` 的包就是被中断的包，不要使用。

```bash
unzip -q relaymesh-archive-*.zip -d archive && cd archive
jq -r '.files[] | "\(.sha256)  \(.path)"' manifest.json | sha256sum -c -   # 全部 OK 才算完整
jq '.counts' manifest.json                                                  # 各类记录数
```

清单里的 `counts` 与对应 `.jsonl` 的行数一致；`id_ranges` 是各类记录的编号区间，方便和库里的最大编号对账；`excluded` 写明了这个版本没有包含什么。

## 按群续导

群消息的序号 `seq` 是**每个群各自的**（各自从 1 起），所以一个数字只对一个群有意义。续导必须指明群：

```
GET /api/v1/projects/12/archive?group=grp:3d18931d&after_seq=250
```

- `N` 取上次压缩包清单里这个群的水位——也就是导出开始时这个群的最后序号，下次从它接上不漏不重：

  ```bash
  jq '.watermark.group_last_seq["grp:3d18931d"]' manifest.json
  ```

  清单只记录了这次导出的那些群；`groups.jsonl` 里这个群的 `exported.to_seq` 是这次实际导出的最后一条消息的序号，有新消息时与水位相同，没有新消息时该字段缺省。
- 想一次续导几个群，把 `group` 写几遍：同一个 `after_seq` 会套在列出的每个群上，所以通常是**一个群一次请求**。
- 只有群消息是追加型的，才按序号续导；工作流、任务、确认项、追加指令、会话、文档会被修改，**每次都导整份**。
- 只写 `after_seq`、不写 `group` 会得到 400：同一个数字套在所有群上，序号较小的群会被悄悄漏掉消息，所以直接拒绝。
- 清单的 `scope` 记着这次的 `after_seq` 与 `groups`；文件名里续导的包带 `-after<N>` 后缀。

## 给智能体 / 脚本用（MCP 工具 `project_archive`）

网页与上面的接口都要**登录的人**来点；定时备份需要脚本或智能体自己来。所以 MCP 令牌有一个专门的权限位「项目归档导出」（`archive`）和对应的工具 `project_archive`。它不会把压缩包塞进对话，也不会让 Hub 往你的目录里写文件：智能体先**登记**一次导出，拿到一个一次性的下载网址，再由它（或你的脚本）用 `curl` 取走。

> **谁适合走这条路**：下载网址要用取得它的**同一把令牌**访问（请求头 `Authorization: Bearer …`），而且跑 `curl` 的那台机器要连得上 Hub。自己带着令牌的**备份脚本**满足这两点；编辑器（比如 Cursor）里的智能体通常拿不到令牌，也不一定连得到 Hub，即使 `project_archive` 出现了也取不到包。这种情况请直接在网页导出（项目页 → 管理 → 设置 → 导出归档，设置页的「备份与导出」里也有入口），整包已经包含项目里每个分支会话。

### 先由你授权一次

1. 「设置 → MCP 与安全 → MCP 凭据管理」里新建一把凭据（定时备份最好专用一把），或编辑已有的：勾选「项目归档导出」，并在下面**勾选允许导出的项目**（至少一个，最多 50 个）。授予要再次输入 Web 密码。
2. 它自成一档（档位显示为「项目归档」）：不需要、也不会带来治理类工具或终端权限；和别的权限位同时勾选时，档位仍按那些工具推导。
3. 默认关闭，也不在任何档位预设里。环境变量令牌、本机 stdio、开放访问和能力 URL 凭据永远不带它。没有这一位的令牌，`tools/list` 里根本没有 `project_archive`，硬调用也被拒绝。
4. 令牌必须是强令牌（凭据库里生成的天然满足）；强度不够的令牌调用时会被拒绝。建议给这把令牌设置到期时间和来源 IP 白名单。
5. 每次授予或收回（含改名单、停用、删除令牌造成的收回）都会在项目的审计里记 `archive.grant` / `archive.revoke`。

**令牌才是边界**：每次调用都按令牌自己的项目名单检查；调用里自报的 `workflow_id`、`project_directory`、`host_name` 只用来在审计里署名，不能放宽任何东西。

### 三个动作

| 动作 | 作用 |
|---|---|
| `plan`（默认） | 只读预览：格式与版本、各类记录数、每个群的 `last_seq`（续导的起点）、不会导出什么、限额。不登记任何东西 |
| `export` | 登记一次导出，返回 `export_id`、`expires_at`、一次性的 `download_url`、现成的 `curl` 命令、文件名与登记时的预期条数；**整项目**的导出（没有 `group` / `after_seq`）还返回 `baseline_id`，带 `since` 时登记的是增量包，见下文「整项目增量备份」 |
| `status` | 查看某次导出（给 `export_id`）：`issued`（已登记、还没取）、`downloading`、`done`、`failed`（有效期内可重试同一个网址）、`expired`；完成后有 `bytes`、`manifest_sha256`、`zip_sha256`、条数与水位。不给 `export_id` 则列出这把令牌最近的几次，以及现在可以拿来做 `since` 的基线（`baselines`） |

参数（`plan` 与 `export` 通用）：`project_id`（令牌的名单里只有一个项目时可省略）；`include`（只导这些类别：`workflows`、`groups`、`tasks`、`confirms`、`inbox`、`sessions`、`docs`，工作流永远在包里；不写 = 全部）；`group` 加 `after_seq`（按群续导，规则同上文）。`export` 另有 `since`（上一次整项目导出的 `baseline_id`，只取那之后的变化，见下文）。

### 下载与核对

- `download_url` 是 `GET /api/v1/archive/download?ticket=<票据>`。下载时**必须在 `Authorization` 头里带取得这个网址的同一把令牌**：只拿到网址取不走包，拿别的令牌来取会被拒绝并写进审计。
- 票据是 256 位随机数，只存在 Hub 的内存里（Hub 重启后失效，重新 `export` 即可），**10 分钟内有效，完整取完一次就作废**；中途断了可以在有效期内重试同一个网址（最多 5 次）。下载那一刻才开始生成压缩包，内容以那一刻的数据为准；登记时返回的 `expected` 只是快照，真实的水位写在包里的 `manifest.json`。
- 网址里带着票据，所以别把它贴进日志或对话；访问日志里的 `ticket` 参数会被遮掉，反向代理的日志可能会记下完整网址——即使记下了，没有令牌、过了 10 分钟或已经取过一次，它都取不走任何东西。
- 取完后用 `status` 看 `manifest_sha256`，与下载好的压缩包里 `manifest.json` 的 SHA-256 对一下，再按上文「核对压缩包」逐个文件核对。

### 一个定时备份脚本（bash）

需要 `curl`、`jq`、`unzip`、`sha256sum`。令牌放在只有你能读的文件里（`chmod 600`），不要写进脚本或命令行。

```bash
#!/usr/bin/env bash
# relaymesh-backup.sh：把一个项目整份备份到本地目录。放进 cron / systemd timer 定时运行。
set -euo pipefail

HUB="${HUB:-http://localhost:18775}"                  # 访问这个 Hub 用的地址
PROJECT="${PROJECT:-12}"                               # 项目编号（令牌名单里只有一个项目时可以不写）
OUT="${OUT:-$HOME/relaymesh-backups}"
RELAYMESH_TOKEN="$(cat "${TOKEN_FILE:-$HOME/.config/relaymesh/backup-token}")"
export RELAYMESH_TOKEN

# 调用 project_archive：参数是一个 JSON 对象；成功时打印工具返回的 JSON，被拒绝时把原因打到 stderr 并返回非 0。
archive_call() {
  local reply
  reply="$(curl -fsS "$HUB/mcp" \
    -H "Authorization: Bearer $RELAYMESH_TOKEN" -H 'Content-Type: application/json' \
    -d "$(jq -nc --argjson a "$1" '{jsonrpc:"2.0",id:1,method:"tools/call",params:{name:"project_archive",arguments:$a}}')")"
  if jq -e '.error or .result.isError' >/dev/null <<<"$reply"; then
    jq -r '.error.message // .result.content[0].text' <<<"$reply" >&2
    return 1
  fi
  jq -r '.result.content[0].text' <<<"$reply"
}

mkdir -p "$OUT"
issued="$(archive_call "$(jq -nc --argjson p "$PROJECT" '{action:"export",project_id:$p}')")"
file="$OUT/$(jq -r .file_name <<<"$issued")"
curl -fsS -H "Authorization: Bearer $RELAYMESH_TOKEN" -o "$file.part" "$(jq -r .download_url <<<"$issued")"

# 核对：包里最后写入的 manifest.json 的 SHA-256 要与 status 记录的一致，清单里每个文件的校验和也要对得上。
want="$(archive_call "$(jq -nc --arg id "$(jq -r .export_id <<<"$issued")" '{action:"status",export_id:$id}')" | jq -r .manifest_sha256)"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
unzip -q "$file.part" -d "$tmp"
[ "$(sha256sum "$tmp/manifest.json" | cut -d' ' -f1)" = "$want" ] || { echo "清单校验不一致" >&2; exit 1; }
(cd "$tmp" && jq -r '.files[] | "\(.sha256)  \(.path)"' manifest.json | sha256sum -c --quiet -)
mv "$file.part" "$file"
echo "备份完成：$file"
```

只有核对通过才会把 `.part` 改成正式文件名，失败的备份不会冒充成功的。每天跑一次远低于限额（每把令牌每小时 6 次导出）；想保留多久的历史自己在脚本外清理旧文件。

### 整项目增量备份（`since`）

每天都整份导出，项目大了以后传输与存放都是浪费。**整项目增量**让后面的备份只取「上一次备份之后新增、改动、删除的部分」，再由离线命令把一串包还原成完整的数据。

**基线**：每一次**整项目**的令牌导出（没有 `group` / `after_seq`）都会登记一条基线，编号在 `export` 返回的 `baseline_id` 里，包里的 `manifest.json` 也写着（`baseline`）。基线只记每条记录的摘要（SHA-256），**不存任何正文**。包完整取走、写完之后，这条基线才能当作下一次增量的起点；没取完整的（中途断了、写失败）会被丢弃，不会留下一条指向残缺包的基线。网页上的导出与按群、续导的导出不登记基线。

**增量包**：`export` 带上 `since=<上一次的 baseline_id>`，取到的是增量包：

- 只含相对基线新增或改动的记录、被删掉的记录的清单 `tombstones.jsonl`、群里新增的消息、有变化的文档；没变的记录不重发。
- 清单里 `mode` 是 `incremental`；`based_on` 写着它基于哪条基线、那个包的 `manifest.json` 的 SHA-256；`delta` 汇总各类记录新增 / 改动 / 删除了多少条；`before` 是上一个包的水位（链上的相邻两个包必须首尾相接）。`counts` / `id_ranges` / `watermark` 仍是导出那一刻**整个项目**的状态，与完整包同义。
- 它自己也会登记基线，所以可以一环接一环：完整包 → 增量 1 → 增量 2 → …
- 范围沿用基线的：基线是 `include` 子集的，增量就是同一个子集，所以 `since` 不能与 `include` / `group` / `after_seq` 同用（`since_conflict`），`plan` 也不接受 `since`。
- 文件名带 `-incremental`；`format_version` 是 `2`——增量包不是完整包，只认识版本 1 的读取方会直接拒绝它，而不是把残缺的数据当成完整的。

**还原**：增量包**不能单独阅读**。把完整包和之后的每个增量包**按顺序**一起保存，用离线命令核对与合并（只读你给的文件，不连接 Hub，不读数据库）：

```bash
# 核对：每个包自身完整，并且能接成一条链（第一个是完整包，每个增量包基于它前面那一个）
relaymesh archive verify full.zip inc-1.zip inc-2.zip
# 还原：合并到一个目录（目录必须不存在或为空）；加 --json 给脚本用
relaymesh archive merge -o ./restored full.zip inc-1.zip inc-2.zip
```

合并出来的数据文件与「在最后一个增量包的那一刻新做一次完整导出」**逐字节相同**；`manifest.json` 多一项 `merged_from`，记着它是由哪些包合成的。有两点值得知道：群消息里的发送者名字是导出时按当时的群成员名现算的，所以工作流改名之后，新的完整导出会把历史消息里的名字一并换新，合并时同样按最终的群成员表重新取名，结果仍然一致；增量里没变的记录不重发，所以要看全貌必须合并。链上少了一环、顺序不对、某个包被改过或换成了别的包、水位对不上，`verify` 与 `merge` 都会指出具体是哪一环，而不是产出一个「看上去对」的目录。`verify` 还会打印每个包的 `manifest.json` 的 SHA-256，可以与 `status` 返回的 `manifest_sha256` 对照。

**基线的保留与失效**：每把令牌在每个项目里保留最近 **5** 条、最长 **30** 天；收回授权（关掉归档位、从名单里去掉这个项目、停用或删除令牌）会把它们一并清掉，重新授予不会让它们回来。`since` 指向的基线不存在（编号不对、是别的令牌或别的项目的、已被更新的基线挤掉、对应的包还没取完整）得到 `baseline_missing`，超过 30 天得到 `baseline_expired`——**不会悄悄退回成完整导出**，调用方应当做一次不带 `since` 的完整导出重新开链。下载那一刻基线才被清掉，下载返回 `410`（带同样的 `code`），什么也不会写出来。

### 一个增量备份脚本（bash）

每一条链放在自己的目录里：第一次（以及每隔 `FULL_EVERY_DAYS` 天）做完整包并开一条新链，其余时候带 `since` 取增量，接在当前这条链后面；基线失效时自动改做完整包。需要 `curl`、`jq`、`unzip`、`sha256sum`；本机有 `relaymesh` 命令时，每次还会把整条链核对一遍。

```bash
#!/usr/bin/env bash
# relaymesh-backup-incremental.sh：整个项目的增量备份，放进 cron / systemd timer 定时运行。
# 目录结构：$OUT/chain-<开始时间>/  下依次是 000-完整包.zip、001-增量包.zip …；换一条链 = 新的完整包。
set -euo pipefail

HUB="${HUB:-http://localhost:18775}"
PROJECT="${PROJECT:-12}"
OUT="${OUT:-$HOME/relaymesh-backups}"
FULL_EVERY_DAYS="${FULL_EVERY_DAYS:-7}"
RELAYMESH_TOKEN="$(cat "${TOKEN_FILE:-$HOME/.config/relaymesh/backup-token}")"
export RELAYMESH_TOKEN

# 调用 project_archive：成功（返回 0）打印工具返回的 JSON；被工具拒绝时（返回 1）同样打印那份 JSON，并把原因打到 stderr。
archive_call() {
  local reply text
  reply="$(curl -fsS "$HUB/mcp" \
    -H "Authorization: Bearer $RELAYMESH_TOKEN" -H 'Content-Type: application/json' \
    -d "$(jq -nc --argjson a "$1" '{jsonrpc:"2.0",id:1,method:"tools/call",params:{name:"project_archive",arguments:$a}}')")" || return 1
  if jq -e '.error' >/dev/null <<<"$reply"; then
    jq -r '.error.message' <<<"$reply" >&2
    return 1
  fi
  text="$(jq -r '.result.content[0].text' <<<"$reply")"
  printf '%s\n' "$text"
  if jq -e '.result.isError' >/dev/null <<<"$reply"; then
    jq -r '.error.message // .' <<<"$text" >&2
    return 1
  fi
}

mkdir -p "$OUT"
state="$OUT/state.json"   # {"chain":"chain-…","baseline_id":"bl-…","started":<epoch>,"n":<已存的包数>}
now="$(date +%s)"
chain=""; since=""; n=0; started="$now"
if [ -f "$state" ]; then
  started="$(jq -r .started "$state")"
  if [ $(( now - started )) -lt $(( FULL_EVERY_DAYS * 86400 )) ]; then
    chain="$(jq -r .chain "$state")"; since="$(jq -r .baseline_id "$state")"; n="$(jq -r .n "$state")"
    [ -d "$OUT/$chain" ] || { chain=""; since=""; n=0; }   # 链目录被清理掉了：重新做完整包开新链
  fi
fi

issued=""
if [ -n "$since" ]; then
  if ! issued="$(archive_call "$(jq -nc --argjson p "$PROJECT" --arg s "$since" '{action:"export",project_id:$p,since:$s}')")"; then
    code="$(jq -r '.error.code // ""' <<<"$issued" 2>/dev/null || true)"
    case "$code" in
      baseline_missing|baseline_expired) echo "基线不可用（$code），改做一次完整备份" >&2; since="" ;;
      *) exit 1 ;;
    esac
  fi
fi
if [ -z "$since" ]; then
  chain="chain-$(date -u +%Y%m%dT%H%M%SZ)"; n=0; started="$now"
  issued="$(archive_call "$(jq -nc --argjson p "$PROJECT" '{action:"export",project_id:$p}')")"
fi

baseline="$(jq -r '.baseline_id // empty' <<<"$issued")"
[ -n "$baseline" ] || { echo "这次导出没有登记基线（增量备份需要整项目导出）" >&2; exit 1; }

dir="$OUT/$chain"; mkdir -p "$dir"
file="$dir/$(printf '%03d' "$n")-$(jq -r .file_name <<<"$issued")"
trap 'rm -f "$file.part"' EXIT
curl -fsS -H "Authorization: Bearer $RELAYMESH_TOKEN" -o "$file.part" "$(jq -r .download_url <<<"$issued")"

# 核对：包里的 manifest.json 与 status 记录的 SHA-256 一致，清单里每个文件的校验和都对得上。
want="$(archive_call "$(jq -nc --arg id "$(jq -r .export_id <<<"$issued")" '{action:"status",export_id:$id}')" | jq -r .manifest_sha256)"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"; rm -f "$file.part"' EXIT
unzip -q "$file.part" -d "$tmp"
[ "$(sha256sum "$tmp/manifest.json" | cut -d' ' -f1)" = "$want" ] || { echo "清单校验不一致" >&2; exit 1; }
(cd "$tmp" && jq -r '.files[] | "\(.sha256)  \(.path)"' manifest.json | sha256sum -c --quiet -)

# 有 relaymesh 命令（且带 archive 子命令）时，把这条链连同新包一起核对：能不能接上、有没有被改过。
mv "$file.part" "$file"
if command -v relaymesh >/dev/null 2>&1 && relaymesh archive help >/dev/null 2>&1; then
  if ! report="$(relaymesh archive verify "$dir"/*.zip 2>&1)"; then
    mv "$file" "$file.bad"
    printf '%s\n' "$report" >&2
    echo "链核对没有通过，已把新包改名为 $file.bad" >&2
    exit 1
  fi
fi

jq -nc --arg c "$chain" --arg b "$baseline" --argjson s "$started" --argjson n $(( n + 1 )) \
  '{chain:$c,baseline_id:$b,started:$s,n:$n}' > "$state.tmp" && mv "$state.tmp" "$state"
echo "备份完成：$file"
```

还原最新状态：`relaymesh archive merge -o ./restored "$OUT"/<链目录>/*.zip`（文件名里的序号保证了顺序）。脚本只有在整条链核对通过之后才推进 `state.json`，失败的备份不会冒充成功的，下一次会基于上一个好的基线重来。完整包每 `FULL_EVERY_DAYS` 天换一次：旧链可以整条保留，或者整条清理——不要只删中间的包，链断了后面的增量就还原不了。

### 限额

| 限制 | 值 | 超出时 |
|---|---|---|
| 同一时刻读库的导出 | 1 个（与网页上的导出共用同一把闸） | `429`，`code: busy`，几秒后重试 |
| 每把令牌每小时登记的导出 | 6 次（`plan` 预览 60 次） | `rate_limited`，说明约几分钟后可再试 |
| 每把令牌同时没用掉的下载网址 | 3 张 | `too_many_open` |
| 一张票据的有效期 / 次数 | 10 分钟、完整取一次、最多开始 5 次 | `ticket_expired` / `ticket_used` / `ticket_exhausted` |
| 导出记录能用 `status` 查到的时间 | 结束（或过期）之后 1 小时 | `export_not_found` |
| 每把令牌在每个项目里保留的基线 | 最近 5 条、最长 30 天 | `baseline_missing` / `baseline_expired`，做一次完整导出重新开链 |

被拒绝的调用返回 `{"error":{"code":"…","message":"…"}}`（工具结果里 `isError` 为真），`message` 是给人读的原话；智能体应当把它如实汇报，而不是循环重试。

### 审计

- 每次令牌导出在项目审计里记一条 `project.export`，署名是「令牌名称 + 自报的身份」，详情里 `via` 为 `mcp`，另有 `export_id`、范围（`include` / `groups`）、各类数量、字节数、水位、是否完整；增量导出还记 `mode`、`since`、新登记的 `baseline_id` 与它的状态、`delta` 的条数；**不含任何正文，也不含票据**。
- 被拒绝的尝试（没有这一位、项目不在名单里、拿别人的网址来取……）记成 `project.export`、结果「被拒绝」，同类重复的会合并，不会刷屏。
- 管理员在凭据页改动授权时记 `archive.grant` / `archive.revoke`（主体是你）。

### 诚实的边界

- 压缩包里有这个项目的聊天、汇报、任务与文档，等同把项目的全部内容交给持有令牌的脚本：**把它当作项目本身来保管**，备份目录的权限、存放位置与保留期自己把握。
- 令牌一旦泄露，拿到它的人可以导出名单里的项目：给备份专用一把令牌、设置到期时间与来源 IP、只勾选必要的项目；发现泄露时在凭据页停用或删除这把令牌，它登记过的票据会一起失效。
- 调用方的身份（`workflow_id` 等）是它自己声明的，不是密码学证明，真正的边界是令牌与项目名单。
- 凭据、令牌、系统设置、终端日志、图片原件任何时候都不会导出，与网页导出一致。
- **增量省的是传输与存放，不是 Hub 的读取**：算出「变了什么」仍要读一遍整个项目（摘要对比），所以一次增量导出占用库的时间与一次完整导出同量级，同样受「同一时刻只允许一个导出」约束。
- **增量链是一串互相依赖的文件**：少一个、乱序或被改过就还原不了（`verify` 会指出是哪一环）。所以要定期做新的完整包开新链，旧链整条保留或整条清理；基线 30 天过期，太久没备份时 Hub 会明确要求先做一次完整导出，而不是悄悄给你一个对不上的增量。
- 基线（摘要）存在 Hub 的数据库里，不含正文，但会随项目一起被备份进 Hub 自己的数据库备份；收回授权时会清掉。

## 兼容规则

压缩包的格式由清单里的 `format`（固定为 `relaymesh-project-archive`）与 `format_version`（当前为 `1`）标识。同一个 `format_version` 之内：

- **字段只增不改不删**：已有字段的名字、类型、含义不变；新版本可以增加字段，读取方应忽略不认识的字段。
- **文件只增不删**：新版本可以增加文件，它们一定会列在清单里。
- 不兼容的改动（改名、改含义、删字段）才升 `format_version`；读取方遇到不认识的版本应拒绝，而不是猜。
- 增量包的 `format_version` 是 `2`、清单里 `mode` 为 `incremental`：它不是完整包，不能当完整包读。令牌导出的完整包仍是版本 `1`，只是清单多了 `baseline` 字段（字段只增）。

## 权限、审计与限制

- **审计**：每次导出在审计里记一条 `project.export`（网页导出的主体是登录的人；令牌导出的署名是令牌名称加自报身份，`via` 为 `mcp`），只记范围、各类数量、字节数、是否完整，**不含任何正文**。项目页「管理」→「审计」里能看到。
- **同一时刻只允许一个导出**：库只有一个读连接，两个大导出会互相拖慢整个 Hub。第二个请求得到 429（带 `Retry-After: 10`）和一句说明，网页上会显示这句话；令牌下载与网页导出共用这一把闸。
- **写停滞超过 60 秒中止**：只要数据还在流动，导出多久都不会超时；客户端停止接收、连续 60 秒写不出去时才中止这次导出。
- **中途失败不会留下看起来完整的坏包**：响应头发出后出错，Hub 会中止连接（浏览器显示下载失败），审计记 `complete: false` 与错误摘要；残留的文件没有 `manifest.json`。
- **响应不会被 gzip**（zip 本身已压缩），带 `Cache-Control: no-store` 与 `X-Accel-Buffering: no`；前面有 nginx / openresty 等反向代理时，不要让它把整个响应攒在内存或磁盘里再转发，也不要设太短的读超时。

## 不在范围内

这个版本**不包含**（清单的 `excluded` 里同样写明）：

- 图片原件：记录里只有图片的名字、格式、哈希、尺寸。
- 群消息的 @ 投递记录（收件箱里 `chat_mention` 那一类行；消息本身在群文件里）。
- 终端与执行日志。
- 凭据、令牌与系统设置——任何时候都不会导出。
- 文档的修订历史与评论：只导出当前版本（决策卡的答复结果会以表格附在文档末尾）。

## 常见问题

- **点了没有反应 / 提示「已有一个归档导出正在进行」**：另一个导出还没结束，过几秒再点。
- **下载到一半失败**：中断的包没有 `manifest.json`，不能用；重新导出一次。反向代理的读超时太短是常见原因。
- **用 `after_seq` 得到 400**：续导要同时用 `group` 指明群，见上文「按群续导」。
- **智能体看不到 `project_archive` / 调用被拒绝**：令牌需要「项目归档导出」权限位并且勾选了项目，见上文「给智能体 / 脚本用」。**改完权限后客户端要重新连接 MCP**：Hub 的 MCP 是无状态的，不能主动通知客户端刷新工具列表，客户端（比如 Cursor）会一直用连接时拿到的旧列表——这时智能体会在**客户端本地**就得到「找不到这个工具」，请求根本没到 Hub，审计里也不会有任何拒绝记录。在 Cursor 里把 relaymesh 这个 MCP 服务关掉再打开（或重新加载窗口）即可。保存权限时设置页会弹出这句提醒。
- **`export` 带 `since` 返回 `baseline_missing` / `baseline_expired`**：那条基线已经不能用了（编号不对、是别的令牌的、被更新的基线挤掉、包没取完整，或超过 30 天）。不带 `since` 做一次完整导出，用它新给的 `baseline_id` 继续。
- **`since_conflict`**：增量的范围由基线决定，不能再写 `include` / `group` / `after_seq`。
- **`relaymesh archive verify` 说链断了**：看它指出的那一环——常见原因是少了中间的某个增量包、顺序不对，或者拿了别的链的包。把完整包与之后的每个增量包按顺序放齐再核对。
- **下载网址返回 410 / 404**：票据过期（10 分钟）、已经完整取过一次，或 Hub 重启过；重新 `export` 一次。
- **想看某个群的全部历史，又不想下整包**：用 `group=<群编号>` 只导这个群；工作流、任务等整份内容仍会一并导出，它们通常比群消息小得多。
