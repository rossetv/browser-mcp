import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import { test } from 'node:test'

// The vendored viewer needs a real browser: a stand-in that does what app.js sees of it.
const viewerStub = `export default class {
  constructor(target) {
    this.on = {}
    this.screen = document.createElement('div')
    this.canvas = document.createElement('canvas')
    this.screen.append(this.canvas)
    target.append(this.screen)
    globalThis.viewers.push(this)
  }
  addEventListener(type, run) { this.on[type] = run }
  disconnect() { this.disconnected = true; this.screen.remove() }
  draw(mark) { this.canvas.width = 1000; this.canvas.height = 1800; this.canvas.marks = [mark] }
  drop() { this.screen.remove(); this.on.disconnect?.() }
}`
registerHooks({
  resolve: (specifier, context, next) => specifier.endsWith('/novnc/core/rfb.js')
    ? { url: `data:text/javascript,${encodeURIComponent(viewerStub)}`, shortCircuit: true }
    : next(specifier, context),
})

class El {
  children = []
  parent = null
  style = {}
  attributes = {}
  on = {}
  value = ''
  textContent = ''
  hidden = false
  disabled = false
  marks = []
  width = 0
  height = 0
  scrollWidth = 0
  clientWidth = 0
  clientHeight = 0
  #classes = new Set()
  classList = {
    add: c => this.#classes.add(c),
    remove: c => this.#classes.delete(c),
    contains: c => this.#classes.has(c),
    toggle: (c, on) => on ? this.#classes.add(c) : this.#classes.delete(c),
  }
  constructor(tag) { this.tagName = tag.toUpperCase() }
  setAttribute(name, value) { this.attributes[name] = value }
  toggleAttribute() {}
  addEventListener(type, run) { (this.on[type] ??= []).push(run) }
  fire(type, event = {}) {
    for (const run of this.on[type] ?? []) run({ target: this, button: 0, preventDefault() {}, ...event })
  }
  append(...nodes) {
    for (const node of nodes) {
      if (node instanceof El) { node.remove(); node.parent = this }
      this.children.push(node)
    }
  }
  prepend(node) {
    node.remove()
    node.parent = this
    this.children.unshift(node)
  }
  remove() {
    if (this.parent) this.parent.children = this.parent.children.filter(n => n !== this)
    this.parent = null
  }
  replaceChildren(...nodes) {
    for (const child of [...this.children]) if (child instanceof El) child.remove()
    this.children = []
    this.append(...nodes)
  }
  get lastElementChild() { return this.children.at(-1) ?? null }
  get offsetHeight() { return this.tagName === 'CANVAS' ? (this.width ? 655 : 0) : this.children[0]?.offsetHeight ?? 0 }
  all(tag) { return this.children.flatMap(c => c instanceof El ? [...(c.tagName === tag ? [c] : []), ...c.all(tag)] : []) }
  querySelector(tag) { return this.all(tag.toUpperCase())[0] ?? null }
  getContext() { return { drawImage: from => this.marks.push(...from.marks) } }
  getBoundingClientRect() { return { left: 0, top: 0 } }
  setPointerCapture() {}
  focus() { document.activeElement = this }
  blur() { if (document.activeElement === this) document.activeElement = null }
}

let clock = 0, instance = 0

// A fresh copy of the page, in control, with its sockets and timers in our hands.
async function open(t) {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  clock = 10_000
  const ids = {}, sockets = [], resized = []
  const el = id => ids[id] ??= new El('div')
  Object.assign(el('stream'), { clientWidth: 390, clientHeight: 655 })
  el('stream').append(el('picture'))
  globalThis.viewers = []
  Object.assign(globalThis, {
    document: { getElementById: el, createElement: tag => new El(tag), activeElement: null },
    window: {},
    location: { protocol: 'https:', host: 'harbourstays.example', search: '' },
    performance: { now: () => clock },
    MutationObserver: class { observe() {} },
    ResizeObserver: class { constructor(run) { resized.push(run) } observe() {} },
    WebSocket: class {
      readyState = 0
      sent = []
      constructor() { sockets.push(this) }
      send(s) { this.sent.push(JSON.parse(s)) }
      close() { this.readyState = 3 }
    },
  })
  await import(`../static/app.js?${++instance}`)

  const pass = ms => { clock += ms; t.mock.timers.tick(ms) }
  const socket = () => sockets.at(-1)
  const connect = () => { socket().readyState = 1; socket().onopen() }
  const state = more => socket().onmessage({
    data: JSON.stringify({
      t: 'state', holder: 'person', mine: true, popup: false, adds: [], bars: 0, screen: { w: 500, h: 900 }, focused: null,
      address: { before: '', site: 'harbourstays.example', after: '', secure: true }, ...more,
    }),
  })
  const input = () => el('stream').children.find(c => c.className === 'typing')
  const type = value => { input().value = value; input().fire('input') }
  const add = value => type(input().value + value)
  const key = (k, more) => input().fire('keydown', { key: k, ...more })
  const sent = () => sockets.flatMap(s => s.sent).filter(m => m.t !== 'hello')
  const resize = height => { el('stream').clientHeight = height; resized.forEach(run => run()) }
  const press = (x, y, ms) => {
    const at = { pointerId: 1, clientX: x, clientY: y }
    el('stream').fire('pointerdown', at)
    pass(ms)
    el('stream').fire('pointerup', at)
  }
  connect()
  return { el, sockets, socket, connect, state, input, type, add, key, sent, resize, press, pass }
}

