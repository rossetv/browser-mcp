// Nothing here may log, store or report what is typed.
import RFB from './novnc/core/rfb.js'
import { cutStart, shiftFor } from './fit.js'
import { createLink } from './link.js'
import { createTouch } from './touch.js'
import { createKeys, edits, keyboardFor } from './typing.js'
import { joined, view } from './view.js'

const $ = id => document.getElementById(id)
const TURNED = 300         // ms for a turned phone or a dragged window to come to rest
const AWAY = 5 * 60_000    // ms hidden until the page lets go, so that Chrome can stop
const AWAY_MINE = 3600_000 // and in control, as in the mail app for a code: the hour the gate gives it
const LOW = 300            // px: what a keyboard leaves of a phone held sideways is below this
const app = $('app'), live = $('live'), stream = $('stream'), picture = $('picture')

const page = Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('')
const ask = new URLSearchParams(location.search).get('ask') || undefined
const socketURL = path => `${location.protocol === 'https:' ? 'wss:' : 'ws:'}//${location.host}${path}`

let state = null, connected = false, shown = null
let pending = null         // 'take' or 'lock', until the gate answers
let named = []             // the sites the line on screen names
let stale = false          // the last failure still stands in the states that come
let unsure = false         // what was typed or pressed last may not have arrived
let size = null            // the picture's box at full height, which the gate shapes the screen to
let stripsInSize = 0       // the height of the strips that size leaves out
let turning = null
let shift = 0, boxHeight = 0, aim = false
let tapped = 0             // how far down the page the last tap was
let did = ''               // the kind of the person's last touch or key, never what it held
let backHeld = false       // Back was pressed a moment ago

const scale = () => stream.clientWidth / (state?.screen?.w || 500)
const bars = () => (state?.bars || 0) * scale()

/* The picture. */

let rfb = null, retry = null, canvas = null
let last = null            // the last picture, which lies under the next viewer's

function watch() {
  if (rfb || !connected || state.holder === 'locked') return
  clearTimeout(retry)
  const viewer = rfb = new RFB(picture, socketURL('/rfb'))
  viewer.viewOnly = true
  viewer.focusOnClick = false
  // See-through until it is drawn on, so the last picture stays in sight till then.
  viewer.background = 'transparent'
  canvas = picture.lastElementChild.querySelector('canvas')
  // Its size is the screen's, which is known only once it connects and can change.
  new MutationObserver(() => {
    if (last && canvas.width && (canvas.width !== last.width || canvas.height !== last.height)) {
      last.remove()
      last = null
    }
    place()
  }).observe(canvas, { attributeFilter: ['width', 'height'] })
  viewer.addEventListener('disconnect', () => {
    if (rfb !== viewer) return
    rfb = null
    keep()
    retry = setTimeout(watch, 1000)
  })
}

// Draws what the viewer showed over the picture kept from those before it.
function keep() {
  if (!canvas.width) return
  if (!last) picture.prepend(last = document.createElement('canvas'))
  if (last.width !== canvas.width || last.height !== canvas.height) {
    last.width = canvas.width
    last.height = canvas.height
  }
  last.getContext('2d').drawImage(canvas, 0, 0)
}

// Lets the viewer go, keeping what it showed.
function drop() {
  const viewer = rfb
  if (!viewer) return
  rfb = null
  keep()
  viewer.disconnect()
}

function unwatch() {
  clearTimeout(retry)
  drop()
  last = null
  picture.replaceChildren()
}

// Under a sideways phone's keyboard, the strips that can wait give way to the field.
function crowd() {
  live.classList.toggle('crowded', document.activeElement === input && app.clientHeight < LOW)
}

function place() {
  crowd()
  const box = stream.clientHeight
  const resized = box !== boxHeight
  boxHeight = box
  const k = scale()
  const pageHeight = Math.max(0, ...Array.from(picture.children, el => el.offsetHeight - bars()))
  const field = shown && { y: (shown.y ?? tapped) * k, h: (shown.h || 0) * k }
  // Only at a new field, one that moved or a new box: a scroll of the person's own is left alone.
  if (!field) shift = 0
  else if (aim || resized) {
    shift = shiftFor({ field, box, page: pageHeight, typing: !!size && box < size.h - 150 })
  }
  if (pageHeight) aim = false
  picture.style.transform = `translateY(${-(bars() + shift)}px)`
  if (input.classList.contains('hold')) hold()
}

