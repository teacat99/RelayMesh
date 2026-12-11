// 终端 API 里「比默认 15 秒更长」的请求超时。单独成文件、不依赖 axios 实例，是为了能被纯逻辑单元测试直接引用。

/** 经 SSH 网关的操作（探测 / 登记 / 测试 / 打开会话）要等网关出站拨号、密钥交换与认证：Hub 最多等 30 秒，这里多留余量。 */
export const SSH_TIMEOUT_MS = 45_000

/**
 * 新建本机会话的请求超时（#426）：Hub 等设备应答最多 10 秒，手机上的主机再多给 20 秒（手机网络切换时一次请求常被拖几十秒）。
 * 这里要比 Hub 的最长等待多留一点，让 Hub 的「没有应答」结论（504 + 原因）能作为正常回复到达，而不是先被浏览器超时打断（默认 15 秒不够）。
 */
export const OPEN_TIMEOUT_MS = 35_000

/** 新建会话请求用的超时：经网关打开 SSH 会话要等网关拨号 + 认证，比本机 shell 慢得多。 */
export function openSessionTimeoutMs(body: { ssh_target?: string }): number {
  return body.ssh_target ? SSH_TIMEOUT_MS : OPEN_TIMEOUT_MS
}
