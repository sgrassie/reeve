import assert from 'node:assert/strict'
import { test } from 'node:test'
import { prWatchView } from '../src/prWatch.ts'

const w = (extra = {}) => ({ id: 'prw_1', project_id: 'p', session_id: 's', owner: 'acme', repo: 'app', number: 12, url: 'https://github.com/acme/app/pull/12', active: true, ready: false, created_at: '', updated_at: '', ...extra })

test('names the pull request and its state', () => {
  assert.deepEqual(prWatchView(w()), { name: 'acme/app#12', state: 'watching', label: 'Watching checks and reviews', href: 'https://github.com/acme/app/pull/12' })
  assert.equal(prWatchView(w({ ready: true })).state, 'ready')
  assert.equal(prWatchView(w({ active: false })).state, 'stopped')
  const err = prWatchView(w({ last_error: 'gh: not signed in' }))
  assert.equal(err.state, 'error')
  assert.match(err.label, /not signed in/)
})

test('only links to github.com', () => {
  assert.equal(prWatchView(w({ url: 'javascript:alert(1)' })).href, undefined)
})