/* Typing. */

const keys = createKeys({ lift: message => link.send(message) })
let input = field('input'), typed = ''
let composing = false      // an input method is in the middle of a word

function act(message) {
  did = message.t
  link.send(message)
}

function field(tag) {
  const el = document.createElement(tag)
  el.className = 'typing'
  el.setAttribute('aria-label', 'Type into the page')
  el.tabIndex = -1
  el.addEventListener('focus', crowd)
  el.addEventListener('blur', crowd)
  el.addEventListener('compositionstart', () => { composing = true })
  el.addEventListener('compositionend', () => { composing = false })
  el.addEventListener('input', () => {
    const all = edits(typed, el.value)
    // One key types one letter. A word put right or pasted has none.
    const press = all.length === 1 && (all[0].s?.length ?? 1) === 1 ? keys.press() : undefined
    for (const edit of all) act({ ...edit, press })
    typed = el.value
    if (el.classList.contains('hold')) release()
  })
  const press = (e, k) => {
    e.preventDefault()
    act({ t: 'key', k, press: keys.press() })
    forget()
  }
  // Some phones' Enter has no name as a key, only 229, and shows itself as this alone.
  el.addEventListener('beforeinput', e => { if (e.inputType === 'insertLineBreak') press(e, 'Enter') })
  el.addEventListener('keyup', keys.up)
  el.addEventListener('keydown', e => {
    keys.down(e)
    // Safari's Enter that confirms an input method's candidate says only 229.
    if (e.isComposing || e.keyCode === 229) return
    const k = e.key
    const passed = ['Enter', 'Tab', 'Escape'].includes(k) ||
      // Ours is empty but the page's field may not be, or the cursor moves off what we know.
      (k === 'Backspace' && !el.value) || k === 'ArrowLeft' || k === 'ArrowRight'
    if (passed) press(e, k)
  })
  stream.append(el)
  return el
}

function forget() {
  input.value = typed = ''
  composing = false
}

// For a press. iOS opens no keyboard for a field that already has the focus, so it is let go
// first; not in the middle of a word, when the keyboard is open anyway.
function wake() {
  if (document.activeElement === input && !composing) input.blur()
  input.focus({ preventScroll: true })
}

// iOS keeps the keyboard it has for a field that only changes, so a password would be typed on
// one that suggests words. Each kind gets a new field, focused before the old one goes.
function configure(focused) {
  const old = input, lines = focused.kind === 'lines'
  input = field(lines ? 'textarea' : 'input')
  for (const [name, value] of Object.entries(keyboardFor(focused))) {
    if (name !== 'type' || !lines) input.setAttribute(name, value)
  }
  forget()
  input.focus({ preventScroll: true })
  old.remove()
}

// Where the page's field is, so that holding it offers the phone's Paste.
function hold() {
  const k = scale()
  const at = shown?.w ? { x: shown.x * k, y: shown.y * k - shift, w: shown.w * k, h: shown.h * k } : null
  input.classList.add('hold')
  // Property by property: a content policy of 'self' refuses a whole style written at once.
  Object.assign(input.style, at
    ? { left: `${at.x}px`, top: `${at.y}px`, width: `${at.w}px`, height: `${at.h}px` }
    : { top: `${tapped * k - shift - 16}px` })
}

function release() {
  input.classList.remove('hold')
  Object.assign(input.style, { left: '', top: '', width: '', height: '' })
  $('ask').textContent = 'Copied a code or password?'
}

