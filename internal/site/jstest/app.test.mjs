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
  focus() { document.activeElement = this; this.fire("focus") }
  blur() { if (document.activeElement === this) { document.activeElement = null; this.fire("blur") } }
}

let clock = 0, instance = 0

// A fresh copy of the page, in control, with its sockets and timers in our hands.
async function open(t, search = '') {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  clock = 10_000
  const ids = {}, sockets = [], resized = [], seen = []
  const el = id => ids[id] ??= new El('div')
  Object.assign(el('stream'), { clientWidth: 390, clientHeight: 655 })
  el('app').clientHeight = 713
  el('stream').append(el('picture'))
  globalThis.viewers = []
  const root = { clientHeight: 655 }
  Object.assign(globalThis, {
    document: { getElementById: el, createElement: tag => new El(tag), activeElement: null, documentElement: root, hidden: false, addEventListener: (type, run) => { seen.push(run) },
      removeEventListener: (type, run) => { seen.splice(seen.indexOf(run), 1) } },
    window: {},
    location: { protocol: 'https:', host: 'harbourstays.example', pathname: '/', search },
    history: { replaceState: (_, __, url) => { location.search = url.slice(1) } },
    performance: { now: () => clock },
    MutationObserver: class { observe() {} },
    ResizeObserver: class { constructor(run) { resized.push(run) } observe() {} },
    WebSocket: class {
      readyState = 0
      sent = []
      constructor() { sockets.push(this) }
      send(s) {
        const m = JSON.parse(s)
        this.sent.push(m)
        if (!this.mute) this.onmessage({ data: JSON.stringify({ t: 'ack', n: m.n }) })
      }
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
  const lift = code => input().fire('keyup', { code })
  const sent = () => sockets.flatMap(s => s.sent).filter(m => m.t !== 'hello').map(({ n, ...m }) => m)
  const hide = hidden => { document.hidden = hidden; seen.forEach(run => run()) }
  const resize = height => { el('stream').clientHeight = height; resized.forEach(run => run()) }
  // The window turned or reshaped: `above` is what stands over the picture.
  const turn = (width, height, above = 0) => {
    el('stream').clientWidth = width
    el('stream').getBoundingClientRect = () => ({ left: 0, top: above })
    root.clientHeight = height
    resize(height - above)
    pass(500)
  }
  const press = (x, y, ms) => {
    const at = { pointerId: 1, clientX: x, clientY: y }
    el('stream').fire('pointerdown', at)
    pass(ms)
    el('stream').fire('pointerup', at)
  }
  const scroll = (from, to) => {
    const at = y => ({ pointerId: 1, clientX: 100, clientY: y })
    el('stream').fire('pointerdown', at(from))
    el('stream').fire('pointermove', at(to))
    pass(200)
    el('stream').fire('pointerup', at(to))
  }
  connect()
  const submit = () => el('entry').fire('submit')
  return { el, sockets, socket, connect, submit, state, input, type, add, key, lift, sent, resize, turn, press, scroll, pass, hide }
}

const field = (more = {}) => ({ kind: 'text', code: false, id: 1, x: 40, y: 200, w: 200, h: 40, ...more })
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
  app.state({ focused: field({ id: 2 }) })
  assert.equal(app.input().value, '', 'at the same place')
  app.state({ focused: { kind: 'text', code: false, id: 3 } })
  app.type('two')
  app.state({ focused: { kind: 'text', code: false, id: 4 } })
  assert.equal(app.input().value, '', 'inside a frame')
})

test('a field that the site moves about keeps its text, so that a correction still fits', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.type('helo')
  app.state({ focused: field({ x: 60, y: 300 }) })
  assert.equal(app.input().value, 'helo')
})

