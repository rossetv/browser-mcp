import assert from 'node:assert/strict'
import { test } from 'node:test'
import { cutStart, shiftFor } from '../static/fit.js'

const inSight = (field, box, shift) => field.y - shift >= 0 && field.y + field.h - shift <= box

test('a field hidden by the keyboard is moved above it', () => {
  const field = { y: 500, h: 50 }
  const shift = shiftFor({ field, box: 300, page: 655, typing: true })
  assert.ok(inSight(field, 300, shift))
})

test('the picture never moves past its own end, nor down', () => {
  assert.equal(shiftFor({ field: { y: 630, h: 20 }, box: 300, page: 655, typing: true }), 355)
  assert.equal(shiftFor({ field: { y: 40, h: 40 }, box: 300, page: 655, typing: true }), 0)
})

test('with no keyboard, a field already in sight is left where it is', () => {
  assert.equal(shiftFor({ field: { y: 500, h: 50 }, box: 655, page: 655, typing: false }), 0)
})

test('a box too low to hold the field where it is put still shows its foot', () => {
  const field = { y: 500, h: 50 }
  assert.ok(inSight(field, 140, shiftFor({ field, box: 140, page: 655, typing: true })))
})

test('a long address is cut at its start', () => {
  const before = 'harbourstays.example.account-check.'
  const shown = cutStart(before, s => s.length <= 12)
  assert.ok(shown.startsWith('…') && shown.length <= 12)
  assert.ok(before.endsWith(shown.slice(1)))
})

test('with no room beside the site, even the mark of the cut gives way', () => {
  assert.equal(cutStart('harbourstays.example.account-check.', () => false), '')
})

test('an address that fits is shown whole', () => {
  assert.equal(cutStart('accounts.', () => true), 'accounts.')
})

test('a cut that falls on a dot leaves none after the mark of the cut', () => {
  assert.equal(cutStart('www.a.', s => s.length <= 4), '…a.')
  assert.equal(cutStart('www.', s => s.length <= 2), '…')
})
