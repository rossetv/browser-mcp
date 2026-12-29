// What the bar and the strips show, from the gate's last state.
export function view(state, connected) {
  if (!state) return { control: false, lost: false, address: 'Connecting', who: '', give: true, adds: [], second: false }
  const mine = state.holder === 'person' && state.mine
  if (!connected) {
    return { control: false, lost: true, address: 'Connection lost', who: 'Trying again by itself.', give: mine, adds: [], second: false }
  }
  // "Claude can't see this" only once the gate has said this page is in control.
  const who = mine ? "Live. Claude can't see this."
    : state.holder === 'claude' ? 'Live. Claude has control.'
    : state.holder === 'person' ? 'In use on your other page.' : ''
  const second = mine && !!state.popup
  return {
    control: mine,
    lost: false,
    address: state.address || 'Checking the address',
    who,
    give: mine,
    second,
    adds: mine && !second ? state.adds || [] : [],
  }
}

// The sites of a list, with what goes between them: a site at every even place.
export function joined(sites) {
  return sites.flatMap((site, i) => i ? [i === sites.length - 1 ? ' and ' : ', ', site] : [site])
}