test('code boxes that move on by themselves get each digit, and a pasted code whole', async t => {
  const app = await open(t)
  const box = i => ({ focused: field({ code: true, id: i, x: 40 + 60 * i, w: 50 }) })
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

// A field above a keyboard that is open, and where the picture then stands.
async function typingIn(t) {
  const app = await open(t)
  app.state({ focused: field() })
  globalThis.viewers[0].draw('page')
  app.resize(300)
  return { app, at: () => app.el('picture').style.transform }
}

for (const key of ['Enter', 'Tab']) {
  test(`a field reached with ${key} is brought above the keyboard, however slow the site`, async t => {
    const { app, at } = await typingIn(t)
    const before = at()
    app.key(key)
    app.pass(5000)
    app.state({ focused: field({ y: 700 }) })
    assert.notEqual(at(), before)
  })
}

test('a field the site moves on to by itself is brought above the keyboard', async t => {
  const { app, at } = await typingIn(t)
  const before = at()
  app.type('1')
  app.state({ focused: field({ y: 700 }) })
  assert.notEqual(at(), before)
})

test('the person\'s own scroll leaves the picture where it is, until they type again', async t => {
  const { app, at } = await typingIn(t)
  const before = at()
  app.scroll(200, 100)
  app.state({ focused: field({ y: 700 }) })
  assert.equal(at(), before)
  app.type('a')
  app.state({ focused: field({ y: 710 }) })
  assert.notEqual(at(), before)
})

test('a new field is brought above the keyboard after a scroll too', async t => {
  const { app, at } = await typingIn(t)
  const before = at()
  app.scroll(200, 100)
  app.state({ focused: field({ kind: 'password', y: 700 }) })
  assert.notEqual(at(), before)
})

test('a keyboard put away stays away when the site moves the field, until a press', async t => {
  const { app } = await typingIn(t)
  app.type('a')
  app.input().blur()
  app.state({ focused: field({ y: 300 }) })
  assert.ok(!focused(app))
  app.press(100, 600, 50)
  app.state({ focused: field({ id: 2, y: 700 }) })
  assert.ok(focused(app))
})

test('a field of another kind gets a fresh one of ours, focused, and drops the old one', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  const old = app.input()
  app.type('one')
  app.state({ focused: field({ kind: 'password', y: 300 }) })
  assert.notEqual(app.input(), old)
  assert.ok(focused(app))
  assert.equal(old.parent, null)
})

test('the Enter that confirms an input method candidate is not sent on', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.key('Enter', { isComposing: false, keyCode: 229 })
  assert.deepEqual(app.sent(), [])
})

test('an Enter the phone reports only as a line break is sent as the key, once', async t => {
  const app = await open(t)
  app.state({ focused: field({ kind: 'lines' }) })
  app.type('hi')
  let stopped = false
  app.key('Unidentified', { keyCode: 229 })
  app.input().fire('beforeinput', { inputType: 'insertLineBreak', preventDefault() { stopped = true } })
  assert.deepEqual(app.sent(), [{ t: 'text', s: 'hi' }, { t: 'key', k: 'Enter', press: 1 }])
  assert.ok(stopped)
  assert.equal(app.input().value, '')
})

test('each letter tells at once that it is typed, and then how long its key was down', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.key('a', { code: 'KeyA' })
  app.add('a')
  app.pass(60)
  app.key('b', { code: 'KeyB' })
  app.add('b')
  app.pass(30)
  app.lift('KeyA')
  app.pass(20)
  app.lift('KeyB')
  // A phone's keys have no name.
  app.key('Unidentified', { code: '', keyCode: 229 })
  app.add('c')
  app.pass(4)
  app.lift('')
  assert.deepEqual(app.sent(), [
    { t: 'text', s: 'a', press: 1 }, { t: 'text', s: 'b', press: 2 },
    { t: 'lift', press: 1, ms: 90 }, { t: 'lift', press: 2, ms: 50 },
    { t: 'text', s: 'c', press: 3 }, { t: 'lift', press: 3, ms: 4 },
  ])
})

test('the end of a key is told after the site moved on to another field', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.key('Tab', { code: 'Tab' })
  app.state({ focused: field({ kind: 'password', id: 2 }) })
  app.pass(80)
  app.lift('Tab')
  assert.deepEqual(app.sent(), [{ t: 'key', k: 'Tab', press: 1 }, { t: 'lift', press: 1, ms: 80 }])
})

test('what no single key typed is sent with no key', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.add('o')
  app.key('Unidentified', { code: '', keyCode: 229 })
  app.type('of course')
  app.type('on')
  app.lift('')
  app.add('e')
  assert.ok(app.sent().every(m => m.t !== 'lift' && !m.press))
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

for (const [what, act, told] of [
  ['typed', app => app.type('secret'), true],
  ['pressed', app => app.press(100, 500, 50), true],
  ['scrolled', app => app.scroll(200, 100), false],
  ['gone back from', app => app.el('prev').fire('click'), true],
]) {
  test(`what was ${what} last and not answered is ${told ? '' : 'not '}told, until the person has read it`, async t => {
    const app = await open(t)
    app.state({ focused: field() })
    app.socket().mute = true
    act(app)
    app.pass(4500)
    assert.equal(!app.el('unsure').hidden, told)
    app.pass(500)
    app.connect()
    app.state({ focused: field() })
    assert.equal(!app.el('unsure').hidden, told)
    app.type('a')
    assert.equal(!app.el('unsure').hidden, told)
    app.el('seen').fire('click')
    assert.ok(app.el('unsure').hidden)
  })
}

test('what may not have arrived is no longer said once another page had control', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.socket().mute = true
  app.type('secret')
  app.pass(4500)
  app.pass(500)
  app.connect()
  app.state({ mine: false })
  app.state()
  assert.ok(app.el('unsure').hidden)
})

