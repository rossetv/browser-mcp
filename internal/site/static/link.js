const FIRST = 500, LONGEST = 5000

// The connection for messages. It comes back by itself, and `hello` is always first on it.
// What is sent while it is down is dropped, never kept.
export function createLink({ url, hello, receive, lost, Socket = WebSocket, later = setTimeout }) {
  let socket = null, wait = FIRST, done = false

  function connect() {
    const mine = socket = new Socket(url)
    mine.onopen = () => {
      wait = FIRST
      mine.send(JSON.stringify({ t: 'hello', ...hello() }))
    }
    mine.onmessage = e => receive(JSON.parse(e.data))
    mine.onclose = () => {
      if (done) return
      lost()
      later(connect, wait)
      wait = Math.min(wait * 2, LONGEST)
    }
  }
  connect()

  return {
    send(message) {
      if (socket.readyState === 1) socket.send(JSON.stringify(message))
    },
    end() {
      done = true
      socket.close()
    },
  }
}
