// Reports which kind of field has the focus and that something was typed, and types into it when told to.
// It never reads what a field holds.

const types = ['text', 'email', 'password', 'tel', 'number', 'search', 'url']
const hints = { email: 'email', tel: 'tel', url: 'url', search: 'search', numeric: 'number', decimal: 'number' }

function active () {
  let element = document.activeElement
  while (element instanceof HTMLElement) {
    const inner = chrome.dom.openOrClosedShadowRoot(element)?.activeElement
    if (!inner) break
    element = inner
  }
  return element
}

function kind (element) {
  if (!element || element.readOnly || element.disabled) return null
  if (element instanceof HTMLTextAreaElement) return 'lines'
  if (!(element instanceof HTMLInputElement)) return element.isContentEditable ? 'lines' : null
  if (!types.includes(element.type)) return null
  // Many sites ask for a number in a text field.
  return (element.type === 'text' && hints[element.inputMode]) || element.type
}

let last = null
let count = 0

function field () {
  const element = document.hasFocus() && active()
  const found = element && kind(element)
  if (found && element !== last) count++
  // Held only while it has the focus: a page could notice an element that is never let go.
  last = found ? element : null
  if (!found) return null
  const report = { kind: found, code: /\bone-time-code\b/i.test(element.getAttribute('autocomplete')), id: count }
  if (window !== window.top) return report
  const { x, y, width, height } = element.getBoundingClientRect()
  return { ...report, x, y, w: width, h: height }
}

let port = null
let sent
let typed = false

function send () {
  const now = field()
  const text = JSON.stringify(now)
  if (port && text !== sent) {
    port.postMessage({ field: now })
    sent = text
  }
}

function connect () {
  port = chrome.runtime.connect()
  sent = undefined
  port.onDisconnect.addListener(() => {
    port = null
    setTimeout(connect, 1000)
  })
  if (typed) port.postMessage({ typed })
  send()
}

// Between leaving one field and reaching the next there is none; saying so would shut the phone's keyboard.
for (const event of ['focus', 'blur', 'focusin', 'focusout']) addEventListener(event, () => setTimeout(send), true)
for (const event of ['scroll', 'resize']) addEventListener(event, send, { capture: true, passive: true })
addEventListener('input', event => {
  if (typed || !event.isTrusted) return
  typed = true
  port?.postMessage({ typed })
}, { capture: true, passive: true })
// A field that moves, changes or is removed, and focus moving inside a shadow tree, tell nobody.
setInterval(send, 500)

chrome.runtime.onMessage.addListener(({ insert }, sender, reply) => {
  reply(kind(active()) !== null && document.execCommand('insertText', false, insert))
})

connect()
