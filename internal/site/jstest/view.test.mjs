import assert from 'node:assert/strict'
import { test } from 'node:test'
import { joined, view } from '../static/view.js'

const state = more => ({ holder: 'person', mine: true, popup: false, adds: [], address: { before: '', site: 'harbourstays.example', after: '', secure: true }, ...more })
const unseen = v => v.who.includes("Claude can't see")

test('"Claude can\'t see this" is said only while this page is confirmed in control', () => {
  assert.ok(unseen(view(state(), true)))
  for (const v of [
    view(null, false),
    view(state(), false),
    view(state({ mine: false }), true),
    view(state({ holder: 'claude' }), true),
    view(state({ holder: 'locked' }), true),
  ]) {
    assert.ok(!unseen(v))
    assert.ok(!v.control)
  }
})

test('the first-time line waits while a second page is open', () => {
  const both = view(state({ popup: true, adds: ['harbourstays.example'] }), true)
  assert.ok(both.second)
  assert.deepEqual(both.adds, [])
  assert.deepEqual(view(state({ adds: ['harbourstays.example'] }), true).adds, ['harbourstays.example'])
})

test('an unknown address is not replaced by the last one', () => {
  assert.equal(view(state({ address: null }), true).address, 'Checking the address')
})

test('two sites are joined with "and"', () => {
  assert.deepEqual(joined(['harbourstays.example', 'bayrooms.example']), ['harbourstays.example', ' and ', 'bayrooms.example'])
})