function follow(focused) {
  const fresh = !!focused && (!shown || shown.kind !== focused.kind || shown.code !== focused.code)
  const next = !!focused && !!shown && !fresh && shown.id !== focused.id
  // One that only grew keeps its top or its foot.
  const moved = !!focused && !!shown && shown.y !== focused.y && shown.y + shown.h !== focused.y + focused.h
  if (!focused) {
    release()
    input.blur()
    forget()
  } else if (fresh) {
    release()
    configure(focused)
  } else if (next) {
    forget()
  }
  shown = focused
  if (!fresh && !next && !moved) return
  if (fresh || (did !== 'scroll' && did !== 'move')) aim = true
  // A keyboard the person put away stays away until they press on a field again.
  if (fresh || (next && ['tap', 'down', 'up'].includes(did))) input.focus({ preventScroll: true })
}

/* Touch. */

const toPage = p => {
  const box = stream.getBoundingClientRect(), k = scale()
  return { x: Math.round((p.x - box.left) / k), y: Math.round((p.y - box.top + shift) / k) }
}

const touch = createTouch({
  toPage,
  scale,
  send(message) {
    // A press that is held moves the browser's cursor as a tap does.
    if (message.t === 'tap' || message.t === 'down') {
      tapped = message.y
      // The browser's cursor may move, so what we typed no longer says what is before it.
      forget()
      release()
      // A field already known opens the keyboard here, inside the tap itself. One in a frame does not say where it is.
      if (message.t === 'tap' && shown && (shown.w === undefined ||
        (message.x >= shown.x && message.x <= shown.x + shown.w && message.y >= shown.y && message.y <= shown.y + shown.h))) {
        wake()
      }
    }
    act(message)
  },
})

const finger = e => ({ id: e.pointerId, x: e.clientX, y: e.clientY })
stream.addEventListener('pointerdown', e => {
  if (e.target === input || e.button > 0 || !view(state, connected).control) return
  stream.setPointerCapture(e.pointerId)
  touch.down(finger(e))
})
stream.addEventListener('pointermove', e => touch.move(finger(e)))
stream.addEventListener('pointerup', e => touch.up(finger(e)))
stream.addEventListener('pointercancel', () => touch.cancel())
stream.addEventListener('contextmenu', e => { if (e.target !== input) e.preventDefault() })

// A press on the picture or on our strips must not take the keyboard away.
for (const el of [stream, $('strip'), $('second'), $('unsure'), $('entry'), $('give'), $('prev')]) {
  el.addEventListener('mousedown', e => { if (e.target !== input && e.target !== $('site')) e.preventDefault() })
}

/* The bar and the strips. */

function draw() {
  const v = view(state, connected, pending)
  live.hidden = v.screen === 'locked' || v.screen === 'starting'
  $('locked').hidden = v.screen !== 'locked'
  $('starting').hidden = v.screen !== 'starting'
  const locked = v.screen === 'locked'
  $('still').hidden = !(locked && v.who)
  $('still').textContent = locked ? v.who : ''
  live.classList.toggle('lost', v.lost)
  live.classList.toggle('watch', v.watch)
  const nothing = v.screen === 'nothing'
  $('nothing').hidden = !nothing
  $('bar').hidden = stream.hidden = nothing
  $('note').hidden = !(nothing && v.who)
  $('note').textContent = nothing ? v.who : ''
  $('who').hidden = !v.who
  $('who').textContent = v.who
  $('who').classList.toggle('bad', v.bad)
  $('give').hidden = !v.give || v.lost
  $('give').disabled = !v.control
  $('prev').hidden = !v.prev
  $('prev').disabled = !v.canBack || backHeld
  $('take').hidden = v.give || v.lost
  $('reload').hidden = !v.lost
  $('take').disabled = $('lock').disabled = v.off
  $('entry').hidden = !v.entry
  // A field switched off while it has the focus does not everywhere say that it lost it.
  if (v.off || !v.entry) siteField.blur()
  siteField.disabled = v.off
  $('visit').textContent = v.control ? 'Open' : 'Open and take control'
  entry()

  $('second').hidden = !v.second
  $('unsure').hidden = !(unsure && (v.control || v.lost))

  named = v.adds
  $('first').hidden = !v.adds.length
  if (v.adds.length) {
    const sites = joined(v.adds).map((text, i) => {
      if (i % 2) return text
      const bold = document.createElement('b')
      bold.textContent = text
      return bold
    })
    $('adds').replaceChildren('First time here. Once you give back, Claude can use ', ...sites, ' signed in.')
  }

  $('strip').hidden = !(v.control && state.focused)
  if (!nothing) drawAddress(v.address)
  follow(v.control ? state.focused || null : null)
  place()
}

