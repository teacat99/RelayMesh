// Package sdkbridge 是「SDK 启动器」（#381，实验）的核心：把 Cursor 官方的 SDK Bridge（`cursor/sdk-bridge`，Bun 编译的独立
// 可执行文件，在回环口上提供 `sdk.v1` 协议）当作一个子进程拉起，用标准库手写的 Connect/JSON 客户端驱动它，
// 再把 SDK 的事件翻成与 `agent -p --output-format stream-json` 同形的输出，让 Hub 现有的解析器、状态机、错误分类原样可用。
//
// 设计与取舍见 `.cursor/planning/2026-12-04-380-cursor-sdk-third-launcher.md`（§6 与 §13「P1 方案 v2」）。要点：
//   - 只用标准库，不新增任何依赖；不被 Agent（`relaymesh-agent`）依赖，所以不影响 Agent 代码指纹（agentrev）；
//   - 一次运行一个桥进程（形态 A）：崩溃、泄漏、卡死只影响这一次运行；并发上限、内存看门狗、被杀优先级、
//     「一定释放」（进程组 + Pdeathsig + 统一的关闭序列）都在这里；
//   - API Key 只来自 0600 文件或环境变量，永远不进命令行、日志与输出（Redactor 是最后一道闸）；
//   - 协议版本承诺是「只增不改」：忽略未知字段、未知枚举、未知 `SdkMessage.type`、未知信封，保活空信封一律当没看见；
//   - `tool_call` 的载荷官方明说不稳定：翻译只依赖信封里稳定的 type / call_id / name / status，载荷防御性处理、限长、脱敏。
//
// 本包不 import 项目里其它包（Hub 侧的 conformance 测试放在 internal/terminal，反向引用本包），也不被发行物引用。
package sdkbridge
