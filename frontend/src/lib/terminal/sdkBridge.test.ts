// 「环境与设置」页的纯逻辑（#384 二期）：状态与事实行、可点的操作与不能点的原因、任务进度与结果、检查更新摘要、轮询规则、主机候选、
// Hub 保管的 Key 与 Hub 对外地址、设置草稿（镜像 / 自动检测 / 地址）的校验与最小改动、手动安装垫片的命令。
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, it } from 'node:test'
import type { SdkCheckView, SdkHostView, SdkJobView, SdkSettingsView, SdkStatusView } from '@/api/terminal'
import {
  HUB_KEY_HOW,
  HUB_KEY_RISK,
  SETTLE_WAIT_MS,
  blankMirror,
  bridgeSourceLabel,
  buildPatch,
  canRollbackTo,
  checkSummary,
  draftOfSettings,
  fmtBytes,
  fmtMs,
  hasProblems,
  hostActions,
  hostChoices,
  hostFacts,
  hubAddrView,
  hubKeyView,
  hubUrlProblem,
  hubUrlTicketWarning,
  integrityNote,
  jobActive,
  jobView,
  keyProblem,
  keptMirrors,
  mirrorNameProblem,
  mirrorPrefixProblem,
  modeNote,
  needsPoll,
  normHubUrl,
  phaseLabel,
  pickHost,
  pollDelayMs,
  primaryAction,
  probeRow,
  progressView,
  sdkErrorView,
  settingsDirty,
  settingsProblems,
  shimInstallCommand,
  stateBadge,
  statusStaleAfterJob,
} from './sdkBridge'

// ---------- 造数据 ----------

function status(over: Partial<SdkStatusView> = {}): SdkStatusView {
  return { state: 'ready', message: '垫片与桥都就绪', ...over }
}

/** 装好垫片与桥、Key 就绪、有上一个版本的「一切正常」主机。 */
function readyStatus(over: Partial<SdkStatusView> = {}): SdkStatusView {
  return status({
    shim: { version: '0.3.0-p2', os: 'linux', arch: 'amd64', protocol: 'sdk.v1', capabilities: ['bridge-install-v1', 'key-ticket-v1'], hub_version: '0.3.0-p2' },
    bridge: {
      found: true, source: 'installed', version: '1.0.0', executable: true, integrity: 'ok', manifest_ok: true,
      current: '1.0.0', current_state: 'ok', previous: '0.9.0', previous_state: 'ok',
    },
    key: { ready: true, source: 'file' },
    resources: { max_runs: 0, slots_in_use: -1, rss_limit_mb: 4096 },
    ...over,
  })
}

function host(over: Partial<SdkHostView> = {}): SdkHostView {
  return {
    machine_code: 'RM-AAAA-BBBB-CCCC-0001', name: '开发机', online: true, mode: 'auto', bin: 'relaymesh-sdk-agent', presets: 1,
    status: readyStatus(), shim_install: { available: true, hub_version: '0.3.0-p2' },
    ...over,
  }
}

const runningJob = (over: Partial<SdkJobView> = {}): SdkJobView => ({
  id: 'j1', kind: 'install', state: 'running', started_at: '2026-12-08T10:00:00Z', message: '正在安装', ...over,
})

// ---------- 文字格式 ----------

describe('fmtBytes / fmtMs', () => {
  it('字节数按量级换算，不是有效数字返回空串', () => {
    assert.equal(fmtBytes(0), '0 B')
    assert.equal(fmtBytes(1023), '1023 B')
    assert.equal(fmtBytes(1024), '1 KB')
    assert.equal(fmtBytes(845 * 1024), '845 KB')
    assert.equal(fmtBytes(12.34 * 1024 * 1024), '12.3 MB')
    assert.equal(fmtBytes(1.2 * 1024 * 1024 * 1024), '1.20 GB')
    for (const bad of [undefined, -1, Number.NaN, Number.POSITIVE_INFINITY]) assert.equal(fmtBytes(bad as number), '', String(bad))
  })
  it('毫秒数：不足 1 秒写毫秒，不足 1 分钟一位小数的秒，其余口语', () => {
    assert.equal(fmtMs(0), '0 毫秒')
    assert.equal(fmtMs(250), '250 毫秒')
    assert.equal(fmtMs(3200), '3.2 秒')
    assert.equal(fmtMs(125_000), '2 分钟')
    assert.equal(fmtMs(undefined), '')
    assert.equal(fmtMs(-5), '')
  })
})

// ---------- 状态 ----------

describe('stateBadge', () => {
  it('每个已知状态都有说法，就绪是绿的、不可用 / 出错是红的、其余不是红的', () => {
    const all = ['ready', 'no_shim', 'shim_old', 'no_bridge', 'bridge_broken', 'unsupported', 'blocked', 'pending', 'error', 'unknown']
    const labels = new Set<string>()
    for (const s of all) {
      const b = stateBadge(s)
      assert.ok(b.label && b.label !== s, `${s} 要有中文说法`)
      labels.add(b.label)
    }
    assert.equal(labels.size, all.length, '每个状态的说法互不相同')
    assert.equal(stateBadge('ready').tone, 'ok')
    assert.equal(stateBadge('bridge_broken').tone, 'bad')
    assert.equal(stateBadge('error').tone, 'bad')
    assert.equal(stateBadge('no_bridge').tone, 'warn')
    assert.equal(stateBadge('unsupported').tone, 'info')
  })
  it('Hub 以后加了新状态：原样显示、不当成错误；没有状态显示「未知」', () => {
    assert.deepEqual(stateBadge('quarantined'), { label: 'quarantined', tone: 'info' })
    assert.deepEqual(stateBadge(undefined), { label: '未知', tone: 'info' })
    assert.deepEqual(stateBadge(''), { label: '未知', tone: 'info' })
  })
})

// ---------- 事实行 ----------

