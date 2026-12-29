const FIELD_AT = 120  // px under the box's top, where a field being typed in is put
const AIR = 8

// How far to move the picture up so that the field is in sight. All in our px:
// `field` from the page's top, `box` the room for the picture, `page` the page's height.
export function shiftFor({ field, box, page, typing }) {
  const bottom = field.y + field.h
  if (!typing && bottom + AIR <= box) return 0
  const want = Math.max(typing ? field.y - FIELD_AT : 0, bottom + AIR - box)
  return Math.min(Math.max(want, 0), Math.max(page - box, 0))
}

// The sub-domains as shown: cut at the start until `fits` says the address does.
export function cutStart(before, fits) {
  for (let cut = 0; cut <= before.length; cut++) {
    const rest = before.slice(cut)
    const shown = cut ? '…' + (rest === '.' ? '' : rest) : rest
    if (fits(shown)) return shown
  }
  // The site's own name matters more than the mark of the cut.
  return ''
}