test('a connection lost with everything answered says nothing of what was typed', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.type('hello')
  app.pass(25_000)
  assert.ok(!app.el('reload').hidden && app.el('unsure').hidden)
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

test('Back is sent once for a double press, forgets what was typed, and is soon on again', async t => {
  const app = await open(t)
  app.state({ back: true, focused: field() })
  app.type('helo')
  app.el('prev').fire('click')
  assert.equal(app.input().value, '')
  app.state({ back: true, focused: field() })
  assert.ok(app.el('prev').disabled)
  app.pass(1000)
  assert.ok(!app.el('prev').disabled)
  assert.deepEqual(app.sent().filter(m => m.t === 'back'), [{ t: 'back' }])
})

test('Back stays off where there is nothing before, also after a press, and once control is given back', async t => {
  const app = await open(t)
  app.state({ back: true })
  app.el('prev').fire('click')
  app.state()
  app.pass(1000)
  assert.ok(app.el('prev').disabled)
  app.state({ back: true })
  app.el('give').fire('click')
  assert.ok(app.el('prev').disabled)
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

const claude = more => ({ holder: 'claude', mine: false, ...more })
const who = app => app.el('who').textContent

test('control is claimed only once the gate confirms the take, with everything off until then', async t => {
  const app = await open(t)
  app.state(claude())
  app.el('take').fire('click')
  app.state(claude())
  assert.deepEqual(app.sent(), [{ t: 'take' }])
  assert.equal(who(app), 'Taking control.')
  assert.ok(app.el('take').disabled && app.el('lock').disabled && app.el('site').disabled)
  app.state()
  assert.ok(who(app).includes("can't see") && !app.el('give').hidden)
})

test('a take that fails says so, and an earlier failure does not count for the next try', async t => {
  const app = await open(t)
  app.state(claude())
  app.el('take').fire('click')
  app.state(claude({ failed: true }))
  assert.ok(who(app).includes('Try again'))
  assert.ok(!app.el('take').disabled)
  app.el('take').fire('click')
  app.state(claude({ failed: true }))
  assert.equal(who(app), 'Taking control.')
  app.state(claude())
  app.state(claude({ failed: true }))
  assert.ok(who(app).includes('Try again'))
})

test('the locked screen shows only once the gate confirms the lock', async t => {
  const app = await open(t)
  app.state(claude())
  app.el('lock').fire('click')
  assert.ok(app.el('locked').hidden)
  assert.ok(app.el('lock').disabled)
  app.state(claude({ holder: 'locked' }))
  assert.ok(!app.el('locked').hidden)
})

test('an address typed in control is opened, with no Lock beside it', async t => {
  const app = await open(t)
  app.state({ address: { before: '', site: 'chrome:', after: '', secure: false } })
  assert.ok(!app.el('entry').hidden && app.el('lock').hidden)
  assert.equal(app.el('visit').textContent, 'Open')
  app.el('site').value = 'harbourstays.example'
  app.submit()
  assert.deepEqual(app.sent(), [{ t: 'take', url: 'https://harbourstays.example' }])
  app.state(claude())
  assert.ok(!app.el('lock').hidden)
  assert.equal(app.el('visit').textContent, 'Open and take control')
})

test('a typed address is sent with https, kept as typed with a scheme, and not without a dot', async t => {
  const app = await open(t)
  app.state(claude())
  for (const typed of ['harbourstays', ' harbourstays.example ', 'http://bayrooms.example/in']) {
    app.el('site').value = typed
    app.submit()
    app.state(claude({ failed: true }))
    app.state(claude())
  }
  assert.deepEqual(app.sent(), [
    { t: 'take', url: 'https://harbourstays.example' },
    { t: 'take', url: 'http://bayrooms.example/in' },
  ])
})

test('the link goes in hello, and leaves the address so that a reload does not ask again', async t => {
  const app = await open(t, '?ask=abc')
  app.state(claude())
  assert.equal(app.sockets[0].sent[0].ask, 'abc')
  assert.equal(location.search, '')
})

test('giving back carries the sites the page was told of', async t => {
  const app = await open(t)
  app.state({ adds: ['harbourstays.example'] })
  app.el('give').fire('click')
  assert.deepEqual(app.sent(), [{ t: 'give', adds: ['harbourstays.example'] }])
})

test('a lost connection offers a reload, which can follow a sign-in', async t => {
  const app = await open(t)
  let reloaded = false
  location.reload = () => { reloaded = true }
  app.state()
  assert.ok(app.el('reload').hidden)
  app.pass(25_000)
  assert.ok(!app.el('reload').hidden && app.el('give').hidden && app.el('take').hidden)
  app.el('reload').fire('click')
  assert.ok(reloaded)
  app.pass(500)
  app.connect()
  app.state()
  assert.ok(app.el('reload').hidden && !app.el('give').hidden)
})

test('the locked screen says when an unlock did not work', async t => {
  const app = await open(t)
  app.state(claude({ holder: 'locked', failed: true }))
  assert.ok(!app.el('still').hidden && app.el('still').textContent.includes('still locked'))
  app.state(claude({ holder: 'locked' }))
  assert.ok(app.el('still').hidden)
})

// What a press of ours does to the focus of the field we type into.
function focusing(app) {
  const done = [], input = app.input()
  for (const what of ['blur', 'focus']) {
    const real = input[what]
    input[what] = function () { done.push(what); real.call(this) }
  }
  return done
}

const pasteRefused = t => {
  const before = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: { clipboard: { readText: () => Promise.reject(new Error('no')) } } })
  t.after(() => Object.defineProperty(globalThis, 'navigator', before))
}

for (const [what, act] of [
  ['a tap on the field', app => app.press(100, 170, 50)],
  ['a press on the strip\'s words', app => app.el('ask').fire('click')],
  ['a Paste the phone refuses', app => app.el('paste').fire('click')],
]) {
  test(`${what} lets a focused field go before it takes it again, so that iOS opens its keyboard`, async t => {
    pasteRefused(t)
    const app = await open(t)
    app.state({ focused: field() })
    const done = focusing(app)
    act(app)
    await new Promise(setImmediate)
    assert.deepEqual(done, ['blur', 'focus'])
    assert.ok(focused(app))
  })
}

test('a word an input method is still composing is not cut by a press on the strip', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.input().fire('compositionstart')
  app.type('ni')
  const done = focusing(app)
  app.el('ask').fire('click')
  assert.deepEqual(done, ['focus'])
  app.input().fire('compositionend')
  app.el('ask').fire('click')
  assert.deepEqual(done, ['focus', 'blur', 'focus'])
})