describe('hostFacts', () => {
  it('一切正常：垫片 / 桥 / 主机上的 Key / 资源四行，全是正常的颜色', () => {
    const rows = hostFacts(host())
    assert.deepEqual(rows.map(r => r.id), ['shim', 'bridge', 'key', 'resources'])
    const by = Object.fromEntries(rows.map(r => [r.id, r]))
    assert.equal(by.shim!.value, '版本 0.3.0-p2 · linux/amd64')
    assert.equal(by.shim!.tone, 'ok')
    assert.equal(by.shim!.note, undefined)
    assert.equal(by.bridge!.value, '版本 1.0.0 · 垫片安装')
    assert.equal(by.bridge!.tone, 'ok')
    assert.match(by.bridge!.note ?? '', /哈希与安装记录一致/)
    assert.match(by.bridge!.note ?? '', /上一版 0\.9\.0，可以回退/)
    assert.equal(by.key!.value, '就绪 · 指定的密钥文件')
    assert.equal(by.key!.tone, 'ok')
    assert.equal(by.resources!.value, '同时最多 不限个数 · 每个运行的桥内存上限 4096 MB')
  })
  it('Hub 自带的垫片更新时标黄并说明；垫片不会从 Hub 取 Key 时提醒要先更新', () => {
    const rows = hostFacts(
      host({
        status: readyStatus({
          shim: { version: '0.2.0', capabilities: ['bridge-install-v1'], hub_version: '0.3.0-p2', update_available: true },
        }),
      }),
    )
    const shim = rows.find(r => r.id === 'shim')!
    assert.equal(shim.tone, 'warn')
    assert.match(shim.note ?? '', /Hub 自带 0\.3\.0-p2，可以更新/)
    assert.match(shim.note ?? '', /还不能从 Hub 取 Key/)
    // 没写 capabilities 的老垫片：不乱说「不能取 Key」（它根本没有 bridge status，状态会是 shim_old，由状态说明去讲）
    const old = hostFacts(host({ status: readyStatus({ shim: { version: '0.1.0' } }) })).find(r => r.id === 'shim')!
    assert.doesNotMatch(old.note ?? '', /Key/)
  })
  it('桥的文件与记录对不上、不可执行 → 标红；上一版不完整 → 说不能回退', () => {
    const bad = hostFacts(host({ status: readyStatus({ bridge: { found: true, source: 'installed', version: '1.0.0', executable: true, integrity: 'mismatch', manifest_ok: true } }) })).find(r => r.id === 'bridge')!
    assert.equal(bad.tone, 'bad')
    assert.match(bad.note ?? '', /不一致/)
    const noexec = hostFacts(host({ status: readyStatus({ bridge: { found: true, source: 'env', executable: false, manifest_ok: false } }) })).find(r => r.id === 'bridge')!
    assert.equal(noexec.tone, 'bad')
    assert.match(noexec.value, /版本未知/)
    const broken = hostFacts(
      host({ status: readyStatus({ bridge: { found: true, source: 'installed', version: '1.0.0', executable: true, integrity: 'ok', manifest_ok: true, previous: '0.9.0', previous_state: 'broken' } }) }),
    ).find(r => r.id === 'bridge')!
    assert.match(broken.note ?? '', /上一版 0\.9\.0 不完整，不能回退/)
  })
  it('没找到桥：说「没有找到」，指定的路径不可用时带上路径；缺垫片只有一行', () => {
    const nb = hostFacts(host({ status: status({ state: 'no_bridge', bridge: { found: false, source: 'flag', path: '/opt/bridge/missing', executable: false, manifest_ok: false } }) }))
    assert.equal(nb.find(r => r.id === 'bridge')!.value, '没有找到')
    assert.match(nb.find(r => r.id === 'bridge')!.note ?? '', /\/opt\/bridge\/missing/)
    const ns = hostFacts(host({ status: status({ state: 'no_shim', message: '没有垫片' }) }))
    assert.deepEqual(ns, [{ id: 'shim', label: '垫片', value: '没有安装', tone: 'warn' }])
  })
  it('主机上的 Key 没就绪：标黄并带上原因；资源写清上限与在用个数', () => {
    const rows = hostFacts(
      host({ status: readyStatus({ key: { ready: false, source: 'none', problem: '没有 Cursor API Key：…' }, resources: { max_runs: 3, slots_in_use: 1, rss_limit_mb: 0 } }) }),
    )
    const key = rows.find(r => r.id === 'key')!
    assert.equal(key.value, '没有就绪')
    assert.equal(key.tone, 'warn')
    assert.equal(key.note, '没有 Cursor API Key：…')
    assert.equal(rows.find(r => r.id === 'resources')!.value, '同时最多 3 个运行（1 个在用） · 桥内存不设上限')
  })
  it('还没探测到的状态一行事实都没有', () => {
    for (const state of ['unknown', 'pending', 'blocked', 'unsupported', 'error'] as const) {
      assert.deepEqual(hostFacts(host({ status: status({ state }) })), [], state)
    }
  })
  it('桥的来源与完整性用垫片命令行里的说法', () => {
    assert.equal(bridgeSourceLabel('flag'), '手工指定（--bridge-bin）')
    assert.equal(bridgeSourceLabel('env'), '手工指定（RELAYMESH_SDK_BRIDGE_BIN）')
    assert.equal(bridgeSourceLabel('installed'), '垫片安装')
    assert.equal(bridgeSourceLabel('path'), 'PATH 里的 cursor-sdk-bridge')
    assert.equal(bridgeSourceLabel('none'), '')
    assert.equal(bridgeSourceLabel('mystery'), 'mystery')
    assert.equal(integrityNote('ok'), '哈希与安装记录一致')
    assert.match(integrityNote('mismatch'), /不一致/)
    assert.equal(integrityNote('not_installed'), '')
    assert.equal(integrityNote(undefined), '')
  })
  it('回退只认「有上一版而且完整」', () => {
    const b = (previous?: string, previous_state?: string) => ({ status: status({ bridge: { found: true, source: 'installed', executable: true, manifest_ok: true, previous, previous_state } }) })
    assert.equal(canRollbackTo(b('0.9.0', 'ok')), true)
    assert.equal(canRollbackTo(b('0.9.0', undefined)), true, '没写状态按完整算（老垫片）')
    assert.equal(canRollbackTo(b('0.9.0', 'broken')), false)
    assert.equal(canRollbackTo(b('0.9.0', 'missing')), false)
    assert.equal(canRollbackTo(b(undefined, 'ok')), false)
    assert.equal(canRollbackTo({ status: status() }), false)
  })
})

// ---------- 检查更新 ----------

describe('checkSummary / probeRow', () => {
  it('有新版本且哈希已核对：标黄（要注意）、说清已装与最新', () => {
    const s = checkSummary({ latest: '1.1.0', installed: '1.0.0', update_available: true, verified: true, hash_sources: ['api', 'builtin'], via: 'api', message: '有新版本' })
    assert.equal(s.headline, '有新版本')
    assert.equal(s.tone, 'warn')
    assert.deepEqual(s.lines.slice(0, 2), ['官方最新版本 1.1.0', '已安装 1.0.0'])
    assert.match(s.lines[2]!, /哈希已核对/)
    assert.deepEqual(s.probes, [])
  })
  it('已是最新且已核对：绿色；没装过桥写明', () => {
    const s = checkSummary({ latest: '1.0.0', installed: '1.0.0', update_available: false, verified: true, hash_sources: ['builtin'], via: 'api', message: '已是最新' })
    assert.equal(s.tone, 'ok')
    assert.equal(checkSummary({ latest: '1.0.0', update_available: false, verified: true, message: '' }).lines[1], '这台主机还没有安装过桥')
  })
  it('内置清单里没有这个版本：说出已有的哈希来源，没有来源时不说「会被拒绝」（安装时还会再去取校验文件）', () => {
    const withSrc = checkSummary({ latest: '1.2.0', installed: '1.0.0', update_available: true, verified: false, hash_sources: ['api'], via: 'api', message: '' })
    assert.equal(withSrc.tone, 'warn')
    assert.match(withSrc.lines[2]!, /还没有这个版本；已有的可信哈希来源：官方发布接口/)
    const none = checkSummary({ latest: '1.2.0', update_available: true, verified: false, hash_sources: [], via: 'redirect', message: '' })
    assert.match(none.lines[2]!, /再去官方发布页取校验文件核对，核对不上就拒绝安装/)
    assert.doesNotMatch(none.lines[2]!, /现在安装会被拒绝/)
    assert.ok(none.lines.some(l => /只取到了版本号/.test(l)), '走重定向只取到版本号要说')
  })
  it('各下载源的测速：通的写延迟与大小，不通的写原因', () => {
    const s = checkSummary({
      latest: '1.0.0', update_available: false, verified: true, message: '',
      probe: [
        { source: 'github', ok: true, latency_ms: 420, size: 65536 },
        { source: 'fast', ok: false, message: '连接超时' },
        { source: 'bare', ok: true },
      ],
    })
    assert.deepEqual(s.probes, [
      { source: 'github', ok: true, text: '420 毫秒 · 64 KB' },
      { source: 'fast', ok: false, text: '连接超时' },
      { source: 'bare', ok: true, text: '可用' },
    ])
    assert.deepEqual(probeRow({ source: 'x', ok: false }), { source: 'x', ok: false, text: '不通' })
  })
})

