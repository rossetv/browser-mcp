const FIRST = 500, LONGEST = 5000, SILENT = 25000

// The connection for messages. It comes back by itself, and `hello` is always first on it.
// What is sent while it is down is dropped, never kept.
export function createLink({ url, hello, receive, lost, Socket = WebSocket, later = setTimeout, stop = clearTimeout }) {
  let socket = null, silence = null, wait = FIRST, done = false

  function connect() {
    const mine = socket = new Socket(url)
    // A dead connection can take minutes to report its close, so none is waited for.
    const drop = () => {
      stop(silence)
      mine.onopen = mine.onmessage = mine.onclose = null
      mine.close()
      if (done) return
      lost()
      later(connect, wait)
      wait = Math.min(wait * 2, LONGEST)
    }
    // The other end speaks at least every 10 s, so a long silence means nobody is there.
    const listen = () => {
      stop(silence)
      silence = later(drop, SILENT)
    }
    mine.onopen = () => {
      wait = FIRST
      mine.send(JSON.stringify({ t: 'hello', ...hello() }))
    }
    mine.onmessage = e => {
      listen()
      receive(JSON.parse(e.data))
    }
    mine.onclose = drop
    listen()
  }
  connect()

  return {
    send(message) {
      if (socket.readyState === 1) socket.send(JSON.stringify(message))
    },
    end() {
      done = true
      stop(silence)
      socket.close()
    },
  }
}
