import assert from 'node:assert/strict'
import { test } from 'node:test'
import { edits, keyboardFor } from '../static/typing.js'

const back = { t: 'key', k: 'Backspace' }
const text = s => ({ t: 'text', s })

// What the page's field holds after each step, as a phone reports it.
function replay(...values) {
  let field = ''
  for (let i = 0, was = ''; i < values.length; was = values[i++]) {
    for (const e of edits(was, values[i])) {
      field = e.t === 'text' ? field + e.s : [...new Intl.Segmenter().segment(field)].slice(0, -1).map(g => g.segment).join('')
    }
  }
  return field
}

test('typing sends only what was added', () => {
  assert.deepEqual(edits('sa', 'sam'), [text('m')])
})

test('autocorrect takes back the word and types the right one', () => {
  assert.deepEqual(edits('helo', 'hello '), [back, text('lo ')])
})

test('dictation that rewrites itself ends as what was said', () => {
  assert.equal(replay('for', 'four', 'four knights', 'for nights'), 'for nights')
})

test('autofill puts the whole value in one message', () => {
  assert.deepEqual(edits('', 'sam@example.com'), [text('sam@example.com')])
})

test('deleting an emoji or an accented letter takes one Backspace', () => {
  assert.deepEqual(edits('a👨‍👩‍👧', 'a'), [back])
  assert.deepEqual(edits('é', ''), [back])
})

test('a letter that gains an accent is taken back first', () => {
  assert.deepEqual(edits('e', 'e\u0301'), [back, text('e\u0301')])
})

test('the keyboard offers the saved password, and the code from a message', () => {
  assert.equal(keyboardFor({ kind: 'password' }).type, 'password')
  assert.equal(keyboardFor({ kind: 'password' }).autocomplete, 'current-password')
  assert.equal(keyboardFor({ kind: 'text', code: true }).autocomplete, 'one-time-code')
})

test('a number field keeps what is half typed', () => {
  assert.equal(keyboardFor({ kind: 'number' }).type, 'text')
  assert.equal(keyboardFor({ kind: 'number' }).inputmode, 'decimal')
})

test('a letter with marks of its own takes a Backspace for each, as Chrome deletes them', () => {
  assert.deepEqual(edits('e\u0301', ''), [back, back])
  assert.deepEqual(edits('\u0e01\u0e34\u0e48', ''), [back, back, back])
  assert.deepEqual(edits('\u2764\ufe0f\u845b\u{e0100}1\ufe0f\u20e3', ''), [back, back, back])
})
