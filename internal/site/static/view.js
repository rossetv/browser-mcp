const bare = { screen: 'live', control: false, watch: false, lost: false, address: '', who: '', bad: false, give: false, off: true, entry: false, adds: [], second: false, prev: false, canBack: false }

// What the page shows, from the gate's last state. `pending` is a take or lock not yet answered.
export function view(state, connected, pending) {
  if (!state) return { ...bare, address: 'Connecting' }
  const mine = state.holder === 'person' && state.mine
  // The bar stays as it was, with everything off.
  if (!connected) {
    return { ...bare, lost: true, address: 'Connection lost', who: 'Trying again by itself.', give: mine, entry: state.holder !== 'person' }
  }
  if (state.holder === 'locked') {
    return { ...bare, screen: 'locked', who: state.failed ? 'The browser is still locked. Try again.' : '', bad: !!state.failed }
  }
  if (['getting', 'starting', 'down', 'asleep'].includes(state.chrome)) return { ...bare, screen: 'starting' }
  const claude = state.holder === 'claude'
  const taking = pending === 'take'
  const bad = claude && state.failed ? 'Claude still has control. Try again.'
    : claude && state.outdated ? 'Chrome has not been updated for a week.' : ''
  // "Claude can't see this" only once the gate has said this page is in control.
  const stuck = mine && state.failed
  const who = stuck ? 'You still have control. Try again.'
    : mine ? "Live. Claude can't see this."
    : taking ? 'Taking control.'
    : state.holder === 'person' ? 'In use on your other page.'
    : bad || (claude ? 'Live. Claude has control.' : '')
  const blank = claude && /^(about|chrome):/.test(state.address?.site || '')
  const second = mine && !!state.popup
  // Chrome's own pages have a scheme where a web page has its site.
  const empty = mine && !second && /^[a-z-]+:/.test(state.address?.site || '')
  const shared = { ...bare, off: !!pending, entry: claude || empty }
  // That screen has no button to try again with.
  if (claude && blank && !taking && !state.failed) return { ...shared, screen: 'nothing', who: bad, bad: !!bad }
  return {
    ...shared,
    control: mine,
    prev: mine,
    canBack: mine && !!state.back,
    watch: !mine,
    // Chrome's own address for a page that did not load says nothing to anybody.
    address: state.address?.site === 'chrome-error:' ? 'Page did not load'
      : empty || blank ? 'No page open' : state.address || 'Checking the address',
    who,
    bad: stuck || (!taking && !!bad),
    give: mine,
    second,
    adds: mine ? state.adds || [] : [],
  }
}

// The sites of a list, with what goes between them: a site at every even place.
export function joined(sites) {
  return sites.flatMap((site, i) => i ? [i === sites.length - 1 ? ' and ' : ', ', site] : [site])
}
