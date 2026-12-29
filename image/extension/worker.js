// Tells hand which page is in front and which field has the focus, and does what hand orders.

const frames = new Map() // tab id -> frame id -> what that frame last reported
const opened = new Set() // tabs that a page opened, as far as this worker saw
const trails = new Map() // tab id -> where it is in its history, and the key of each entry it was seen at
const unmet = new Map() // tab id -> the address that the proxy last answered for itself there
const going = new Map() // tab id -> the Back press on its way
let native = null
let sent = ''
let bars = 0
let reports = 0
let fields = 0

async function front () {
  const window = await chrome.windows.getLastFocused({ populate: true })
  // A window of another browser context leaves ours the last focused one, but not focused.
  const tab = window.focused && window.tabs.find(t => t.active)
  return tab ? { window, tab } : null
}

function focusedFrame (tabId) {
  let latest = null
  for (const frame of frames.get(tabId)?.values() ?? []) {
    if (frame.field && !(latest?.at > frame.at)) latest = frame
  }
  return latest
}

// A page decides how long its address is, and hand takes no message over 1 MiB.
const longest = 4096

function shorten (address) {
  if (address.length <= longest) return address
  const url = new URL(address)
  if (!url.host) return address.slice(0, longest)
  url.username = url.password = ''
  // A host is never cut: what is left could name another site.
  return url.origin.length > longest ? url.protocol + '//' : url.href.slice(0, longest)
}

// DevTools' names for the tabs. The permission is there for this list alone, which
// attaches to nothing, so no page can tell.
async function targets () {
  const all = await chrome.debugger.getTargets().catch(() => [])
  return all.filter(t => t.type === 'page')
}

