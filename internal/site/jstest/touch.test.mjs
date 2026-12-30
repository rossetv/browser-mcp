import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createTouch } from '../static/touch.js'

function rig(scale = 1) {
  let now = 0, next = 1
  const timers = new Map(), sent = []
  const touch = createTouch({
    send: m => sent.push(m),
    toPage: p => ({ x: p.x / scale, y: p.y / scale }),
    scale: () => scale,
    now: () => now,
    later: (run, ms) => (timers.set(next, { run, at: now + ms }), next++),
    stop: id => timers.delete(id),
  })
  const pass = ms => {
    const end = now + ms
    for (;;) {
      const due = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0]
      if (!due) break
      timers.delete(due[0])
      now = due[1].at
      due[1].run()
    }
    now = end
  }
  const at = (x, y, id = 1) => ({ id, x, y })
  return { touch, sent, pass, at }
}
const total = (sent, key) => sent.filter(m => m.t === 'scroll').reduce((n, m) => n + m[key], 0)

test('a touch that barely moves is a tap where it began, as long as the finger was down', () => {
  const { touch, sent, pass, at } = rig(0.5)
  touch.down(at(100, 200))
  touch.move(at(103, 202))
  pass(70)
  touch.up(at(103, 202))
  assert.deepEqual(sent, [{ t: 'tap', x: 200, y: 400, ms: 70 }])
})

test('a finger scrolls both ways, in the page\'s own pixels, losing nothing', () => {
  const { touch, sent, pass, at } = rig(0.78)
  touch.down(at(200, 400))
  for (let i = 1; i <= 50; i++) {
    touch.move(at(200 - i, 400 - 2 * i))
    pass(20)
  }
  pass(200)
  touch.up(at(150, 300))
  pass(50)
  assert.ok(Math.abs(total(sent, 'dx') - 50 / 0.78) <= 1)
  assert.ok(Math.abs(total(sent, 'dy') - 100 / 0.78) <= 1)
  assert.ok(sent.every(m => m.t === 'scroll'))
})

test('a fling coasts on and then stops', () => {
  const { touch, sent, pass, at } = rig()
  touch.down(at(0, 400))
  for (let i = 1; i <= 5; i++) {
    pass(16)
    touch.move(at(0, 400 - 30 * i))
  }
  touch.up(at(0, 250))
  pass(5000)
  assert.ok(total(sent, 'dy') > 300)
  const count = sent.length
  pass(5000)
  assert.equal(sent.length, count)
})

test('a new touch stops the coasting', () => {
  const { touch, sent, pass, at } = rig()
  touch.down(at(0, 400))
  pass(16)
  touch.move(at(0, 300))
  touch.up(at(0, 300))
  pass(100)
  touch.down(at(0, 300, 2))
  const count = sent.length
  pass(100)
  assert.equal(sent.length, count)
})

test('a long press then a move is a drag', () => {
  const { touch, sent, pass, at } = rig()
  touch.down(at(20, 30))
  pass(600)
  touch.move(at(90, 30))
  touch.up(at(90, 30))
  assert.deepEqual(sent, [{ t: 'down', x: 20, y: 30 }, { t: 'move', x: 90, y: 30 }, { t: 'up', x: 90, y: 30, ms: 600 }])
})

test('a second finger lets go of a drag and does nothing of its own', () => {
  const { touch, sent, pass, at } = rig()
  touch.down(at(20, 30))
  pass(600)
  touch.down(at(200, 300, 2))
  touch.up(at(200, 300, 2))
  assert.deepEqual(sent.map(m => m.t), ['down', 'up'])
})
