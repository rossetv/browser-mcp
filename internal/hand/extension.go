package hand

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"browser-mcp/internal/wire"
)

// extension is the one connection from the extension's native host.
type extension struct {
	conn    net.Conn
	pending map[int]chan bool // orders not answered yet; h.mu guards it
}

// Native is the program Chrome starts for the extension. It passes the
// messages between the two and hand, unchanged.
func Native(stdin io.Reader, stdout io.Writer) error {
	return native(wire.NativeSocket, stdin, stdout)
}

func native(socket string, stdin io.Reader, stdout io.Writer) error {
	c, err := net.Dial("unix", socket)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	done := make(chan error, 2)
	go func() { _, err := io.Copy(c, stdin); done <- err }()
	go func() { _, err := io.Copy(stdout, c); done <- err }()
	return <-done
}

func (h *hand) listenNative() (net.Listener, error) {
	if err := os.Remove(h.NativeSocket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.Listen("unix", h.NativeSocket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(h.NativeSocket, 0o600); err != nil {
		_ = l.Close()
		return nil, err
	}
	return l, nil
}

func (h *hand) acceptExtension(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		e := &extension{conn: c, pending: map[int]chan bool{}}
		h.mu.Lock()
		h.dropExtensionLocked()
		h.ext = e
		h.mu.Unlock()
		go h.readExtension(e)
	}
}

// dropExtensionLocked forgets what the extension said and fails its orders; h.mu is held.
func (h *hand) dropExtensionLocked() {
	if h.ext == nil {
		return
	}
	_ = h.ext.conn.Close()
	for _, c := range h.ext.pending {
		close(c)
	}
	h.ext = nil
	h.page, h.bars, h.focused = nil, 0, nil
	h.changedLocked()
}

func (h *hand) readExtension(e *extension) {
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.ext == e {
			h.dropExtensionLocked()
		}
	}()
	for {
		m, err := readMessage(e.conn)
		if err != nil {
			return
		}
		h.mu.Lock()
		if h.ext != e {
			h.mu.Unlock()
			return
		}
		switch m.T {
		case wire.NativeState:
			h.page, h.bars, h.focused = m.Page, m.Bars, m.Focused
			if h.page == nil {
				h.focused = nil
			}
			h.changedLocked()
		case wire.NativeDone:
			if c, ok := e.pending[m.ID]; ok {
				delete(e.pending, m.ID)
				c <- m.OK
			}
		}
		h.mu.Unlock()
	}
}

// readMessage reads one message as Chrome frames them: the length in the
// machine's byte order, then JSON.
func readMessage(r io.Reader) (wire.FromExtension, error) {
	var m wire.FromExtension
	var n uint32
	if err := binary.Read(r, binary.NativeEndian, &n); err != nil {
		return m, err
	}
	if n > 1<<20 {
		return m, errors.New("message too long")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return m, err
	}
	err := json.Unmarshal(b, &m)
	return m, err
}

// order sends one order to the extension and answers 204 when it worked, 409
// when the extension refused it, 503 when there is no answer.
func (h *hand) order(w http.ResponseWriter, r *http.Request, o wire.ToExtension) {
	answer := make(chan bool, 1)
	h.mu.Lock()
	e := h.ext
	if e != nil {
		h.orderID++
		o.ID = h.orderID
		e.pending[o.ID] = answer
	}
	h.mu.Unlock()
	if e == nil {
		http.Error(w, "no extension", http.StatusServiceUnavailable)
		return
	}
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(e.pending, o.ID)
	}()

	wait := time.NewTimer(h.orderWait)
	defer wait.Stop()
	b, err := json.Marshal(o)
	if err == nil {
		// One Write, so that two orders cannot interleave.
		frame := append(binary.NativeEndian.AppendUint32(nil, uint32(len(b))), b...)
		_ = e.conn.SetWriteDeadline(time.Now().Add(h.orderWait))
		_, err = e.conn.Write(frame)
	}
	if err != nil {
		// Half a message may be out, so the connection is of no more use.
		_ = e.conn.Close()
		http.Error(w, "no extension", http.StatusServiceUnavailable)
		return
	}
	select {
	case ok, open := <-answer:
		switch {
		case !open:
			http.Error(w, "no extension", http.StatusServiceUnavailable)
		case !ok:
			http.Error(w, "the extension refused", http.StatusConflict)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	case <-wait.C:
		http.Error(w, "no answer", http.StatusServiceUnavailable)
	case <-r.Context().Done():
	}
}
