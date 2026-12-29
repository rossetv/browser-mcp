import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createLink } from '../static/link.js'

function rig(timers) {
  const sockets = [], waiting = []
  class Socket {
    readyState = 0
    sent = []
    constructor() { sockets.push(this) }
    send(s) { this.sent.push(JSON.parse(s)) }
    close() { this.readyState = 3; this.onclose?.() }
    open() { this.readyState = 1; this.onopen() }
  }
  const got = { lost: 0 }
  const link = createLink({
    url: 'wss://harbourstays.example/ws', Socket,
    // Only the reconnections wait here: the watch for silence is the other test's.
    ...timers ?? { later: (run, ms) => ms < 25_000 && waiting.push(run) },
    hello: () => ({ page: 'p1', w: 390, h: 655 }), receive: () => {}, lost: () => got.lost++,
  })
  return { link, sockets, waiting, got }
}

test('a lost connection comes back, says hello first as the same page, and replays nothing', () => {
  const { link, sockets, waiting, got } = rig()
  sockets[0].open()
  sockets[0].close()
  assert.equal(got.lost, 1)
  link.send({ t: 'text', s: 'typed while away' })
  waiting.pop()()
  link.send({ t: 'text', s: 'typed before it opened' })
  sockets[1].open()
  link.send({ t: 'give' })
  assert.deepEqual(sockets[1].sent, [{ t: 'hello', page: 'p1', w: 390, h: 655 }, { t: 'give' }])
})

test('a link that was ended does not come back', () => {
  const { link, sockets, waiting, got } = rig()
  sockets[0].open()
  link.end()
  assert.equal(waiting.length, 0)
  assert.equal(got.lost, 0)
})

test('a connection silent for 25 s is closed, said lost, and made again', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { sockets, got } = rig({ later: setTimeout, stop: clearTimeout })
  sockets[0].open()
  sockets[0].close = () => { sockets[0].readyState = 2 }
  t.mock.timers.tick(20_000)
  sockets[0].onmessage({ data: '{}' })
  t.mock.timers.tick(20_000)
  assert.equal(got.lost, 0)
  t.mock.timers.tick(5_000)
  assert.equal(got.lost, 1)
  assert.equal(sockets[0].readyState, 2)
  t.mock.timers.tick(500)
  assert.equal(sockets.length, 2)
})
