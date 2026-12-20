import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  forEachLimited, isProjectExpanded, liveProtected, mergeSessionList, mostRecentlyUpdated, parseExpanded,
  pruneExpanded, sortConversations, upsertConversation, withoutListed,
} from '../src/sidebarTree.ts'

const conv = (id, created_at, project_id = 'p1') => ({
  id, project_id, title: id, orchestrator_agent: 'claude', status: 'active', created_at, updated_at: created_at,
})

test('sorts by creation time, newest first, ignoring update order', () => {
  const older = { ...conv('a', '2026-01-01T10:00:00Z'), updated_at: '2026-03-01T00:00:00Z' }
  const newer = conv('b', '2026-02-01T10:00:00Z')
  assert.deepEqual(sortConversations([older, newer]).map(s => s.id), ['b', 'a'])
})

test('does not mutate its input and keeps ties stable', () => {
  const input = [conv('a', '2026-01-01T00:00:00Z'), conv('b', '2026-01-01T00:00:00Z')]
  assert.deepEqual(sortConversations(input).map(s => s.id), ['a', 'b'])
  assert.deepEqual(input.map(s => s.id), ['a', 'b'])
})

test('upsert puts a new conversation first and replaces an existing one', () => {
  const list = [conv('a', '2026-01-01T00:00:00Z')]
  const added = upsertConversation(list, conv('b', '2026-02-01T00:00:00Z'))
  assert.deepEqual(added.map(s => s.id), ['b', 'a'])
  const replaced = upsertConversation(added, { ...conv('a', '2026-01-01T00:00:00Z'), title: 'renamed' })
  assert.equal(replaced.length, 2)
  assert.equal(replaced[1].title, 'renamed')
})

test('only the active project is expanded unless chosen otherwise', () => {
  assert.equal(isProjectExpanded({}, 'p1', 'p1'), true)
  assert.equal(isProjectExpanded({}, 'p2', 'p1'), false)
  assert.equal(isProjectExpanded({ p1: false }, 'p1', 'p1'), false)
  assert.equal(isProjectExpanded({ p2: true }, 'p2', 'p1'), true)
})

const ids = list => list.map(s => s.id)

test('invalid or empty created_at sorts last and keeps input order between invalid entries', () => {
  const input = [conv('bad1', 'nonsense'), conv('old', '2020-01-01T00:00:00Z'), conv('empty', ''), conv('new', '2026-01-01T00:00:00Z')]
  assert.deepEqual(ids(sortConversations(input)), ['new', 'old', 'bad1', 'empty'])
})

test('upsert of a new conversation with an equal created_at puts it first', () => {
  const list = [conv('a', '2026-01-01T00:00:00Z')]
  assert.deepEqual(ids(upsertConversation(list, conv('b', '2026-01-01T00:00:00Z'))), ['b', 'a'])
})

test('upsert-replace keeps the position given by created_at', () => {
  const list = [conv('c', '2026-03-01T00:00:00Z'), conv('b', '2026-02-01T00:00:00Z'), conv('a', '2026-01-01T00:00:00Z')]
  const replaced = upsertConversation(list, { ...conv('b', '2026-02-01T00:00:00Z'), title: 'renamed', updated_at: '2026-06-01T00:00:00Z' })
  assert.deepEqual(ids(replaced), ['c', 'b', 'a'])
  assert.equal(replaced[1].title, 'renamed')
})

test('sorts across timezone offsets and sub-second precision', () => {
  const input = [
    conv('a', '2026-01-01T10:00:00+02:00'), // 08:00Z
    conv('b', '2026-01-01T09:00:00Z'),
    conv('c', '2026-01-01T08:00:00.500000000Z'),
    conv('d', '2026-01-01T08:00:00.100Z'),
  ]
  assert.deepEqual(ids(sortConversations(input)), ['b', 'c', 'd', 'a'])
})

test('without an active project nothing is expanded by default', () => {
  assert.equal(isProjectExpanded({}, 'p1', undefined), false)
  assert.equal(isProjectExpanded({ p1: true }, 'p1', undefined), true)
})

test('mostRecentlyUpdated picks the latest update, not the latest creation', () => {
  const resumed = { ...conv('old', '2026-01-01T00:00:00Z'), updated_at: '2026-05-01T00:00:00Z' }
  const fresh = conv('new', '2026-02-01T00:00:00Z')
  assert.equal(mostRecentlyUpdated([fresh, resumed]).id, 'old')
  assert.equal(mostRecentlyUpdated([]), undefined)
})

