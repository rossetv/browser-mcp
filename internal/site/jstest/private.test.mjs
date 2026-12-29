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

test('the page asks nothing of anywhere else, and holds no inline script or style', () => {
  const html = readFileSync(new URL('index.html', dir), 'utf8')
  assert.doesNotMatch(html, /(src|href)="(https?:)?\/\/(?!claude\.ai\/")/)
  assert.doesNotMatch(html, /<style|\sstyle=|\son\w+=|<script(?![^>]*\ssrc=)/)
})