// ---------- 任务 ----------

describe('progressView', () => {
  it('知道总大小：给百分比；不知道：不确定进度；还没开始下载：没有', () => {
    assert.deepEqual(progressView({ phase: 'download', source: 'github', bytes: 12.3 * 1024 * 1024, total: 30 * 1024 * 1024 }), { percent: 41, text: '已下载 12.3 MB / 30.0 MB（来源 github）' })
    assert.deepEqual(progressView({ bytes: 2048 }), { percent: null, text: '已下载 2 KB' })
    assert.equal(progressView({ bytes: 0 }), null)
    assert.equal(progressView(undefined), null)
    assert.equal(progressView({ bytes: 5, total: 0 })?.percent, null)
  })
  it('百分比夹在 0–100 之间（字节数超过总大小、为负都不越界）', () => {
    assert.equal(progressView({ bytes: 200, total: 100 })?.percent, 100)
    assert.equal(progressView({ bytes: -5, total: 100 })?.percent, 0)
  })
})

describe('jobView', () => {
  it('进行中：有阶段与下载进度，还没有结论', () => {
    const v = jobView(runningJob({ phase: 'download', progress: { phase: 'download', source: 'github', bytes: 1024 * 1024, total: 4 * 1024 * 1024 } }))
    assert.equal(v.kindLabel, '安装桥')
    assert.equal(v.stateLabel, '进行中')
    assert.equal(v.active, true)
    assert.equal(v.phase, '下载')
    assert.equal(v.progress?.percent, 25)
    assert.deepEqual(v.results, [])
  })
  it('等批准：说「等待批准」，仍算在进行（要继续轮询）', () => {
    const v = jobView(runningJob({ state: 'pending', message: '等你在 ExecMesh 里批准' }))
    assert.equal(v.stateLabel, '等待批准')
    assert.equal(v.active, true)
    assert.equal(v.progress, null)
    assert.equal(jobActive({ state: 'pending' }), true)
    assert.equal(jobActive({ state: 'running' }), true)
    assert.equal(jobActive({ state: 'failed' }), false)
    assert.equal(jobActive(undefined), false)
  })
  it('失败：带原因、下一步与稳定的错误码；结束后不再显示进度', () => {
    const v = jobView(runningJob({ state: 'failed', message: '网络不通', next: '换个源再试', code: 'no_network', progress: { bytes: 10, total: 100 } }))
    assert.equal(v.stateLabel, '失败')
    assert.equal(v.tone, 'bad')
    assert.equal(v.active, false)
    assert.equal(v.message, '网络不通')
    assert.equal(v.next, '换个源再试')
    assert.equal(v.code, 'no_network')
    assert.equal(v.progress, null)
    assert.equal(jobView(runningJob({ state: 'succeeded', code: 'stale' })).code, '', '成功的任务不显示错误码')
  })
  it('安装成功：写版本、上一版、来源、下载量、用时、哈希核对与启动自检', () => {
    const v = jobView(
      runningJob({
        state: 'succeeded', message: '已安装',
        install: {
          version: '1.1.0', previous: '1.0.0', source: 'fast', hash_sources: ['api', 'builtin'], verified: true, downloaded_bytes: 30 * 1024 * 1024, elapsed_ms: 8300,
          selfcheck: { bridge_version: '1.1.0', protocol: 'sdk.v1', start_ms: 420 },
        },
      }),
    )
    assert.equal(v.tone, 'ok')
    assert.deepEqual(v.results, [
      '版本 1.1.0（上一版 1.0.0，可以回退）',
      '来源 fast，下载 30.0 MB，用时 8.3 秒',
      '哈希已核对（官方发布接口、垫片内置清单）',
      '启动自检通过（桥 1.1.0，协议 sdk.v1，启动 420 毫秒）',
    ])
  })
  it('哈希没在内置清单里时不写「已核对内置清单」；首次安装没有上一版', () => {
    const v = jobView(runningJob({ state: 'succeeded', message: '', install: { version: '1.2.0', hash_sources: ['api', 'sums'], verified: false } }))
    assert.equal(v.results[0], '版本 1.2.0')
    assert.ok(v.results.some(l => l === '哈希按 官方发布接口、发布页校验文件 核对'), v.results.join('|'))
    assert.ok(!v.results.some(l => /已核对/.test(l)))
  })
  it('回退成功：写从哪到哪；检查更新的结果走摘要', () => {
    const rb = jobView(runningJob({ kind: 'rollback', state: 'succeeded', message: '', rollback: { from: '1.1.0', to: '1.0.0', selfcheck: { bridge_version: '1.0.0' } } }))
    assert.equal(rb.kindLabel, '回退桥')
    assert.deepEqual(rb.results, ['已回退：1.1.0 → 1.0.0', '启动自检通过（桥 1.0.0）'])
    const ck = jobView(runningJob({ kind: 'check', state: 'succeeded', message: '有新版本', check: { latest: '1.1.0', installed: '1.0.0', update_available: true, verified: true, message: '有新版本' } }))
    assert.equal(ck.kindLabel, '检查更新')
    assert.equal(ck.check?.headline, '有新版本')
    assert.deepEqual(ck.results, [])
  })
  it('各种任务的名字；阶段不认识就原样显示', () => {
    assert.equal(jobView(runningJob({ kind: 'shim_install' })).kindLabel, '安装垫片')
    assert.equal(jobView(runningJob({ kind: 'status' })).kindLabel, '状态检测')
    assert.equal(phaseLabel('selfcheck'), '启动自检')
    assert.equal(phaseLabel('activate'), '切换版本')
    assert.equal(phaseLabel('mystery'), 'mystery')
    assert.equal(phaseLabel(undefined), '')
  })
})

// ---------- 操作 ----------

