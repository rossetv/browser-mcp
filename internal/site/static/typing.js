const letters = new Intl.Segmenter()
const split = s => Array.from(letters.segment(s), part => part.segment)

// What the browser must be sent for its field to follow ours from `was` to `now`.
export function edits(was, now) {
  const a = split(was), b = split(now)
  let same = 0
  while (same < a.length && same < b.length && a[same] === b[same]) same++
  const out = a.slice(same).map(() => ({ t: 'key', k: 'Backspace' }))
  const added = b.slice(same).join('')
  if (added) out.push({ t: 'text', s: added })
  return out
}

// The attributes of our field for the one in the browser.
export function keyboardFor({ kind, code }) {
  const autocomplete = code ? 'one-time-code' : { password: 'current-password', email: 'username' }[kind] || 'off'
  const prose = kind === 'text' || kind === 'lines' || kind === 'search'
  const type = ['password', 'email', 'tel', 'search'].includes(kind) ? kind : 'text'
  // A number field reads as empty while "1." is half typed, so it is a text field with a number keyboard.
  const inputmode = { email: 'email', tel: 'tel', number: 'decimal', search: 'search', url: 'url' }[kind] || (code ? 'numeric' : 'text')
  return {
    type,
    inputmode,
    autocomplete,
    autocapitalize: kind === 'lines' ? 'sentences' : 'off',
    autocorrect: prose && !code ? 'on' : 'off',
    spellcheck: kind === 'lines' ? 'true' : 'false',
    enterkeyhint: kind === 'lines' ? 'enter' : kind === 'search' ? 'search' : 'go',
  }
}