test('a turned phone sends the box the picture now has at full height', async t => {
  const app = await open(t)
  app.state()
  app.turn(560, 390, 56)
  assert.deepEqual(app.sent(), [{ t: 'size', w: 560, h: 334 }])
  app.turn(390, 655, 56)
  assert.deepEqual(app.sent().at(-1), { t: 'size', w: 390, h: 599 })
})

test('a keyboard that opens or closes changes the height alone, and nothing is sent', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  app.resize(300)
  app.pass(500)
  app.resize(655)
  app.pass(500)
  assert.deepEqual(app.sent(), [])
})

// A strip over the picture, as high as given, or gone at 0.
function strip(app, id, height) {
  Object.defineProperty(app.el(id), 'offsetHeight', { configurable: true, value: height })
  app.resize(655 - height)
  app.pass(500)
}

for (const id of ['second', 'first', 'unsure']) {
  test(`the screen follows the "${id}" strip that comes over the picture, and again when it goes`, async t => {
    const app = await open(t)
    app.state()
    strip(app, id, 57)
    strip(app, id, 0)
    assert.deepEqual(app.sent(), [{ t: 'size', w: 390, h: 598 }, { t: 'size', w: 390, h: 655 }])
  })
}

test('a strip that comes while a keyboard is up counts for itself alone', async t => {
  const app = await open(t)
  app.state({ focused: field() })
  // Some browsers shrink the layout viewport under a keyboard too.
  globalThis.document.documentElement.clientHeight = 300
  app.resize(300)
  app.pass(500)
  assert.deepEqual(app.sent(), [])
  strip(app, 'second', 57)
  assert.deepEqual(app.sent(), [{ t: 'size', w: 390, h: 598 }])
})