const field = (more = {}) => ({ kind: 'text', code: false, x: 40, y: 200, w: 200, h: 40, ...more })
const focused = app => document.activeElement === app.input()

test('a press held elsewhere forgets what was typed, as a tap does', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.type('helo')
  app.press(100, 500, 800)
  assert.equal(app.input().value, '')
})

test('a tap on a field inside a frame focuses ours within the tap', async t => {
  const app = await open(t)
  app.state({ focused: { kind: 'text', code: false } })
  app.input().blur()
  clock += 5000
  app.press(100, 100, 50)
  assert.ok(focused(app))
})

test('when the site moves to another field of the same kind, the old text is forgotten', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.type('one')
  app.state({ focused: field({ y: 300 }) })
  assert.equal(app.input().value, '')
})

test('code boxes that move on by themselves get each digit, and a pasted code whole', async t => {
  const app = await open(t)
  const box = i => ({ focused: field({ code: true, x: 40 + 60 * i, w: 50 }) })
  app.state(box(0))
  app.add('1')
  app.state(box(1))
  app.add('2')
  app.state(box(2))
  app.add('3456')
  app.state(box(5))
  assert.deepEqual(app.sent(), [{ t: 'text', s: '1' }, { t: 'text', s: '2' }, { t: 'text', s: '3456' }])
  assert.ok(focused(app))
})

test('a field that grows as it is typed in keeps its text, downward or upward', async t => {
  const app = await open(t)
  app.state({ focused: field({ kind: 'lines' }) })
  app.type('one')
  app.state({ focused: field({ kind: 'lines', h: 60 }) })
  app.state({ focused: field({ kind: 'lines', y: 180, h: 80 }) })
  assert.equal(app.input().value, 'one')
})

for (const key of ['Enter', 'Tab']) {
  test(`a field reached with ${key} is brought above the keyboard`, async t => {
    const app = await open(t)
    app.state({ focused: field() })
    globalThis.viewers[0].draw('page')
    app.resize(300)
    const before = app.el('picture').style.transform
    clock += 5000
    app.key(key)
    app.state({ focused: field({ y: 700 }) })
    assert.notEqual(app.el('picture').style.transform, before)
  })
}

test('a field that only moved, as in a scroll, leaves the picture where it is', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  globalThis.viewers[0].draw('page')
  app.resize(300)
  const before = app.el('picture').style.transform
  clock += 5000
  app.state({ focused: field({ y: 700 }) })
  assert.equal(app.el('picture').style.transform, before)
})

test('a field of another kind gets a fresh one of ours, focused, the old one emptied first', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  const old = app.input()
  app.type('one')
  app.state({ focused: field({ kind: 'password', y: 300 }) })
  assert.notEqual(app.input(), old)
  assert.ok(focused(app))
  assert.equal(old.parent, null)
  assert.equal(old.value, '')
})

test('the Enter that confirms an input method candidate is not sent on', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.key('Enter', { isComposing: false, keyCode: 229 })
  assert.deepEqual(app.sent(), [])
})

test('what is typed once the connection is lost is never sent', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.pass(25_000)
  assert.equal(app.socket().readyState, 3)
  app.type('secret')
  app.pass(500)
  app.connect()
  app.state({ focused: field() })
  assert.deepEqual(app.sent(), [])
  assert.equal(app.input().value, '')
})

test('a connection lost in silence takes a new picture too', async t => {
  const app = await open(t)
  app.state()
  app.pass(25_000)
  assert.ok(globalThis.viewers[0].disconnected)
  app.pass(500)
  app.connect()
  app.state()
  assert.equal(globalThis.viewers.length, 2)
})

test('"Close it" can be pressed again when the next second page has the same address', async t => {
  const app = await open(t)
  app.state({ popup: true })
  app.el('close').fire('click')
  assert.ok(app.el('close').disabled)
  app.state({ popup: true })
  app.pass(3000)
  assert.ok(!app.el('close').disabled)
})

const onShow = app => app.el('picture').all('CANVAS').flatMap(c => c.marks)

test('the last picture stays while the next one is fetched, however often that fails', async t => {
  const app = await open(t)
  app.state()
  globalThis.viewers[0].draw('page')
  globalThis.viewers[0].drop()
  assert.ok(onShow(app).includes('page'))
  app.pass(1000)
  assert.ok(onShow(app).includes('page'))
  globalThis.viewers[1].drop()
  app.pass(1000)
  assert.equal(globalThis.viewers.length, 3)
  assert.ok(onShow(app).includes('page'))
})

test('a locked browser leaves no picture behind', async t => {
  const app = await open(t)
  app.state()
  globalThis.viewers[0].draw('page')
  globalThis.viewers[0].drop()
  app.state({ holder: 'locked', mine: false })
  assert.deepEqual(onShow(app), [])
  app.pass(1000)
  app.state()
  assert.ok(!onShow(app).includes('page'))
})