describe('hostActions', () => {
  const states = (a: ReturnType<typeof hostActions>) => Object.fromEntries(Object.values(a).map(x => [x.id, x.enabled ? 'on' : x.visible ? 'off' : 'hidden']))

  it('一切正常：检测 / 检查 / 测速 / 安装（更新）/ 回退都能点；垫片已是最新就不摆出来', () => {
    const a = hostActions(host())
    assert.deepEqual(states(a), { refresh: 'on', check: 'on', probe: 'on', install: 'on', rollback: 'on', shim: 'hidden' })
    assert.equal(a.install.label, '更新桥')
    assert.equal(a.rollback.label, '回退到上一版')
  })
  it('安装按钮的字：缺桥「安装桥」、桥坏了「重新安装桥」、查到有新版本「更新桥到 X」、已是最新「重新安装桥」', () => {
    assert.equal(hostActions(host({ status: status({ state: 'no_bridge', shim: { version: '0.3.0-p2' }, bridge: { found: false, source: 'none', executable: false, manifest_ok: false } }) })).install.label, '安装桥')
    assert.equal(hostActions(host({ status: status({ state: 'bridge_broken', shim: { version: '0.3.0-p2' }, bridge: { found: true, source: 'installed', executable: false, manifest_ok: false } }) })).install.label, '重新安装桥')
    assert.equal(hostActions(host({ check: { latest: '1.1.0', installed: '1.0.0', update_available: true, verified: true, message: '' } })).install.label, '更新桥到 1.1.0')
    assert.equal(hostActions(host({ check: { latest: '1.0.0', installed: '1.0.0', update_available: false, verified: true, message: '' } })).install.label, '重新安装桥')
  })
  it('没有上一版就不摆「回退」；上一版不完整就摆出来但不能点并说原因', () => {
    const noPrev = hostActions(host({ status: readyStatus({ bridge: { found: true, source: 'installed', version: '1.0.0', executable: true, manifest_ok: true } }) }))
    assert.equal(noPrev.rollback.visible, false)
    const broken = hostActions(host({ status: readyStatus({ bridge: { found: true, source: 'installed', version: '1.0.0', executable: true, manifest_ok: true, previous: '0.9.0', previous_state: 'broken' } }) }))
    assert.equal(broken.rollback.visible, true)
    assert.equal(broken.rollback.enabled, false)
    assert.match(broken.rollback.why, /上一个版本 0\.9\.0 不完整/)
  })
  it('缺垫片 / 垫片太旧：只有「装 / 更新垫片」和「重新检测」能点，别的说明要先装垫片', () => {
    const noShim = hostActions(host({ status: status({ state: 'no_shim', message: '没有垫片' }) }))
    assert.deepEqual(states(noShim), { refresh: 'on', check: 'off', probe: 'off', install: 'off', rollback: 'hidden', shim: 'on' })
    assert.equal(noShim.shim.label, '安装垫片')
    assert.match(noShim.install.why, /要先安装 \/ 更新垫片/)
    const old = hostActions(host({ status: status({ state: 'shim_old', message: '垫片太旧', shim: { version: '0.1.0' } }) }))
    assert.equal(old.shim.label, '更新垫片')
    assert.equal(old.shim.enabled, true)
    assert.equal(old.check.enabled, false)
  })
  it('垫片比 Hub 自带的旧（但还能用）：照常能操作桥，同时给出「更新垫片」', () => {
    const a = hostActions(host({ status: readyStatus({ shim: { version: '0.2.0', hub_version: '0.3.0-p2', update_available: true, capabilities: ['bridge-install-v1'] } }) }))
    assert.equal(a.shim.visible, true)
    assert.equal(a.shim.enabled, true)
    assert.equal(a.shim.label, '更新垫片')
    assert.equal(a.install.enabled, true)
  })
  it('装垫片不可用的原因：Hub 没带垫片包、没有对外地址（没读到设置时不拦）', () => {
    const base = host({ status: status({ state: 'no_shim', message: '' }) })
    const noDist = hostActions(host({ status: base.status, shim_install: { available: false, hub_version: '0.3.0-p2', reason: '这个 Hub 没有自带垫片分发包（构建时没有带上垫片）' } }))
    assert.equal(noDist.shim.enabled, false)
    assert.match(noDist.shim.why, /没有自带垫片分发包/)
    const noDistNoReason = hostActions(host({ status: base.status, shim_install: { available: false, hub_version: '0.3.0-p2' } }))
    assert.match(noDistNoReason.shim.why, /没法替主机安装/)
    const noUrl = hostActions(base, { hubInstallOk: false })
    assert.equal(noUrl.shim.enabled, false)
    assert.match(noUrl.shim.why, /Hub 对外地址/)
    assert.equal(hostActions(base, { hubInstallOk: true }).shim.enabled, true)
    assert.equal(hostActions(base).shim.enabled, true, '设置还没读到：交给服务端判断（它会说 hub_url_missing）')
  })
  it('被闸门挡住：只能看，原因就是服务端给的说明；「重新检测」仍能点（放行之后点一下就能看到）', () => {
    const a = hostActions(host({ status: status({ state: 'blocked', message: '这台主机的「模型访问」没有开' }) }))
    assert.deepEqual(states(a), { refresh: 'on', check: 'off', probe: 'off', install: 'off', rollback: 'hidden', shim: 'hidden' })
    assert.equal(a.install.why, '这台主机的「模型访问」没有开')
  })
  it('不支持这类主机：什么都不能点（包括重新检测），原因是服务端给的说明', () => {
    const a = hostActions(host({ status: status({ state: 'unsupported', message: 'SSH 主机暂不支持 Hub 一键管理垫片与桥' }) }))
    assert.deepEqual(states(a), { refresh: 'off', check: 'off', probe: 'off', install: 'off', rollback: 'hidden', shim: 'hidden' })
    assert.equal(a.refresh.why, 'SSH 主机暂不支持 Hub 一键管理垫片与桥')
  })
  it('有操作在进行：所有按钮先不能点，原因写明在做什么；等批准也算在进行', () => {
    for (const state of ['running', 'pending'] as const) {
      const a = hostActions(host({ job: runningJob({ kind: 'install', state }) }))
      assert.deepEqual(states(a), { refresh: 'off', check: 'off', probe: 'off', install: 'off', rollback: 'off', shim: 'hidden' }, state)
      assert.match(a.install.why, /正在进行「安装桥」/)
      assert.match(a.refresh.why, /正在进行「安装桥」/)
    }
    // 已经结束的任务不挡
    assert.equal(hostActions(host({ job: runningJob({ state: 'succeeded' }) })).install.enabled, true)
    assert.equal(hostActions(host({ job: runningJob({ state: 'failed' }) })).install.enabled, true)
  })
  it('状态还在检测：先不能操作，说在检测；主机不在线：说不在线、但可以重新检测', () => {
    const probing = hostActions(host({ status: status({ state: 'pending', message: '' }) }))
    assert.equal(probing.install.enabled, false)
    assert.match(probing.install.why, /正在检测/)
    assert.equal(probing.refresh.enabled, false)
    const offline = hostActions(host({ online: false }))
    assert.equal(offline.install.enabled, false)
    assert.match(offline.install.why, /不在线/)
    assert.equal(offline.refresh.enabled, true)
  })
  it('还没检测过（未知 / 出错）：先点重新检测，装 / 查 / 回退都不给点', () => {
    for (const state of ['unknown', 'error'] as const) {
      const a = hostActions(host({ status: status({ state, message: '' }) }))
      assert.deepEqual(states(a), { refresh: 'on', check: 'off', probe: 'off', install: 'off', rollback: 'hidden', shim: 'hidden' }, state)
      assert.match(a.check.why, /重新检测/)
    }
  })
  it('能点的操作 why 为空；摆不出来的操作 why 也为空', () => {
    const a = hostActions(host())
    for (const x of Object.values(a)) if (x.enabled) assert.equal(x.why, '', x.id)
    assert.equal(a.shim.why, '')
  })
})

