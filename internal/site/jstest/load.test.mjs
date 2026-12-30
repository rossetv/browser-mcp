import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { runInNewContext } from 'node:vm'

const html = readFileSync(new URL('../static/index.html', import.meta.url), 'utf8')
const script = html.match(/<script>(.*?)<\/script>/s)?.[1] ?? ''

const settle = () => new Promise(resolve => setImmediate(resolve))

// The page while it loads. `answers` are what the server says when asked for the page, the last one for good.
function load({ answers = [200], state = null } = {}) {
  const on = {}, waits = [], page = { asked: 0, reloads: 0, placed: [], waits }
  const history = { state, replaceState: next => { history.state = next } }
  runInNewContext(script, {
    history,
    location: { href: 'https://browser.example.com/?ask=1', reload: () => { page.reloads++ } },
    AbortSignal,
    setTimeout: (run, ms) => { waits.push({ run, ms }) },
    addEventListener: (type, run) => { on[type] = run },
    removeEventListener: (type, run) => { if (on[type] === run) delete on[type] },
    fetch: async (url, { redirect }) => {
      assert.deepEqual([url, redirect], ['https://browser.example.com/?ask=1', 'manual'])
      const status = answers[Math.min(page.asked++, answers.length - 1)]
      if (status === 'unreachable') throw new TypeError()
      return { status }
    },
  })
  const element = (tagName, rel) => ({
    tagName, rel,
    cloneNode: () => element(tagName, rel),
    replaceWith: next => { page.placed.push(next) },
  })
  return Object.assign(page, {
    history,
    lose: (tagName, rel) => on.error?.({ target: element(tagName, rel) }),
    loaded: () => on.load?.({}),
    // Ends the wait under way and says how long it was.
    async pass() {
      const { run, ms } = waits.shift()
      run()
      await settle()
      return ms
    },
  })
}

test('a page that lost its script loads again once the server can be reached', async () => {
  const page = load({ answers: ['unreachable', 502, 200] })
  page.lose('SCRIPT')
  page.loaded()
  await page.pass()
  await page.pass()
  assert.equal(page.reloads, 0)
  await page.pass()
  assert.equal(page.reloads, 1)
  assert.equal(page.waits.length, 0)
})

test('a sign-in that has run out is led to by a reload', async () => {
  // What a redirect that is not followed looks like.
  const page = load({ answers: [0] })
  page.lose('SCRIPT')
  await page.pass()
  assert.equal(page.reloads, 1)
})

test('a script that stays refused is asked for ever more slowly, until it comes', async () => {
  const waits = []
  let state = null
  for (let i = 0; i < 6; i++) {
    const page = load({ state })
    page.lose('SCRIPT')
    page.loaded()
    waits.push(await page.pass())
    state = page.history.state
  }
  assert.deepEqual(waits, [1000, 2000, 4000, 8000, 8000, 8000])

  const page = load({ state })
  page.loaded()
  assert.equal(page.history.state, null)
})

test('lost looks are put back with no reload, as somebody may be in control', async () => {
  const page = load()
  page.lose('LINK', 'stylesheet')
  page.loaded()
  await page.pass()
  page.placed[0].onerror()
  assert.equal(await page.pass(), 2000)
  assert.equal(page.placed.length, 2)
  assert.deepEqual([page.asked, page.reloads], [0, 0])
})

test('nothing is done for a file the page does without, nor for one lost after the load', () => {
  const page = load()
  page.lose('IMG')
  page.lose('LINK', 'icon')
  page.lose(undefined)
  page.loaded()
  page.lose('SCRIPT')
  page.lose('LINK', 'stylesheet')
  assert.equal(page.waits.length, 0)
})