// False for a page of Chrome's own or the proxy's in place of the one asked for, as for a bad certificate, and when in doubt.
async function loaded (tab) {
  const frame = await chrome.webNavigation.getFrame({ tabId: tab.id, frameId: 0 }).catch(() => null)
  return !!frame && !frame.errorOccurred && frame.url === tab.url && unmet.get(tab.id) !== tab.url.replace(/#.*/, '')
}

function isEmpty (url) {
  return url === 'about:blank' || url.startsWith('chrome://new')
}

// A tab seen from its start has at its bottom a page, which says so, or Chrome's empty one, which does not.
function newTrail (born) {
  return { born, keys: [], at: 0, length: 0 }
}

// The lowest entry that Back can show: below `gone`, Chrome kept none.
function bottom (trail) {
  return Math.max(trail.gone ?? 0, trail.born && trail.keys[0] === undefined ? 1 : 0)
}

// The length is that of the whole tab, frames included, and says where a new entry is.
function place (tabId, { key, how, length }, arrived) {
  if (!trails.has(tabId)) trails.set(tabId, newTrail(false))
  const trail = trails.get(tabId)
  // A tab that Chrome brought back began before it was seen.
  if (!trail.length && (how === 'traverse' || how === 'reload')) trail.born = false
  const known = trail.keys.lastIndexOf(key)
  // Gone back to, a page is where it was, whatever came after it and told nothing, as a load that failed does.
  if (arrived && how === 'traverse' && known >= 0) trail.at = known
  else if (length !== trail.length) trail.at = length - 1
  else if (key !== trail.keys[trail.at]) {
    if (known >= 0) trail.at = known
    else if (how !== 'replace') trail.at = length - 1
  }
  if (how === 'push') trail.keys.length = Math.min(trail.keys.length, trail.at)
  if (trail.at < trail.gone) trail.gone = 0
  trail.keys[trail.at] = key
  trail.length = length
}

// On when in doubt: a press that finds nothing then switches it off.
function mayGoBack (tab) {
  if (isEmpty(tab.url)) return false
  const trail = trails.get(tab.id)
  if (!trail) return true
  if (frames.get(tab.id)?.get(0)?.page) return trail.at > bottom(trail)
  // A page of Chrome's own, as for a load that failed, tells nothing: any page seen lies behind it.
  return !trail.born || trail.keys.length > bottom(trail)
}

// From where a press led that has nothing to show, to the page left, or at last to the site's front page.
function turnRound (tabId, url) {
  const press = going.get(tabId)
  const trail = trails.get(tabId)
  if (press.back && trail) trail.gone = press.from
  press.back = false
  return chrome.tabs.goForward(tabId).catch(() => {
    // The front page comes after every entry there is.
    if (trail) trail.gone = trail.length
    return chrome.tabs.update(tabId, { url: new URL('/', url).href })
  })
}

// A form's answer that Chrome did not keep is gone, and sending the form again could pay twice: Back goes past it.
function missed ({ tabId, url }) {
  const press = going.get(tabId)
  if (press?.back) chrome.tabs.goBack(tabId).catch(() => turnRound(tabId, url))
  else if (press) turnRound(tabId, url)
  else if (trails.has(tabId)) {
    const trail = trails.get(tabId)
    // Chrome brought this tab back, with history from before it was seen. It is taken off
    // once, since what Chrome shows there asks for a button that the person has not got.
    if (!trail.length && !trail.turned) {
      trail.turned = true
      chrome.tabs.goBack(tabId).catch(() => {})
    }
    trail.born = false
  }
}

async function state () {
  const found = await front().catch(() => null)
  // A new pop-up has no address at first.
  const page = found?.tab.url
    ? {
        url: shorten(found.tab.url),
        // Chrome gives an opener to a tab that Claude makes too.
        popup: found.window.type === 'popup' || (found.tab.openerTabId !== undefined && opened.has(found.tab.id)),
        window: found.window.type === 'popup',
        target: (await targets()).find(t => t.tabId === found.tab.id)?.id ?? '',
        loaded: await loaded(found.tab),
        back: mayGoBack(found.tab)
      }
    : null
  if (found?.tab.height) bars = found.window.height - found.tab.height
  return { t: 'state', page, bars, focused: (page && focusedFrame(found.tab.id)?.field) || null }
}

let reporting = false
let again = false
let later = 0

async function report () {
  again = true
  if (reporting) return
  reporting = true
  try {
    while (again) {
      again = false
      const now = await state()
      const text = JSON.stringify(now)
      if (native && text !== sent) {
        native.postMessage(now)
        sent = text
      }
      // Chrome tells of a window's focus before the window has it, and never again.
      clearTimeout(later)
      if (!now.page) later = setTimeout(report, 500)
    }
  } finally {
    reporting = false
  }
}

function isOn (site, address) {
  const { protocol, hostname } = new URL(address)
  return /^https?:$/.test(protocol) && `.${hostname.replace(/\.$/, '')}`.endsWith(`.${site}`)
}

// The tab named, unless it is gone or has left the site. Then the one in front, if
// it is at the address, or else the one there that was in front last.
async function tabFor ({ url, target, site }) {
  const id = target && (await targets()).find(t => t.id === target)?.tabId
  const named = id && await chrome.tabs.get(id).catch(() => null)
  if (named?.url && isOn(site, named.url)) return named
  const tabs = (await chrome.tabs.query({})).filter(t => t.url === url)
  const window = await chrome.windows.getLastFocused().catch(() => null)
  return tabs.find(t => t.active && t.windowId === window?.id) ??
    tabs.sort((a, b) => b.lastAccessed - a.lastAccessed)[0]
}

function wasTypedIn (tabId) {
  return [...frames.get(tabId)?.values() ?? []].some(frame => frame.typed)
}

const orders = {
  async open (wanted) {
    const { url } = wanted
    if (!/^https?:\/\//i.test(url)) return false
    const there = await tabFor(wanted)
    // With no tab named, the page may be old and is loaded again, or in a tab of its own where that would lose what was typed.
    const load = !wanted.target
    if (there && !(load && wasTypedIn(there.id))) {
      // As a new visit, since a reload could send a form again. But that loads nothing for a part of the page shown.
      const part = url.includes('#')
      await chrome.tabs.update(there.id, load && !part ? { active: true, url } : { active: true })
      if (load && part) await chrome.tabs.reload(there.id)
      await chrome.windows.update(there.windowId, { focused: true })
      return true
    }
    const window = await chrome.windows.getLastFocused({ populate: true, windowTypes: ['normal'] }).catch(() => null)
    if (!window) {
      await chrome.windows.create({ url, focused: true })
      return true
    }
    const active = window.tabs.find(t => t.active)
    await chrome.tabs.create({ windowId: window.id, url })
    // Loaded into Chrome's empty page, the address would have it behind, for Back to lead to.
    if (active.url.startsWith('chrome://new')) await chrome.tabs.remove(active.id)
    await chrome.windows.update(window.id, { focused: true })
    return true
  },

  async close () {
    const found = await front()
    if (!found || (await chrome.tabs.query({})).length < 2) return false
    await chrome.tabs.remove(found.tab.id)
    return true
  },

  async back () {
    const found = await front()
    if (!found || !mayGoBack(found.tab)) return false
    const trail = trails.get(found.tab.id) ?? newTrail(false)
    going.set(found.tab.id, { back: true, from: trail.at })
    return chrome.tabs.goBack(found.tab.id).then(() => true, () => {
      going.delete(found.tab.id)
      // Nothing is behind, whatever the trail said.
      const key = trail.keys[trail.at]
      trails.set(found.tab.id, { ...newTrail(true), keys: key ? [key] : [], length: trail.length })
      return false
    })
  },

  async insert ({ s }) {
    const found = await front()
    const frame = found && focusedFrame(found.tab.id)
    if (!frame) return false
    // By document, not frame: a frame that has navigated since must not get the text.
    return chrome.tabs.sendMessage(found.tab.id, { insert: s }, { documentId: frame.documentId })
  }
}

async function order (message) {
  const port = native
  const ok = await orders[message.t](message).catch(() => false)
  // Whoever gave the order is gone if the port is.
  if (port === native) port.postMessage({ t: 'done', id: message.id, ok })
  report()
}

function connect () {
  native = chrome.runtime.connectNative('browser_mcp')
  sent = ''
  native.onMessage.addListener(order)
  native.onDisconnect.addListener(() => {
    void chrome.runtime.lastError
    native = null
    setTimeout(connect, 1000)
  })
  report()
}

chrome.runtime.onConnect.addListener(port => {
  const { tab, frameId, documentId } = port.sender
  if (!tab) return
  if (!frames.has(tab.id)) frames.set(tab.id, new Map())
  const tabFrames = frames.get(tab.id)
  const frame = { documentId, field: null, at: 0 }
  tabFrames.set(frameId, frame)
  port.onMessage.addListener(({ field, typed, page }) => {
    if (typed) {
      frame.typed = true
      return
    }
    // Each document counts its own fields from one: here they get one count, which no page sees.
    if (field && field.id !== frame.last) {
      frame.last = field.id
      frame.id = ++fields
    }
    if (page) place(tab.id, page, !frame.page)
    frame.page = page
    frame.field = field && { ...field, id: frame.id }
    frame.at = ++reports
    report()
  })
  port.onDisconnect.addListener(() => {
    // The frame's next document may have connected already.
    if (tabFrames.get(frameId) === frame) tabFrames.delete(frameId)
    if (!tabFrames.size && frames.get(tab.id) === tabFrames) frames.delete(tab.id)
    report()
  })
})

for (const event of [
  chrome.windows.onFocusChanged, chrome.windows.onCreated, chrome.windows.onRemoved, chrome.windows.onBoundsChanged,
  chrome.tabs.onActivated, chrome.tabs.onCreated, chrome.tabs.onUpdated, chrome.tabs.onRemoved,
  chrome.tabs.onReplaced, chrome.tabs.onAttached
]) event.addListener(() => { report() })

chrome.webNavigation.onErrorOccurred.addListener(details => {
  if (details.frameId === 0 && details.error === 'net::ERR_CACHE_MISS') missed(details)
  report()
})

for (const event of [
  chrome.webNavigation.onCommitted, chrome.webNavigation.onHistoryStateUpdated,
  chrome.webNavigation.onReferenceFragmentUpdated
]) {
  event.addListener(({ tabId, frameId, url }) => {
    // Chrome passes over pages that sent the person on, so a press can come to the empty page under them.
    if (frameId === 0 && going.has(tabId)) {
      if (isEmpty(url)) turnRound(tabId, url)
      else going.delete(tabId)
    }
    report()
  })
}

// Told before the page is there. A site cannot send this header: the proxy takes it off.
chrome.webRequest.onResponseStarted.addListener(({ tabId, url, responseHeaders }) => {
  if (responseHeaders.some(h => h.name.toLowerCase() === 'browser-mcp-own')) unmet.set(tabId, url)
  else unmet.delete(tabId)
}, { urls: ['http://*/*'], types: ['main_frame'] }, ['responseHeaders'])

chrome.tabs.onCreated.addListener(({ id }) => { trails.set(id, newTrail(true)) })

chrome.webNavigation.onCreatedNavigationTarget.addListener(({ tabId }) => {
  opened.add(tabId)
  report()
})
chrome.tabs.onRemoved.addListener(tabId => {
  opened.delete(tabId)
  unmet.delete(tabId)
  trails.delete(tabId)
  going.delete(tabId)
})

// Without a listener the worker is not started with the browser.
chrome.runtime.onStartup.addListener(() => {})

connect()