// ---------- 轮询 ----------

describe('轮询', () => {
  it('有任务在进行（含等批准）或状态在检测时轮询；其余不轮询', () => {
    assert.equal(needsPoll(host({ job: runningJob() })), true)
    assert.equal(needsPoll(host({ job: runningJob({ state: 'pending' }) })), true)
    assert.equal(needsPoll(host({ status: status({ state: 'pending', message: '' }) })), true)
    assert.equal(needsPoll(host()), false)
    assert.equal(needsPoll(host({ job: runningJob({ state: 'succeeded' }) })), false)
    assert.equal(needsPoll(host({ job: runningJob({ state: 'failed' }) })), false)
    assert.equal(needsPoll(null), false)
    assert.equal(needsPoll(undefined), false)
  })
  it('间隔随时间放缓：刚开始 2 秒，久了 8 秒，且单调不减', () => {
    assert.equal(pollDelayMs(0), 2000)
    assert.equal(pollDelayMs(29_999), 2000)
    assert.equal(pollDelayMs(30_000), 4000)
    assert.equal(pollDelayMs(119_999), 4000)
    assert.equal(pollDelayMs(120_000), 8000)
    assert.equal(pollDelayMs(3_600_000), 8000)
    let prev = 0
    for (let t = 0; t < 400_000; t += 5000) {
      const d = pollDelayMs(t)
      assert.ok(d >= prev, `t=${t}`)
      prev = d
    }
  })

  describe('操作刚结束、状态还没跟上', () => {
    // 服务端在安装 / 更新 / 回退 / 装垫片结束后会在后台重新检测一次；「自动检测」关掉时读取接口不替我们等它，
    // 刚结束那一刻读到的可能还是旧状态——任务的结束时间晚于状态的检测时间，就要再读几次
    const FIN = '2026-12-08T10:00:10Z'
    const finMs = Date.parse(FIN)
    const done = (over: Partial<SdkJobView> = {}) => runningJob({ state: 'succeeded', finished_at: FIN, ...over })
    const stale = (checked: string | undefined, jobOver: Partial<SdkJobView> = {}) =>
      host({ job: done(jobOver), status: readyStatus({ checked_at: checked }) })

    it('状态的检测时间早于任务结束时间：状态是旧的，继续轮询', () => {
      assert.equal(statusStaleAfterJob(stale('2026-12-08T10:00:00Z'), finMs + 3000), true)
      assert.equal(needsPoll(stale('2026-12-08T10:00:00Z'), finMs + 3000), true)
    })
    it('状态的检测时间不早于任务结束时间：已经跟上，不再轮询', () => {
      assert.equal(statusStaleAfterJob(stale(FIN), finMs + 3000), false)
      assert.equal(statusStaleAfterJob(stale('2026-12-08T10:00:12Z'), finMs + 3000), false)
      assert.equal(needsPoll(stale('2026-12-08T10:00:12Z'), finMs + 3000), false)
    })
    it('状态没有检测时间（从没检测过）也算旧的', () => {
      assert.equal(statusStaleAfterJob(stale(undefined), finMs + 3000), true)
    })
    it('失败的任务同样会触发后台重检，同样要等', () => {
      assert.equal(statusStaleAfterJob(stale('2026-12-08T10:00:00Z', { state: 'failed' }), finMs + 3000), true)
    })
    it('检查更新不改变状态，不等', () => {
      assert.equal(statusStaleAfterJob(stale('2026-12-08T10:00:00Z', { kind: 'check' }), finMs + 3000), false)
    })
    it('最多等 SETTLE_WAIT_MS，之后按现有的显示', () => {
      assert.equal(SETTLE_WAIT_MS, 60_000)
      assert.equal(statusStaleAfterJob(stale('2026-12-08T10:00:00Z'), finMs + SETTLE_WAIT_MS), true, '刚好到点还算')
      assert.equal(statusStaleAfterJob(stale('2026-12-08T10:00:00Z'), finMs + SETTLE_WAIT_MS + 1), false)
    })
    it('任务还在进行时不归它管（那是 needsPoll 的前半）；没有结束时间 / 时间格式不对 / 没有任务都不等', () => {
      assert.equal(statusStaleAfterJob(host({ job: runningJob() }), finMs), false)
      assert.equal(statusStaleAfterJob(host({ job: done({ finished_at: undefined }) }), finMs), false)
      assert.equal(statusStaleAfterJob(host({ job: done({ finished_at: 'yesterday' }) }), finMs), false)
      assert.equal(statusStaleAfterJob(host(), finMs), false)
      assert.equal(statusStaleAfterJob(null, finMs), false)
      assert.equal(statusStaleAfterJob(undefined, finMs), false)
    })
    it('浏览器时钟比 Hub 慢：now 早于结束时间也照样追（两个时间都是 Hub 的，不受影响）', () => {
      assert.equal(statusStaleAfterJob(stale('2026-12-08T10:00:00Z'), finMs - 5 * 60_000), true)
    })
  })
})

describe('执行模式的提示', () => {
  it('只有「需批准」说一句，且点明会停在等待批准、要去 ExecMesh 批准；其余模式没有提示', () => {
    const t = modeNote('approve')
    assert.match(t, /需批准/)
    assert.match(t, /等待批准/)
    assert.match(t, /ExecMesh/)
    for (const m of ['auto', 'readonly', '', undefined, 'future']) assert.equal(modeNote(m), '', String(m))
  })
})

describe('主按钮', () => {
  it('缺垫片 / 垫片太旧 → 装垫片；缺桥 / 桥坏了 → 装桥', () => {
    for (const s of ['no_shim', 'shim_old'] as const) assert.equal(primaryAction(host({ status: status({ state: s }) })), 'shim', s)
    for (const s of ['no_bridge', 'bridge_broken'] as const) assert.equal(primaryAction(host({ status: status({ state: s }) })), 'install', s)
  })
  it('就绪：检查更新发现有新版才推荐更新桥，否则没有主按钮', () => {
    assert.equal(primaryAction(host()), '')
    const chk = (over: Partial<SdkCheckView>): SdkCheckView => ({ latest: '1.0.0', update_available: false, verified: true, message: '', ...over })
    assert.equal(primaryAction(host({ check: chk({ latest: '1.1.0', update_available: true }) })), 'install')
    assert.equal(primaryAction(host({ check: chk({ update_available: false }) })), '')
  })
  it('不能操作的状态没有主按钮', () => {
    for (const s of ['unsupported', 'blocked', 'pending', 'error', 'unknown'] as const) assert.equal(primaryAction(host({ status: status({ state: s }) })), '', s)
    assert.equal(primaryAction(null), '')
    assert.equal(primaryAction(undefined), '')
  })
})

// ---------- 主机候选 ----------

