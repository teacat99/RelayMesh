import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import {
  SLIDE_CONFIRM_THRESHOLD,
  clampSlideOffset,
  slideKeyAction,
  slideMaxOffset,
  slideProgress,
  slideReached,
} from './slideConfirm'

describe('滑动确认（#275）：位移 → 进度 → 是否算确认', () => {
  it('最远处 = 轨道宽 − 滑块宽 − 两侧内边距；量不出来为 0', () => {
    assert.equal(slideMaxOffset(300, 40, 2), 256)
    assert.equal(slideMaxOffset(300, 40), 260)
    assert.equal(slideMaxOffset(40, 40, 2), 0, '滑块与轨道一样宽，没有可滑的距离')
    assert.equal(slideMaxOffset(30, 40), 0, '滑块比轨道宽')
    assert.equal(slideMaxOffset(Number.NaN, 40), 0)
    assert.equal(slideMaxOffset(300, Number.NaN), 300, '滑块宽度量不出来按 0：最远处就是整条轨道，位移仍要真的滑过去才算')
    assert.equal(slideMaxOffset(300, 40, -5), 260, '负的内边距当 0')
  })

  it('位移只能向右，并夹在 [0, 最远处]', () => {
    assert.equal(clampSlideOffset(-30, 200), 0)
    assert.equal(clampSlideOffset(0, 200), 0)
    assert.equal(clampSlideOffset(80, 200), 80)
    assert.equal(clampSlideOffset(200, 200), 200)
    assert.equal(clampSlideOffset(999, 200), 200)
    assert.equal(clampSlideOffset(Number.NaN, 200), 0)
    assert.equal(clampSlideOffset(Number.POSITIVE_INFINITY, 200), 0, '无穷大不是有效位移')
    assert.equal(clampSlideOffset(50, 0), 0, '最远处是 0 时哪儿也去不了')
    assert.equal(clampSlideOffset(50, -10), 0)
  })

  it('进度在 0～1 之间；最远处 ≤ 0 为 0', () => {
    assert.equal(slideProgress(0, 200), 0)
    assert.equal(slideProgress(100, 200), 0.5)
    assert.equal(slideProgress(200, 200), 1)
    assert.equal(slideProgress(400, 200), 1)
    assert.equal(slideProgress(-20, 200), 0)
    assert.equal(slideProgress(50, 0), 0)
    assert.equal(slideProgress(Number.NaN, 200), 0)
  })

  it('进度 ≥ 90% 才算确认（刚好 90% 算，差一点不算）', () => {
    assert.equal(SLIDE_CONFIRM_THRESHOLD, 0.9)
    assert.equal(slideReached(180, 200), true, '刚好 90%')
    assert.equal(slideReached(179, 200), false, '89.5%')
    assert.equal(slideReached(200, 200), true)
    assert.equal(slideReached(260, 200), true, '位移超出也只是到头')
    assert.equal(slideReached(100, 200, 0.5), true, '阈值可调')
    assert.equal(slideReached(99, 200, 0.5), false)
  })

  it('一次点按（位移 0）、轻微抖动、向左拖都不会确认', () => {
    assert.equal(slideReached(0, 200), false)
    assert.equal(slideReached(3, 200), false)
    assert.equal(slideReached(-150, 200), false)
  })

  it('还没量出轨道宽度（最远处 ≤ 0）永远不算确认——宁可不确认也不误确认', () => {
    assert.equal(slideReached(0, 0), false, '0/0 不能被当成 100%')
    assert.equal(slideReached(50, 0), false)
    assert.equal(slideReached(50, -1), false)
    assert.equal(slideReached(50, Number.NaN), false)
  })

  it('键盘：Enter / 空格 / 向右直接确认，Esc / 向左 / Home 放回起点，其它键不拦截', () => {
    for (const k of ['Enter', ' ', 'Spacebar', 'ArrowRight']) assert.equal(slideKeyAction(k), 'confirm', k)
    for (const k of ['Escape', 'ArrowLeft', 'Home']) assert.equal(slideKeyAction(k), 'reset', k)
    for (const k of ['Tab', 'Shift', 'a', 'ArrowUp', 'ArrowDown', 'End', '']) assert.equal(slideKeyAction(k), null, `${k || '空'} 不应被拦截（Tab 要能移走焦点）`)
  })
})