test('mostRecentlyUpdated keeps the earlier entry on ties and ignores invalid stamps', () => {
  const a = conv('a', '2026-01-01T00:00:00Z')
  const b = conv('b', '2026-01-01T00:00:00Z')
  assert.equal(mostRecentlyUpdated([a, b]).id, 'a')
  assert.equal(mostRecentlyUpdated([{ ...a, updated_at: '' }, b]).id, 'b')
})

test('mergeSessionList lets the server win and keeps only protected local-only conversations', () => {
  const local = [
    { ...conv('shared', '2026-01-01T00:00:00Z'), title: 'stale' },
    conv('mine', '2026-04-01T00:00:00Z'),
    conv('gone', '2026-03-01T00:00:00Z'),
  ]
  const server = [{ ...conv('shared', '2026-01-01T00:00:00Z'), title: 'fresh' }, conv('other', '2026-02-01T00:00:00Z')]
  const merged = mergeSessionList(local, server, new Set(['mine']))
  assert.deepEqual(ids(merged), ['mine', 'other', 'shared'])
  assert.equal(merged.find(s => s.id === 'shared').title, 'fresh')
})

test('protected ids expire and are released once a server list contains them', () => {
  const protectedAt = new Map([['old', 1000], ['recent', 9000], ['listed', 9500]])
  assert.deepEqual([...liveProtected(protectedAt, 10000, 5000).keys()], ['recent', 'listed'])
  assert.deepEqual([...withoutListed(protectedAt, [conv('listed', '2026-01-01T00:00:00Z')]).keys()], ['old', 'recent'])
})

test('parseExpanded accepts only a plain object of booleans', () => {
  assert.deepEqual(parseExpanded({ a: true, b: false }), { a: true, b: false })
  for (const bad of [null, undefined, [], 'x', 3, { a: 'yes' }, { a: true, b: 1 }]) {
    assert.deepEqual(parseExpanded(bad), {})
  }
})

test('pruneExpanded drops unknown projects but never while none are loaded', () => {
  const explicit = { a: true, gone: false }
  assert.equal(pruneExpanded(explicit, []), explicit)
  assert.equal(pruneExpanded(explicit, ['a', 'gone']), explicit)
  assert.deepEqual(pruneExpanded(explicit, ['a']), { a: true })
})

test('forEachLimited processes everything without exceeding the limit', async () => {
  let running = 0
  let peak = 0
  const done = []
  await forEachLimited([1, 2, 3, 4, 5, 6, 7], 3, async n => {
    running++
    peak = Math.max(peak, running)
    await new Promise(resolve => setTimeout(resolve, 2))
    done.push(n)
    running--
  })
  assert.equal(peak, 3)
  assert.deepEqual(done.sort(), [1, 2, 3, 4, 5, 6, 7])
  await forEachLimited([], 4, async () => assert.fail('no items'))
})

test('nests forks and side quests under their parent, newest first', async () => {
  const { nestForks } = await import('../src/sidebarTree.ts')
  const parent = conv('parent', '2026-01-01T00:00:00Z')
  const other = conv('other', '2026-01-03T00:00:00Z')
  const older = { ...conv('older-kid', '2026-01-02T00:00:00Z'), parent_session_id: 'parent' }
  const newer = { ...conv('newer-kid', '2026-01-04T00:00:00Z'), parent_session_id: 'parent' }
  const grandkid = { ...conv('grandkid', '2026-01-05T00:00:00Z'), parent_session_id: 'older-kid' }
  const orphan = { ...conv('orphan', '2026-01-06T00:00:00Z'), parent_session_id: 'gone' }
  const rows = nestForks(sortConversations([parent, other, older, newer, grandkid, orphan]))
  assert.deepEqual(rows.map(r => [r.session.id, r.depth]), [
    ['orphan', 0], ['other', 0], ['parent', 0], ['newer-kid', 1], ['older-kid', 1], ['grandkid', 2],
  ])
})

test('nestForks survives a parent cycle without dropping sessions', async () => {
  const { nestForks } = await import('../src/sidebarTree.ts')
  const a = { ...conv('a', '2026-01-01T00:00:00Z'), parent_session_id: 'b' }
  const b = { ...conv('b', '2026-01-02T00:00:00Z'), parent_session_id: 'a' }
  assert.deepEqual(nestForks([b, a]).map(r => r.session.id).sort(), ['a', 'b'])
})