describe('主机候选', () => {
  const h = (code: string, over: Partial<SdkHostView> = {}) => host({ machine_code: code, name: code, ...over })
  const unsupported = { status: status({ state: 'unsupported', message: 'x' }) }

  it('候选里写在线情况、SDK 预设个数与不支持', () => {
    const cs = hostChoices([h('A', { presets: 2 }), h('B', { online: false, presets: 0, ...unsupported }), h('C', { name: '' })])
    assert.deepEqual(cs.map(c => c.note), ['在线 · 2 个 SDK 预设', '离线 · 不支持一键管理', '在线 · 1 个 SDK 预设'])
    assert.deepEqual(cs.map(c => c.unsupported), [false, true, false])
    assert.equal(cs[2]!.label, 'C', '没有名字就用机器码')
    assert.deepEqual(hostChoices(null), [])
  })
  it('默认主机：调用方指定的优先；其次有 SDK 预设且在线、有预设、在线且支持、支持、第一台', () => {
    const list = [
      h('U', { presets: 5, ...unsupported }),
      h('OFF', { online: false, presets: 0 }),
      h('ON', { presets: 0 }),
      h('PRE-OFF', { online: false, presets: 1 }),
      h('PRE-ON', { presets: 1 }),
    ]
    assert.equal(pickHost(list), 'PRE-ON')
    assert.equal(pickHost(list, 'OFF'), 'OFF')
    assert.equal(pickHost(list, 'GONE'), 'PRE-ON', '指定的主机不在清单里就按默认规则')
    assert.equal(pickHost(list.filter(x => x.machine_code !== 'PRE-ON')), 'PRE-OFF')
    assert.equal(pickHost(list.filter(x => !x.machine_code.startsWith('PRE'))), 'ON')
    assert.equal(pickHost([list[0]!, list[1]!]), 'OFF')
    assert.equal(pickHost([list[0]!]), 'U', '都不支持：给第一台，让人看到原因')
    assert.equal(pickHost([]), '')
    assert.equal(pickHost(undefined), '')
  })
})

// ---------- 错误 ----------

describe('sdkErrorView', () => {
  it('原因、下一步与错误码取自接口回复；缺字段不崩', () => {
    assert.deepEqual(sdkErrorView({ message: '这台主机上正在进行「安装桥」', code: 'sdk_busy', data: { next: '进度见卡片上的任务条。' } }), {
      message: '这台主机上正在进行「安装桥」', next: '进度见卡片上的任务条。', code: 'sdk_busy',
    })
    assert.deepEqual(sdkErrorView({ message: '  x  ' }), { message: 'x', next: '', code: '' })
    assert.deepEqual(sdkErrorView(null), { message: '请求失败', next: '', code: '' })
    assert.equal(sdkErrorView({ message: 'm', data: { next: 42 } }).next, '', 'next 不是文字就不用')
  })
})

// ---------- Hub 保管的 Key ----------

describe('hubKeyView / keyProblem', () => {
  it('四种状态：还没保存 / 已保存 / 保存了但解不开 / Hub 不能保管', () => {
    const none = hubKeyView({ set: false, readable: false, vault_ok: true })
    assert.equal(none.tone, 'info')
    assert.equal(none.canSet, true)
    assert.equal(none.canClear, false)
    assert.equal(none.setLabel, '保存')
    const ok = hubKeyView({ set: true, readable: true, vault_ok: true, saved_at: '2026-12-08T10:00:00Z' })
    assert.equal(ok.tone, 'ok')
    assert.equal(ok.headline, '已保存')
    assert.equal(ok.setLabel, '替换')
    assert.equal(ok.canClear, true)
    const unreadable = hubKeyView({ set: true, readable: false, vault_ok: true })
    assert.equal(unreadable.tone, 'bad')
    assert.match(unreadable.detail, /主密钥文件丢了或被换过/)
    assert.equal(unreadable.setLabel, '重新设置')
    assert.equal(unreadable.canSet, true)
    assert.equal(unreadable.canClear, true)
    const noVault = hubKeyView({ set: false, readable: false, vault_ok: false })
    assert.equal(noVault.tone, 'warn')
    assert.equal(noVault.canSet, false)
    assert.match(noVault.detail, /持久的数据目录/)
    assert.equal(hubKeyView({ set: true, readable: false, vault_ok: false }).canClear, true, '没有保险库但库里留着一份密文：仍能清掉')
    assert.equal(hubKeyView(null).canSet, false)
  })
  it('说明里不把票据说成「限定本机」，并如实写出进程列表的残留风险与避开办法', () => {
    for (const text of [HUB_KEY_HOW, HUB_KEY_RISK]) assert.doesNotMatch(text, /限定|仅限|只有这台|绑定/)
    assert.match(HUB_KEY_HOW, /一次性票据/)
    assert.match(HUB_KEY_HOW, /只放内存/)
    assert.match(HUB_KEY_RISK, /进程列表/)
    assert.match(HUB_KEY_RISK, /同机的其他用户/)
    assert.match(HUB_KEY_RISK, /主机上的 Key/)
  })
  it('Key 的形状：空、带空白或控制字符、带 NAME= 前缀、过长都挡；正常的 Key 过', () => {
    assert.equal(keyProblem('key_0123456789abcdef0123456789abcdef'), '')
    assert.equal(keyProblem('  key_0123456789abcdef  '), '', '两端的空白会被修剪')
    assert.equal(keyProblem('abc+/=='), '', '末尾的 = 是 base64 的填充，不是前缀')
    assert.match(keyProblem(''), /请粘贴/)
    assert.match(keyProblem('   '), /请粘贴/)
    assert.match(keyProblem('key one'), /空白或控制字符/)
    assert.match(keyProblem('key\none'), /空白或控制字符/)
    assert.match(keyProblem('key\u0000x'), /空白或控制字符/)
    assert.match(keyProblem('key\u007fx'), /空白或控制字符/)
    assert.match(keyProblem('CURSOR_API_KEY=abc123'), /NAME= 前缀/)
    assert.match(keyProblem('export CURSOR_API_KEY=abc'), /空白/)
    assert.equal(keyProblem('a'.repeat(4096)), '')
    assert.match(keyProblem('a'.repeat(4097)), /太长/)
    assert.match(keyProblem('中'.repeat(1366)), /太长/, '按字节算：中文 3 字节')
  })
  it('问题说明里绝不回显 Key 本身', () => {
    const secret = 'CURSOR_API_KEY=sk-canary-DO-NOT-ECHO'
    assert.doesNotMatch(keyProblem(secret), /canary/)
    assert.doesNotMatch(keyProblem('sk canary with space'), /canary/)
  })
})

// ---------- Hub 对外地址 ----------

