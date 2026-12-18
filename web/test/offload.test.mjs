import assert from 'node:assert/strict'
import { test } from 'node:test'
import { offloadLine } from '../src/offload.ts'

const pool = plan_type => ({ pool: { id: plan_type, display_name: plan_type, provider: 'x', plan_type, soft_limit_5h: 0, soft_limit_7d: 0 }, windows: {} })
const window = (local_share_pct, local_tokens = 0) => ({ local_tokens, local_generated: 0, paid_generated: 0, local_share_pct })

test('shows the local share of generated tokens for both windows', () => {
  const line = offloadLine({ '24h': window(30), '7d': window(36.6, 1_240_000) }, [pool('sub_5h_7d'), pool('local')])
  assert.equal(line, '30% of generated tokens handled locally (24h) · 37% (7d) · 1.2M tokens (7d)')
})

test('says so when nothing was generated in a window', () => {
  const line = offloadLine({ '24h': window(null), '7d': window(12, 500) }, [pool('local')])
  assert.equal(line, 'no tokens generated (24h) · 12% (7d) · 500 tokens (7d)')
})

test('is hidden without a local pool or without data', () => {
  assert.equal(offloadLine({ '24h': window(30), '7d': window(30) }, [pool('sub_5h_7d')]), null)
  assert.equal(offloadLine(undefined, [pool('local')]), null)
})