function drawAddress(address) {
  const el = $('address')
  const plain = typeof address === 'string'
  $('padlock').toggleAttribute('hidden', plain || !address.secure)
  el.classList.remove('long')
  el.classList.toggle('q', address === 'Checking the address')
  if (plain) {
    el.textContent = address
    return
  }
  const quiet = text => {
    const span = document.createElement('span')
    span.className = 'q'
    span.textContent = text
    return span
  }
  const before = quiet(''), after = quiet(address.after || '')
  before.style.flex = after.style.flex = 'none'
  el.replaceChildren(before, address.site, after)
  before.textContent = cutStart(address.before || '', text => {
    before.textContent = text
    return el.scrollWidth <= el.clientWidth
  })
  el.classList.toggle('long', el.scrollWidth > el.clientWidth)
}

/* Watching: taking control, locking, and the address to sign in at. */

const siteField = $('site')

// While the address is typed, its strip holds it and the button to open it alone. Lock is for while Claude has control.
function entry() {
  const on = document.activeElement === siteField
  $('entry').classList.toggle('on', on)
  $('lock').hidden = on || !$('give').hidden
  $('visit').hidden = !on
  $('visit').disabled = siteField.disabled || !siteField.value.includes('.')
}

function request(t, more) {
  pending = t
  stale = !!state.failed
  link.send({ t, ...more })
  siteField.blur()
  draw()
}

function answered(message) {
  const failed = message.failed && !stale
  stale &&= !!message.failed
  if (!pending) return
  const taken = message.holder === 'person' && (pending === 'lock' || message.mine)
  if (!failed && !taken && message.holder !== 'locked') return
  if (taken && pending === 'take') siteField.value = ''
  pending = null
}