describe('Hub 对外地址', () => {
  it('说明现在生效的地址、来源，以及只能装垫片、不能送 Key 的提醒', () => {
    assert.equal(hubAddrView(null).headline, '读取中…')
    const none = hubAddrView({ source: 'none', install_ok: false, ticket_ok: false, note: '还没有告诉 Hub…' })
    assert.equal(none.tone, 'warn')
    assert.equal(none.detail, '还没有告诉 Hub…')
    assert.equal(hubAddrView({ source: 'none', install_ok: false, ticket_ok: false }).detail.length > 0, true)
    const ok = hubAddrView({ url: 'https://hub.example.com', source: 'settings', install_ok: true, ticket_ok: true })
    assert.deepEqual(ok, { tone: 'ok', headline: 'https://hub.example.com', detail: '来自这里填的地址' })
    const http = hubAddrView({ url: 'http://10.0.0.5:18775', source: 'env', install_ok: true, ticket_ok: false, note: '这个地址是 http：…' })
    assert.equal(http.tone, 'warn')
    assert.equal(http.detail, '来自环境变量 RELAYMESH_PUBLIC_URL；这个地址是 http：…')
    assert.match(hubAddrView({ url: 'https://h', source: 'oauth', install_ok: true, ticket_ok: true }).detail, /设置页的「对外地址」/)
  })
  it('规整只去空白与末尾斜杠', () => {
    assert.equal(normHubUrl('  https://hub.example.com/// '), 'https://hub.example.com')
    assert.equal(normHubUrl(''), '')
    assert.equal(normHubUrl('https://hub.example.com/a/b/'), 'https://hub.example.com/a/b')
  })
  it('http 地址（非环回）会提醒 Key 只走 https；https 与环回的 http 不提醒；填错的不提醒（有别的错误在说）', () => {
    assert.match(hubUrlTicketWarning('http://hub.example.com'), /Key 只会通过 https/)
    assert.match(hubUrlTicketWarning('http://192.168.1.5:18775'), /Key 只会通过 https/)
    assert.equal(hubUrlTicketWarning('https://hub.example.com'), '')
    assert.equal(hubUrlTicketWarning('http://127.0.0.1:18794'), '')
    assert.equal(hubUrlTicketWarning('http://localhost:18794'), '')
    assert.equal(hubUrlTicketWarning('http://a.localhost'), '')
    assert.equal(hubUrlTicketWarning('http://[::1]:18794'), '')
    assert.equal(hubUrlTicketWarning(''), '')
    assert.equal(hubUrlTicketWarning('http://'), '')
  })
})

// ---------- 与服务端共用的校验用例 ----------

interface SharedCase {
  in: string
  ok: boolean
  want?: string
  defer?: boolean
}

function loadSharedCases(): { mirror_names: SharedCase[]; mirror_prefixes: SharedCase[]; hub_urls: SharedCase[] } {
  for (const base of [process.cwd(), join(process.cwd(), '..')]) {
    const p = join(base, 'internal', 'store', 'testdata', 'sdk_settings_cases.json')
    if (existsSync(p)) return JSON.parse(readFileSync(p, 'utf8'))
  }
  throw new Error('找不到 internal/store/testdata/sdk_settings_cases.json，请在仓库根目录或 frontend 目录下运行测试')
}

describe('镜像与 Hub 地址的校验与服务端是同一口径（共用用例 internal/store/testdata/sdk_settings_cases.json）', () => {
  const cases = loadSharedCases()

  // 前端是服务端的子集：服务端接受的绝不拒绝；服务端拒绝的也要拒绝（标了 defer 的留给服务端）
  const check = (label: string, list: SharedCase[], problem: (s: string) => string) => {
    it(`${label}：${list.length} 条`, () => {
      assert.ok(list.length >= 15, '用例太少')
      const wrong: string[] = []
      for (const c of list) {
        const got = problem(c.in)
        if (c.ok && got !== '') wrong.push(`${JSON.stringify(c.in)} 服务端接受，前端不该拒绝：${got}`)
        else if (!c.ok && !c.defer && got === '') wrong.push(`${JSON.stringify(c.in)} 服务端拒绝，前端也该拒绝`)
      }
      assert.deepEqual(wrong, [], `${label}与服务端不一致的用例：\n${wrong.join('\n')}`)
    })
  }
  check('镜像名', cases.mirror_names, mirrorNameProblem)
  check('镜像前缀', cases.mirror_prefixes, mirrorPrefixProblem)
  check('Hub 地址', cases.hub_urls, hubUrlProblem)

  it('Hub 地址里空串是合法的（= 清除这一项）', () => {
    assert.equal(hubUrlProblem(''), '')
    assert.equal(hubUrlProblem('   '), '')
  })
  it('规整只去空白与末尾斜杠，与服务端对「去掉末尾斜杠」的结果一致', () => {
    for (const c of cases.hub_urls) {
      if (!c.ok || c.want === undefined || c.in.trim() === '') continue
      // 服务端还会把协议与域名按规整格式写（例如 HTTPS://Hub → https://Hub）；前端只比较路径部分前的结构，所以只核对末尾斜杠这一点
      if (c.in.trim().toLowerCase().replace(/\/+$/, '') === c.want.toLowerCase()) assert.equal(normHubUrl(c.in).toLowerCase(), c.want.toLowerCase(), c.in)
    }
  })
})

// ---------- 设置草稿 ----------

