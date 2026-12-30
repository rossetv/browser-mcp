const SLOP = 10        // px a finger may wander and still tap
const HOLD = 500       // ms still before it becomes a press, then a drag
const BATCH = 40       // ms between scroll messages
const FRAME = 16
const DECAY = 0.95     // of the coasting speed, each frame
const SLOWEST = 0.02   // px per ms

// Turns one finger on the picture into the page's messages.
// `toPage` maps a point of ours to the browser's page, `scale` is our px to one of its.
export function createTouch({ send, toPage, scale, now = () => performance.now(), later = setTimeout, stop = clearTimeout }) {
  let finger = null, holding = null, batch = null, coast = null
  let owed = { x: 0, y: 0 }, at = null

  const point = (t, p, more) => send({ t, ...toPage(p), ...more })
  const flush = () => {
    stop(batch)
    batch = null
    const k = scale()
    const dx = Math.trunc(owed.x / k), dy = Math.trunc(owed.y / k)
    if (!dx && !dy) return
    owed = { x: owed.x - dx * k, y: owed.y - dy * k }
    send({ t: 'scroll', ...at, dx, dy })
  }
  const scroll = (dx, dy) => {
    owed = { x: owed.x + dx, y: owed.y + dy }
    batch ??= later(flush, BATCH)
  }
  const halt = () => {
    stop(coast)
    coast = null
    flush()
  }
  const glide = (vx, vy) => {
    if (Math.hypot(vx, vy) < SLOWEST) return flush()
    coast = later(() => {
      scroll(vx * FRAME, vy * FRAME)
      glide(vx * DECAY, vy * DECAY)
    }, FRAME)
  }
  const end = () => {
    stop(holding)
    finger = null
  }

  return {
    held: () => !!finger,
    down(p) {
      // A second finger is nobody's gesture.
      if (finger) return this.cancel()
      halt()
      owed = { x: 0, y: 0 }
      at = toPage(p)
      finger = { id: p.id, start: p, last: p, since: now(), mode: 'still', trail: [{ ...p, at: now() }] }
      holding = later(() => {
        finger.mode = 'press'
        point('down', finger.start)
      }, HOLD)
    },
    move(p) {
      if (!finger || p.id !== finger.id) return
      if (finger.mode === 'press') point('move', p)
      else {
        if (finger.mode === 'still' && Math.hypot(p.x - finger.start.x, p.y - finger.start.y) < SLOP) return
        stop(holding)
        finger.mode = 'scroll'
        // The page follows the finger, so it scrolls the other way.
        scroll(finger.last.x - p.x, finger.last.y - p.y)
        finger.trail.push({ ...p, at: now() })
        while (finger.trail.length > 2 && now() - finger.trail[0].at > 100) finger.trail.shift()
      }
      finger.last = p
    },
    up(p) {
      if (!finger || p.id !== finger.id) return
      const { mode, start, since, trail } = finger
      const ms = Math.round(now() - since)
      end()
      if (mode === 'still') return point('tap', start, { ms })
      if (mode === 'press') return point('up', p, { ms })
      const from = trail[0], to = trail[trail.length - 1]
      const span = to.at - from.at
      // A finger that stopped before lifting does not fling.
      if (!span || now() - to.at > 100) return flush()
      glide((from.x - to.x) / span, (from.y - to.y) / span)
    },
    cancel() {
      if (finger?.mode === 'press') point('up', finger.last)
      end()
      halt()
    },
  }
}