test('the screen is not reshaped under a finger that is down', async t => {
  const app = await open(t)
  app.state()
  const at = { pointerId: 1, clientX: 100, clientY: 200 }
  app.el('stream').fire('pointerdown', at)
  strip(app, 'second', 57)
  app.pass(2000)
  assert.ok(!app.sent().some(m => m.t === 'size'))
  app.el('stream').fire('pointerup', at)
  app.pass(500)
  assert.deepEqual(app.sent().at(-1), { t: 'size', w: 390, h: 598 })
})

// Typing on a box as low as `height`, on a page whose site a hand-back would add.
async function typingOn(t, height) {
  const app = await open(t)
  app.state({ adds: ['harbourstays.example'], popup: true, focused: field() })
  app.el('app').clientHeight = height
  app.resize(height - 56)
  return app
}
const crowded = app => app.el('live').classList.contains('crowded')

test('the strips that can wait give way while the person types on a low box, and only then', async t => {
  const app = await typingOn(t, 180)
  assert.ok(crowded(app))
  app.input().blur()
  assert.ok(!crowded(app), 'the keyboard put away')
  app.input().focus()
  app.el('app').clientHeight = 420
  app.resize(360)
  assert.ok(!crowded(app), 'room enough under an upright keyboard')
})

test('a hand-back that adds a site is not sent while its line is out of sight', async t => {
  const app = await typingOn(t, 180)
  app.el('give').fire('click')
  assert.deepEqual(app.sent(), [])
  assert.ok(!crowded(app) && !focused(app), 'the press brings the line back')
  app.el('give').fire('click')
  assert.deepEqual(app.sent(), [{ t: 'give', adds: ['harbourstays.example'] }])
})

test('a hand-back that adds nothing is sent at once, keyboard up or not', async t => {
  const app = await typingOn(t, 180)
  app.state({ focused: field() })
  app.el('give').fire('click')
  assert.deepEqual(app.sent(), [{ t: 'give', adds: [] }])
})

test('the strips that give way to a keyboard do not reshape the screen', async t => {
  const app = await open(t)
  app.state()
  strip(app, 'first', 57)
  const before = app.sent().length
  app.state({ adds: ['harbourstays.example'], focused: field() })
  app.el('app').clientHeight = 180
  Object.defineProperty(app.el('first'), 'offsetHeight', { configurable: true, value: 0 })
  app.resize(124)
  app.pass(500)
  assert.equal(app.sent().length, before)
})

for (const [who, mine, minutes] of [['watching', { holder: 'claude', mine: false }, 5], ['in control', {}, 60]]) {
  test(`a page hidden for ${minutes} minutes while ${who} lets go, and comes back when it is seen`, async t => {
    const { sockets, connect, state, hide, pass, el } = await open(t)
    connect()
    state(mine)
    const minute = () => {
      for (let i = 0; i < 3; i++) {
        if (sockets[0].readyState === 1) state(mine) // or the link would take the silence for a lost line
        pass(20_000)
      }
    }
    hide(true)
    for (let i = 1; i < minutes; i++) minute()
    hide(false)
    hide(true)
    for (let i = 1; i < minutes; i++) minute()
    assert.equal(sockets[0].readyState, 1)
    minute()
    assert.equal(sockets[0].readyState, 3)
    assert.ok(globalThis.viewers[0].disconnected)
    minute()
    assert.equal(sockets.length, 1)

    hide(false)
    assert.equal(sockets.length, 2)
    connect()
    state({ holder: 'locked', mine: false })
    assert.equal(el('locked').hidden, false)
  })
}

test('a page that loses control while it is hidden has five minutes from when it was hidden', async t => {
  const { sockets, connect, state, hide, pass } = await open(t)
  connect()
  state()
  hide(true)
  for (let i = 0; i < 30; i++) { pass(20_000); state() }
  state({ holder: 'claude', mine: false })
  pass(0)
  assert.equal(sockets[0].readyState, 3)
})

for (const [when, hidden] of [['hidden after it', false], ['hidden before it, with "Claude has control" just ahead of the answer', true]]) {
  test(`"Handed back" stays on the screen of a page ${when}`, async t => {
    const { sockets, socket, connect, state, hide, pass, el } = await open(t)
    connect()
    state()
    el('give').fire('click')
    if (hidden) {
      hide(true)
      state({ holder: 'claude', mine: false })
    }
    socket().onmessage({ data: JSON.stringify({ t: 'given' }) })
    if (!hidden) hide(true)
    for (let i = 0; i < 61; i++) pass(60_000)
    hide(false)
    assert.equal(el('back').hidden, false)
    assert.equal(el('live').hidden, true)
    assert.equal(sockets.length, 1)
  })
}
