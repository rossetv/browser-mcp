import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createLink } from '../static/link.js'

function rig() {
  const sockets = [], waiting = []
  class Socket {
    readyState = 0
    sent = []
    constructor() { sockets.push(this) }
    send(s) { this.sent.push(JSON.parse(s)) }
    close() { this.readyState = 3; this.onclose() }
    open() { this.readyState = 1; this.onopen() }
  }
  const got = { lost: 0 }
  const link = createLink({
    url: 'wss://harbourstays.example/ws', Socket, later: run => waiting.push(run),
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
