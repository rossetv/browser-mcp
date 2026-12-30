const FIRST = 500, LONGEST = 5000, SILENT = 25000
const ANSWER = 4000   // ms the gate has to answer what is sent, or longer on a line seen to be slow
const SLOWEST = 8     // characters a ms, the slowest a long text is expected to go

// The connection for messages. It comes back by itself, and `hello` is always first on it.
// `pause` lets it go until `resume`.
// Each message has a running number, which the gate answers. What is sent while the connection is
// down, or gets no answer, is never sent again: `lost` is told the kinds of what had none.
export function createLink({ url, hello, receive, lost, Socket = WebSocket, later = setTimeout, stop = clearTimeout, now = () => performance.now() }) {
  let socket = null, silence = null, wait = FIRST, done = false
  let paused = false, again = null
  let open = false, count = 0, drop = null
  let unanswered = [], overdue = null   // never what a message held, only its number, kind and time
  let trip = null                       // ms the slowest answer on this connection took

  function send(message) {
    const text = JSON.stringify({ ...message, n: ++count })
    unanswered.push({ n: count, t: message.t, at: now(), extra: text.length / SLOWEST })
    if (socket.readyState === 1) socket.send(text)
    expect()
  }

  // The hello has no limit but silence: until it is answered, nobody knows how slow the line is.
  function expect() {
    stop(overdue)
    if (trip === null || !unanswered.length) return
    const { at, extra } = unanswered[0]
    overdue = later(drop, at + Math.max(ANSWER, 3 * trip) + extra - now())
  }

  function answered(n) {
    while (unanswered.length && unanswered[0].n <= n) trip = Math.max(trip, now() - unanswered.shift().at)
    expect()
  }

  function connect() {
    const mine = socket = new Socket(url)
    unanswered = []
    trip = null
    // A dead connection can take minutes to report its close, so none is waited for.
    drop = () => {
      stop(silence)
      stop(overdue)
      open = false
      mine.onopen = mine.onmessage = mine.onclose = null
      mine.close()
      if (done) return
      lost(unanswered.map(message => message.t))
      again = later(connect, wait)
      wait = Math.min(wait * 2, LONGEST)
    }
    // The other end speaks at least every 10 s, so a long silence means nobody is there.
    const listen = () => {
      stop(silence)
      silence = later(drop, SILENT)
    }
    mine.onopen = () => {
      wait = FIRST
      open = true
      send({ t: 'hello', ...hello() })
    }
    mine.onmessage = e => {
      listen()
      const message = JSON.parse(e.data)
      if (message.t === 'ack') answered(message.n)
      else receive(message)
    }
    mine.onclose = drop
    listen()
  }
  function hush() {
    open = false
    stop(silence)
    stop(overdue)
    stop(again)
    socket.onopen = socket.onmessage = socket.onclose = null
    socket.close()
  }
  connect()

  return {
    send(message) {
      if (open) send(message)
    },
    end() {
      done = true
      hush()
    },
    pause() {
      paused = true
      hush()
    },
    resume() {
      if (!paused || done) return
      paused = false
      wait = FIRST
      connect()
    },
  }
}
