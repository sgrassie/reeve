import assert from 'node:assert/strict'
import { test } from 'node:test'
import { outputRow, formatBytes, outputDownloadUrl } from '../src/outputs.ts'

const o = (extra = {}) => ({ id: 'out_1', project_id: 'proj 1', path: 'reports/perf v2.md', size: 2048, content_type: 'text/markdown; charset=utf-8', sha256: 'x', created_at: '', updated_at: '2026-12-20T10:00:00Z', ...extra })

test('formats sizes', () => {
  assert.equal(formatBytes(512), '512 B')
  assert.equal(formatBytes(2048), '2.0 KB')
  assert.equal(formatBytes(3 * 1024 * 1024), '3.0 MB')
})

test('download links escape the project and path', () => {
  assert.equal(outputDownloadUrl('proj 1', 'reports/perf v2.md'), '/api/v1/projects/proj%201/outputs/file?path=reports%2Fperf%20v2.md')
})

test('names who wrote an output and splits its folder', () => {
  const row = outputRow(o({ agent_id: 'codex' }))
  assert.equal(row.by, 'codex')
  assert.equal(row.name, 'perf v2.md')
  assert.equal(row.folder, 'reports')
  assert.equal(row.size, '2.0 KB')
  assert.equal(row.href, outputDownloadUrl('proj 1', 'reports/perf v2.md'))
  assert.equal(outputRow(o()).by, 'You')
  assert.equal(outputRow(o({ path: 'top.txt' })).folder, '')
})