describe('设置草稿', () => {
  const saved = (over: Partial<SdkSettingsView> = {}): SdkSettingsView => ({
    mirrors: [
      { name: 'fast', origin: 'https://mirror.example.com', has_path: true },
      { name: 'cn', origin: 'https://cn.example.org', has_path: false },
    ],
    detect: 'auto',
    hub_url: 'https://hub.example.com',
    ...over,
  })
  const limit = 8

  it('从已保存的设置得到草稿：镜像只带名字 / 域名，前缀留空（读接口从不回显前缀）', () => {
    const d = draftOfSettings(saved())
    assert.deepEqual(d.mirrors.map(m => [m.name, m.origin, m.hasPath, m.prefix, m.saved, m.removed]), [
      ['fast', 'https://mirror.example.com', true, '', true, false],
      ['cn', 'https://cn.example.org', false, '', true, false],
    ])
    assert.equal(d.detect, 'auto')
    assert.equal(d.hubUrl, 'https://hub.example.com')
    assert.deepEqual(draftOfSettings(null), { mirrors: [], detect: 'auto', hubUrl: '' })
    assert.equal(draftOfSettings(saved({ detect: 'off' })).detect, 'off')
  })
  it('没有改动：没有补丁、不脏；三种改动各自只带自己那一项', () => {
    const s = saved()
    assert.equal(buildPatch(s, draftOfSettings(s)), null)
    assert.equal(settingsDirty(s, draftOfSettings(s)), false)

    const d1 = draftOfSettings(s)
    d1.detect = 'off'
    assert.deepEqual(buildPatch(s, d1), { detect: 'off' })

    const d2 = draftOfSettings(s)
    d2.hubUrl = 'https://hub2.example.com'
    assert.deepEqual(buildPatch(s, d2), { hub_url: 'https://hub2.example.com' })

    const d3 = draftOfSettings(s)
    d3.mirrors[0]!.removed = true
    assert.deepEqual(buildPatch(s, d3), { mirrors: [{ name: 'cn' }] })
    assert.equal(settingsDirty(s, d3), true)
  })
  it('地址：末尾斜杠的差别不算改动；清空 = 发空串清除；空白不算内容', () => {
    const s = saved()
    const d = draftOfSettings(s)
    d.hubUrl = ' https://hub.example.com/ '
    assert.equal(buildPatch(s, d), null)
    d.hubUrl = ''
    assert.deepEqual(buildPatch(s, d), { hub_url: '' })
    const noUrl = saved({ hub_url: '' })
    const d2 = draftOfSettings(noUrl)
    d2.hubUrl = '   '
    assert.equal(buildPatch(noUrl, d2), null)
  })
  it('镜像：保留的行不带前缀（服务端沿用原来的），新行与改了前缀的行才带；整份替换', () => {
    const s = saved()
    const d = draftOfSettings(s)
    const added = blankMirror()
    added.name = ' fresh '
    added.prefix = ' https://fresh.example.com/gh '
    d.mirrors.push(added)
    d.mirrors[1]!.prefix = 'https://cn2.example.org/'
    assert.deepEqual(buildPatch(s, d), {
      mirrors: [{ name: 'fast' }, { name: 'cn', prefix: 'https://cn2.example.org/' }, { name: 'fresh', prefix: 'https://fresh.example.com/gh' }],
    })
  })
  it('点了「添加」又什么都没写的空白行不算：不进补丁、不报错、不算改动', () => {
    const s = saved()
    const d = draftOfSettings(s)
    d.mirrors.push(blankMirror(), blankMirror())
    assert.equal(keptMirrors(d).length, 2)
    assert.equal(buildPatch(s, d), null)
    assert.equal(hasProblems(settingsProblems(d, limit)), false)
  })
  it('新行的 key 互不相同且不会和已保存的行重合', () => {
    const a = blankMirror()
    const b = blankMirror()
    assert.notEqual(a.key, b.key)
    assert.ok(a.key < 0 && b.key < 0)
    assert.ok(draftOfSettings(saved()).mirrors.every(m => m.key > 0))
  })
  it('全部删光：补丁是空清单（清空镜像），不是「没改动」', () => {
    const s = saved()
    const d = draftOfSettings(s)
    for (const m of d.mirrors) m.removed = true
    assert.deepEqual(buildPatch(s, d), { mirrors: [] })
    // 本来就没有镜像、也没添加：不算改动
    const none = saved({ mirrors: [] })
    assert.equal(buildPatch(none, draftOfSettings(none)), null)
  })
  it('一眼看得出的问题：新行缺名字 / 缺前缀 / 名字非法 / 前缀非法 / 重名，各落在自己那一行', () => {
    const s = saved()
    const d = draftOfSettings(s)
    const noPrefix = blankMirror()
    noPrefix.name = 'extra'
    const badName = blankMirror()
    badName.name = 'github'
    badName.prefix = 'https://x.example.com/'
    const badPrefix = blankMirror()
    badPrefix.name = 'plain'
    badPrefix.prefix = 'http://x.example.com/'
    const dup = blankMirror()
    dup.name = 'FAST'
    dup.prefix = 'https://y.example.com/'
    d.mirrors.push(noPrefix, badName, badPrefix, dup)
    const p = settingsProblems(d, limit)
    assert.equal(hasProblems(p), true)
    assert.match(p.rows[noPrefix.key]!.prefix!, /请写前缀/)
    assert.match(p.rows[badName.key]!.name!, /保留名/)
    assert.match(p.rows[badPrefix.key]!.prefix!, /https/)
    assert.match(p.rows[dup.key]!.name!, /重复/)
    assert.equal(p.rows[d.mirrors[0]!.key], undefined, '已保存、没改前缀的行没有问题')
  })
  it('已保存的镜像只在填了新前缀时才检查前缀；名字不能改所以不检查', () => {
    const d = draftOfSettings(saved())
    assert.equal(hasProblems(settingsProblems(d, limit)), false)
    d.mirrors[0]!.prefix = 'http://insecure.example.com/'
    const p = settingsProblems(d, limit)
    assert.match(p.rows[d.mirrors[0]!.key]!.prefix!, /https/)
    d.mirrors[0]!.prefix = 'https://ok.example.com/'
    assert.equal(hasProblems(settingsProblems(d, limit)), false)
  })
  it('已标记删除的行不检查、不占名额；条数超过上限报整个清单的问题', () => {
    const s = saved({ mirrors: [] })
    const d = draftOfSettings(s)
    for (let i = 0; i < 9; i++) {
      const m = blankMirror()
      m.name = `m${i}`
      m.prefix = `https://m${i}.example.com/`
      d.mirrors.push(m)
    }
    assert.equal(settingsProblems(d, limit).list, '镜像最多 8 个，现在是 9 个')
    d.mirrors[8]!.removed = true
    assert.equal(settingsProblems(d, limit).list, undefined)
    const bad = blankMirror()
    bad.name = '-bad'
    bad.removed = true
    d.mirrors.push(bad)
    assert.equal(hasProblems(settingsProblems(d, limit)), false, '删掉的行里写错了也不碍事')
    assert.equal(settingsProblems(d, 0).list, undefined, '上限未知（0）时不检查条数')
  })
  it('Hub 地址写错：报在 hubUrl 上，补丁照算（由界面决定能不能保存）', () => {
    const s = saved()
    const d = draftOfSettings(s)
    d.hubUrl = 'ftp://hub.example.com'
    assert.match(settingsProblems(d, limit).hubUrl!, /https/)
    d.hubUrl = ''
    assert.equal(settingsProblems(d, limit).hubUrl, undefined)
  })
})

// ---------- 手动安装垫片的命令 ----------

describe('shimInstallCommand', () => {
  it('从这个 Hub 取脚本、把 Hub 地址交给脚本；下载失败不会把空脚本交给 sh', () => {
    const c = shimInstallCommand('https://hub.example.com/')
    assert.ok(c.includes(`U='https://hub.example.com/sdk/cursor/install.sh'`), c)
    assert.ok(c.includes(`RELAYMESH_SDK_INSTALL_BASE='https://hub.example.com' sh "$T"`), c)
    assert.ok(c.includes('curl -fsSL "$U" -o "$T"') && c.includes('wget -qO "$T" "$U"'))
    assert.ok(!c.includes('| sh'), '不能 curl | sh：下载失败时空脚本会当成功')
    assert.ok(!c.includes('--no-bridge'), '手动安装默认连桥一起装')
  })
  it('包在子shell 里：粘进交互式终端时脚本的 exit 关不掉终端', () => {
    const c = shimInstallCommand('https://hub.example.com')
    assert.ok(c.startsWith('( ') && c.endsWith(' )'), c)
    assert.ok(c.includes('exit $RC'))
  })
  it('带路径的地址、带引号的地址都被正确地加引号', () => {
    assert.ok(shimInstallCommand('https://hub.example.com/rm/').includes(`'https://hub.example.com/rm/sdk/cursor/install.sh'`))
    const quoted = shimInstallCommand("https://x.example.com/a'b")
    assert.ok(quoted.includes(`'https://x.example.com/a'\\''b/sdk/cursor/install.sh'`), quoted)
  })
  it('是合法的 shell 语法（sh -n 通过；没有 sh 的环境跳过）', t => {
    const probe = spawnSync('sh', ['-c', 'true'])
    if (probe.error) {
      t.skip('没有 sh')
      return
    }
    for (const hub of ['https://hub.example.com', 'http://127.0.0.1:18794/rm', "https://x.example.com/a'b"]) {
      const r = spawnSync('sh', ['-n', '-c', shimInstallCommand(hub)])
      assert.equal(r.status, 0, `${hub}：${r.stderr?.toString()}`)
    }
  })
})
