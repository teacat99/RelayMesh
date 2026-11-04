import { describe, test } from 'node:test'
import assert from 'node:assert/strict'
import { archiveFilename, archiveProgressText, decodeBlobErrorBody } from './projectArchive'

describe('项目归档导出的前端口径（#270）', () => {
  test('下载文件名取自 Content-Disposition，不安全的一律退回默认名', () => {
    const fb = 'fallback.zip'
    assert.equal(archiveFilename('attachment; filename="relaymesh-archive-arch-20261026-120000.zip"', fb), 'relaymesh-archive-arch-20261026-120000.zip')
    assert.equal(archiveFilename('attachment; filename=plain.zip', fb), 'plain.zip')
    assert.equal(archiveFilename("attachment; filename*=UTF-8''%E5%BD%92%E6%A1%A3.zip", fb), '归档.zip')
    assert.equal(archiveFilename(undefined, fb), fb)
    assert.equal(archiveFilename('', fb), fb)
    assert.equal(archiveFilename('inline', fb), fb)
    for (const evil of ['../etc/passwd', 'a/b.zip', 'a\\b.zip', '..hidden.zip', '.hidden.zip']) {
      assert.equal(archiveFilename(`attachment; filename="${evil}"`, fb), fb, evil)
    }
  })

  test('进度文案：KB / MB，空值与非法值不报 NaN', () => {
    assert.equal(archiveProgressText(0), '0 KB')
    assert.equal(archiveProgressText(-5), '0 KB')
    assert.equal(archiveProgressText(Number.NaN), '0 KB')
    assert.equal(archiveProgressText(1), '1 KB')
    assert.equal(archiveProgressText(2048), '2 KB')
    assert.equal(archiveProgressText(1024 * 1024), '1.0 MB')
    assert.equal(archiveProgressText(5.5 * 1024 * 1024), '5.5 MB')
  })

  test('Blob 错误体还原成对象；不是 Blob 或解不出 JSON 也不抛', async () => {
    const decoded = (await decodeBlobErrorBody(new Blob([JSON.stringify({ error: '已有一个归档导出正在进行，请稍后再试' })]))) as { error: string }
    assert.equal(decoded.error, '已有一个归档导出正在进行，请稍后再试')
    assert.deepEqual(await decodeBlobErrorBody(new Blob(['not json'])), {})
    const plain = { error: 'x' }
    assert.equal(await decodeBlobErrorBody(plain), plain)
    assert.equal(await decodeBlobErrorBody(undefined), undefined)
  })
})
