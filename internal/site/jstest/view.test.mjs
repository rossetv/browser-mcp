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

test('the first-time line shows whenever the gate names a site, with a second page open too', () => {
  const both = view(state({ popup: true, adds: ['harbourstays.example'] }), true)
  assert.ok(both.second)
  assert.deepEqual(both.adds, ['harbourstays.example'])
  assert.deepEqual(view(state({ mine: false, adds: ['harbourstays.example'] }), true).adds, [])
})

test('an unknown address is not replaced by the last one', () => {
  assert.equal(view(state({ address: null }), true).address, 'Checking the address')
})

test('two sites are joined with "and"', () => {
  assert.deepEqual(joined(['harbourstays.example', 'bayrooms.example']), ['harbourstays.example', ' and ', 'bayrooms.example'])
})

test('a lost connection is told before a lock, and a lock before Chrome starting', () => {
  const all = state({ holder: 'locked', mine: false, chrome: 'down' })
  assert.ok(view(all, false).lost)
  assert.equal(view(all, true).screen, 'locked')
  assert.equal(view(state({ chrome: 'down' }), true).screen, 'starting')
  assert.equal(view(state({ chrome: 'asleep' }), true).screen, 'starting')
})

test('nothing is said to be open only over an empty tab while Claude has control', () => {
  const claudes = { holder: 'claude', mine: false }
  for (const site of ['chrome:', 'about:blank']) {
    const address = { before: '', site, after: '', secure: false }
    assert.equal(view(state({ ...claudes, address }), true).screen, 'nothing')
    assert.equal(view(state({ address }), true).screen, 'live')
    assert.equal(view(state({ ...claudes, address }), true, 'take').address, 'No page open')
  }
  // As when Chrome has just started again: which page is in front is not known yet.
  const unknown = view(state({ ...claudes, address: null }), true)
  assert.equal(unknown.screen, 'live')
  assert.equal(unknown.address, 'Checking the address')
})

test('control that could not be taken can be taken again over an empty tab too', () => {
  const address = { before: '', site: 'chrome:', after: '', secure: false }
  const v = view(state({ holder: 'claude', mine: false, failed: true, address }), true)
  // The other screen has no button for it.
  assert.equal(v.screen, 'live')
  assert.ok(v.who.includes('Try again') && !v.give && !v.off)
  assert.equal(v.address, 'No page open')
})

test('in control of an empty tab an address can be typed, and nowhere else in control', () => {
  for (const site of ['chrome:', 'about:blank']) {
    const empty = { address: { before: '', site, after: '', secure: false } }
    const v = view(state(empty), true)
    assert.ok(v.entry && v.give && v.control)
    assert.equal(v.address, 'No page open')
    // A pop-up has no address at first.
    assert.ok(!view(state({ ...empty, popup: true }), true).entry)
    assert.ok(!view(state({ ...empty, mine: false }), true).entry)
  }
  assert.ok(!view(state(), true).entry)
  assert.ok(!view(state({ address: null }), true).entry)
  assert.ok(!view(state({ address: { before: '', site: '[::1]', after: ':8080', secure: false } }), true).entry)
})

test('a page whose control another has taken offers to take it, with no strip', () => {
  const v = view(state({ mine: false }), true)
  assert.ok(!v.give && !v.off && !v.entry)
})

test('a hand-back or unlock that did not work is said where the person still is', () => {
  const theirs = view(state({ failed: true }), true)
  assert.ok(theirs.who.includes('still have control') && theirs.bad && theirs.give && theirs.control)
  assert.ok(view(state({ holder: 'locked', mine: false, failed: true }), true).who.includes('still locked'))
  assert.equal(view(state({ holder: 'locked', mine: false }), true).who, '')
})

test('a page that did not load is called that, not by Chrome\'s own address for it, with no padlock', () => {
  const failed = { address: { before: '', site: 'chrome-error:', after: '', secure: false } }
  for (const more of [{ holder: 'claude', mine: false }, {}]) {
    assert.equal(view(state({ ...failed, ...more }), true).address, 'Page did not load')
  }
})

test('Back is there only in control, and on only where there is a page before', () => {
  const on = v => [v.prev, v.canBack]
  assert.deepEqual(on(view(state({ back: true }), true)), [true, true])
  assert.deepEqual(on(view(state({ back: true, popup: true }), true)), [true, true])
  assert.deepEqual(on(view(state({ back: true, failed: true }), true)), [true, true])
  assert.deepEqual(on(view(state(), true)), [true, false])
  for (const v of [
    view(null, false),
    view(state({ back: true }), false),
    view(state({ back: true, mine: false }), true),
    view(state({ back: true, holder: 'claude', mine: false }), true),
    view(state({ back: true, holder: 'locked', mine: false }), true),
    view(state({ back: true, chrome: 'starting' }), true),
  ]) assert.deepEqual(on(v), [false, false])
})