for (const type of ['focus', 'blur', 'input']) siteField.addEventListener(type, entry)
$('entry').addEventListener('submit', e => {
  e.preventDefault()
  const typed = siteField.value.trim()
  if (pending || !connected || !typed.includes('.')) return
  request('take', { url: /^[a-z][a-z0-9+.-]*:\/\//i.test(typed) ? typed : `https://${typed}` })
})
$('take').addEventListener('click', () => request('take'))
$('lock').addEventListener('click', () => request('lock'))
// A sign-in that has run out is asked for again only by loading the page: the connection cannot follow to it.
$('reload').addEventListener('click', () => location.reload())
$('unlock').addEventListener('click', () => link.send({ t: 'unlock' }))

$('give').addEventListener('click', () => {
  // What a hand-back adds is read before it is agreed to: out of sight, a press brings it back.
  if (named.length && live.classList.contains('crowded')) return input.blur()
  $('give').disabled = $('prev').disabled = true
  link.send({ t: 'give', adds: named })
})
$('prev').addEventListener('click', () => {
  // What is still under way is for the page being left: a scroll goes first, and what was typed is forgotten.
  touch.cancel()
  forget()
  release()
  backHeld = $('prev').disabled = true
  act({ t: 'back' })
  // Only long enough to stop a double press, so that several pages can be gone back one by one.
  setTimeout(() => {
    backHeld = false
    $('prev').disabled = !view(state, connected, pending).canBack || $('give').disabled
  }, 1000)
})
$('seen').addEventListener('click', () => {
  unsure = false
  draw()
})
$('close').addEventListener('click', () => {
  $('close').disabled = true
  link.send({ t: 'close' })
  // The next second page can look just like this one, so it is off only long enough to stop a double press.
  setTimeout(() => { $('close').disabled = false }, 2000)
})
$('paste').addEventListener('click', async () => {
  try {
    const s = await navigator.clipboard.readText()
    if (s) act({ t: 'text', s })
    forget()
  } catch {
    $('ask').textContent = 'Hold the field and choose Paste'
    hold()
    wake()
  }
})
$('ask').addEventListener('click', wake)

function handedBack(address) {
  document.removeEventListener('visibilitychange', away)
  clearTimeout(leaving)
  link.end()
  unwatch()
  touch.cancel()
  input.blur()
  forget()
  const at = address ? (address.before || '') + address.site : ''
  $('left').hidden = !at
  $('left-at').textContent = at
  live.hidden = true
  $('back').hidden = false
}

/* The window and the connection. */

// Safari leaves the layout viewport alone under its keyboard: follow what is in sight.
function frame() {
  const seen = window.visualViewport
  if (!seen || seen.scale > 1.01) return
  app.style.top = `${seen.offsetTop}px`
  app.style.height = `${seen.height}px`
}
window.visualViewport?.addEventListener('resize', frame)
window.visualViewport?.addEventListener('scroll', frame)
frame()

// The picture's box as it is with no keyboard over it: the layout viewport keeps its height under one.
function fullBox() {
  const w = stream.clientWidth
  if (!w) return null
  const above = stream.getBoundingClientRect().top - app.getBoundingClientRect().top
  return { w, h: Math.round(document.documentElement.clientHeight - above) }
}

// The strips over the picture. The one under it comes with the keyboard, and is not counted.
const stripHeight = () => $('second').offsetHeight + $('first').offsetHeight + $('unsure').offsetHeight

// The box the screen should now have, or null where the one it has still holds. A new width is a
// turned phone or a resized window. A strip counts for itself alone: the height is not read
// again, as some browsers lower it under a keyboard.
function newBox() {
  const w = stream.clientWidth
  if (!w) return null
  if (w !== size?.w) return fullBox()
  // Strips that only give way to the keyboard have not gone.
  if (live.classList.contains('crowded')) return null
  const taller = stripHeight() - stripsInSize
  return taller ? { w, h: size.h - taller } : null
}

function keepBox(box) {
  size = box
  stripsInSize = stripHeight()
}

function soon() {
  clearTimeout(turning)
  turning = setTimeout(reshape, TURNED)
}

function reshape() {
  // The page under a finger must not move.
  if (touch.held()) return soon()
  const box = newBox()
  if (!box) return
  keepBox(box)
  link.send({ t: 'size', ...size })
}

new ResizeObserver(() => {
  if (state && !live.hidden && !$('bar').hidden) drawAddress(view(state, connected, pending).address)
  place()
  if (newBox()) soon()
}).observe(stream)

const link = createLink({
  url: socketURL('/ws'),
  hello() {
    // A screen without the picture has no box.
    const box = newBox()
    if (box) keepBox(box)
    return { page, ask, ...size }
  },
  receive(message) {
    if (message.t === 'given') return handedBack(message.address)
    if (message.t !== 'state') return
    connected = true
    state = message
    // Whoever has it now looks for themselves.
    if (!message.mine) unsure = false
    answered(message)
    // A reload must not ask again.
    if (ask && location.search) history.replaceState(null, '', location.pathname)
    if (state.holder === 'locked') unwatch()
    draw()
    watch()
    away()
  },
  lost(unanswered) {
    connected = false
    if (unanswered.some(t => ['text', 'key', 'tap', 'down', 'up', 'back'].includes(t))) unsure = true
    pending = null
    touch.cancel()
    // The picture's connection is likely as dead as this one, and would not say so.
    drop()
    draw()
  },
})

let left = null            // when the page was last hidden, null while it is seen
let leaving = null

function away() {
  clearTimeout(leaving)
  left = document.hidden ? left ?? performance.now() : null
  if (left === null) return link.resume()
  if (!connected) return
  leaving = setTimeout(() => {
    connected = false
    pending = null
    drop()
    link.pause()
    draw()
  }, left + (state.holder === 'person' && state.mine ? AWAY_MINE : AWAY) - performance.now())
}
document.addEventListener('visibilitychange', away)
