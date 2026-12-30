import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createLink } from '../static/link.js'

function rig(timers) {
  const sockets = [], waiting = []
  let clock = 0
  class Socket {
    readyState = 0
    sent = []
    constructor() { sockets.push(this) }
    send(s) { this.sent.push(JSON.parse(s)) }
    close() { this.readyState = 3; this.onclose?.() }
    open() { this.readyState = 1; this.onopen() }
  }
  const got = { lost: 0, unsure: null }
  const link = createLink({
    url: 'wss://harbourstays.example/ws', Socket,
    // Only the reconnections wait here: the watch for silence is the other test's.
    ...timers ?? { later: (run, ms) => ms < 25_000 && waiting.push(run) },
    hello: () => ({ page: 'p1', w: 390, h: 655 }), receive: () => {}, lost: unsure => { got.lost++; got.unsure = unsure },
    now: () => clock,
  })
  const pass = ms => { clock += ms; timers.tick(ms) }
  // Answers the last thing sent, as the gate does once it has read it.
  const ack = () => sockets.at(-1).onmessage({ data: JSON.stringify({ t: 'ack', n: sockets.at(-1).sent.at(-1).n }) })
  return { link, sockets, waiting, got, pass, ack }
}

const plain = sent => sent.map(({ n, ...message }) => message)

// An open connection whose hello took `trip` to be answered.
function answered(t, trip) {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const r = rig({ later: setTimeout, stop: clearTimeout, tick: ms => t.mock.timers.tick(ms) })
  r.sockets[0].open()
  r.pass(trip)
  r.ack()
  return r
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
  assert.deepEqual(plain(sockets[1].sent), [{ t: 'hello', page: 'p1', w: 390, h: 655 }, { t: 'give' }])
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

test('what is sent and not answered is told as lost, and never sent again', t => {
  const { link, sockets, got, pass, ack } = answered(t, 100)
  link.send({ t: 'text', s: 'one' })
  pass(100)
  ack()
  link.send({ t: 'text', s: 'secret' })
  pass(3900)
  assert.equal(got.lost, 0)
  pass(200)
  assert.equal(got.lost, 1)
  assert.deepEqual(got.unsure, ['text'])
  pass(500)
  sockets[1].open()
  assert.deepEqual(plain(sockets[1].sent), [{ t: 'hello', page: 'p1', w: 390, h: 655 }])
})

test('a line that is slow but answers is never taken for lost, from its first message on', t => {
  const { link, got, pass, ack } = answered(t, 6000)
  for (let i = 0; i < 5; i++) {
    link.send({ t: 'text', s: 'a' })
    pass(9000)
    ack()
  }
  assert.equal(got.lost, 0)
})

test('a slow hello is not itself taken for lost', t => {
  const { got } = answered(t, 20_000)
  assert.equal(got.lost, 0)
})

test('a long text is given the time a slow line needs to carry it', t => {
  const { link, got, pass } = answered(t, 100)
  link.send({ t: 'text', s: 'a'.repeat(80_000) })
  pass(9000)
  assert.equal(got.lost, 0)
})

test('other news from the gate does not stand for the answer', t => {
  const { link, sockets, got, pass } = answered(t, 100)
  link.send({ t: 'key', k: 'Enter' })
  pass(3000)
  sockets[0].onmessage({ data: '{"t":"state"}' })
  pass(1100)
  assert.equal(got.lost, 1)
})

test('a link let go while it waits to come back makes no connection until it is resumed', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { link, sockets, got } = rig({ later: setTimeout, stop: clearTimeout })
  sockets[0].open()
  sockets[0].close()
  link.pause()
  t.mock.timers.tick(60_000)
  assert.equal(sockets.length, 1)
  link.resume()
  link.resume()
  assert.equal(sockets.length, 2)
  sockets[1].open()
  assert.equal(got.lost, 1)
  link.end()
  link.pause()
  link.resume()
  assert.equal(sockets.length, 2)
})
