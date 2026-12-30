import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import { test } from 'node:test'

const dir = new URL('../static/', import.meta.url)

test('our scripts have no way to log, keep or report what is typed', () => {
  const ways = /\bconsole\b|localStorage|sessionStorage|indexedDB|document\.cookie|sendBeacon|\bfetch\(|XMLHttpRequest|pushState|replaceState|location\.(href|hash|assign|replace)|onerror/
  const scripts = readdirSync(dir).filter(name => name.endsWith('.js'))
  assert.ok(scripts.includes('app.js'))
  // The one rewrite of the address: it drops the link's id and adds nothing.
  const dropsLink = "history.replaceState(null, '', location.pathname)"
  for (const name of scripts) assert.doesNotMatch(readFileSync(new URL(name, dir), 'utf8').replace(dropsLink, ''), ways, name)
})

test('the page asks nothing of anywhere else, and its one inline script only for itself', () => {
  const html = readFileSync(new URL('index.html', dir), 'utf8')
  assert.doesNotMatch(html, /(src|href)="(https?:)?\/\/(?!claude\.ai\/")/)
  assert.doesNotMatch(html, /<style|\sstyle=|\son\w+=/)
  const inline = [...html.matchAll(/<script(?![^>]*\ssrc=)[^>]*>(.*?)<\/script>/gs)]
  assert.equal(inline.length, 1)
  assert.match(inline[0][1], /fetch\(location\.href, \{ redirect: 'manual'/)
  assert.doesNotMatch(inline[0][1].replace('fetch(', ''), /\bfetch\(|XMLHttpRequest|sendBeacon|WebSocket|Storage|cookie/)
  assert.deepEqual(Array.from(inline[0][1].matchAll(/addEventListener\('(\w+)'/g), m => m[1]), ['error', 'load'])
})
