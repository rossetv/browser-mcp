package view

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"browser-mcp/internal/wire"
)

const (
	// The screen has two of its pixels to each CSS px.
	scale = 2
	// The screen as hand starts it, in its own pixels.
	startW, startH = 1000, 1800
	// width is the page's width in CSS px, the narrowest Chrome goes.
	width = 500
	// A page no higher than 150 lies whole in the box of a phone held sideways, less its bars and a strip.
	minHeight, maxHeight = 150, 2000
	// notch is the distance in CSS px that one click of the wheel scrolls.
	notch = 120
	// maxScroll bounds what one message can ask for.
	maxScroll = 50 * notch
	// maxPress is the longest that a finger or a key is waited for, in ms: after as long,
	// the page takes a finger that is still for a drag.
	maxPress = 500
	// settle is how long what was sent to the screen may take to the page: up to 92 ms was seen on
	// a machine with no processor to spare.
	settle = 150 * time.Millisecond
)

// The pointer's buttons as RFB's mask has them.
const (
	buttonLeft = 1 << iota
	_
	_
	wheelUp
	wheelDown
	wheelLeft
	wheelRight
)

const keyShift = 0xffe1

var keys = map[string]uint32{
	wire.KeyEnter:      0xff0d,
	wire.KeyBackspace:  0xff08,
	wire.KeyTab:        0xff09,
	wire.KeyEscape:     0xff1b,
	wire.KeyArrowLeft:  0xff51,
	wire.KeyArrowRight: 0xff53,
}

// shifted are the signs that need Shift: without it Xvnc leaves Caps Lock on.
const shifted = "ABCDEFGHIJKLMNOPQRSTUVWXYZ~!@#$%^&*()_+{}|:\"<>?"

// plain are the signs of the same keys without it.
const plain = "abcdefghijklmnopqrstuvwxyz`1234567890-=[]\\;',./"

var errOutside = errors.New("view: outside the page")

// ErrNotReady says that it is not yet known how high Chrome's bars are.
var ErrNotReady = errors.New("view: the browser is not ready")

// Input is the person's way into the browser. It asks for no picture, and keeps
// and logs nothing of what is typed.
type Input struct {
	hand string

	mu   sync.Mutex
	conn io.ReadWriteCloser
	// w and h are the screen's size in its own pixels.
	w, h int
	// held says the left button is down, at x and y, and since when.
	held  bool
	x, y  int
	since time.Time
	// keys are the keys that are down, and shift says that Shift is.
	keys  []*key
	shift bool
	// sent is when the screen was last sent something.
	sent time.Time
	// owedX and owedY are what has been scrolled that does not yet make a click.
	owedX, owedY float64
}

// accented are the letters and signs beyond ASCII that the keyboard has a key for. For any
// other Xvnc changes its keyboard as it goes, and what is typed meanwhile is lost or swapped.
const accented = "áàäåæçéèëíìïñóòöøßúùüýÿÁÀÄÅÆÇÉÈËÍÌÏÑÓÒÖØÚÙÜÝ£¿¡"

// key is a key that is down until its lift comes, or maxPress has passed.
type key struct {
	press int
	sym   uint32
	since time.Time
	end   *time.Timer
}

// Dial connects to the screen through hand, whose address is such as "http://browser:7000".
func Dial(ctx context.Context, hand string) (*Input, error) {
	ws, res, err := websocket.Dial(ctx, hand+"/rfb", &websocket.DialOptions{HTTPClient: wire.ToHand})
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("view: screen: %w", err)
	}
	in := &Input{hand: hand, conn: websocket.NetConn(context.Background(), ws, websocket.MessageBinary)}
	stop := context.AfterFunc(ctx, func() { _ = in.conn.Close() })
	err = in.handshake()
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = in.conn.Close()
		return nil, fmt.Errorf("view: screen: %w", err)
	}
	go func() {
		// Nothing the server says is needed, but left unread it would stall the screen.
		_, _ = io.Copy(io.Discard, in.conn)
		_ = in.conn.Close()
	}()
	return in, nil
}

func (in *Input) handshake() error {
	var err error
	read := func(n int) []byte {
		b := make([]byte, n)
		if err == nil {
			_, err = io.ReadFull(in.conn, b)
		}
		return b
	}
	write := func(b []byte) {
		if err == nil {
			_, err = in.conn.Write(b)
		}
	}
	read(len(version))
	write([]byte(version))
	types := read(int(read(1)[0]))
	if err == nil && bytes.IndexByte(types, securityNone) < 0 {
		return errors.New("the server asks for a password")
	}
	write([]byte{securityNone})
	if binary.BigEndian.Uint32(read(4)) != 0 && err == nil {
		return errors.New("the server refused")
	}
	write([]byte{1}) // shared
	init := read(24)
	in.w, in.h = int(binary.BigEndian.Uint16(init)), int(binary.BigEndian.Uint16(init[2:]))
	name := binary.BigEndian.Uint32(init[20:])
	if err == nil && name > 4096 {
		return errors.New("the server's name is too long")
	}
	read(int(name))
	return err
}

// Size makes the screen as high as a picture box of boxW by boxH asks, and gives
// the size of the page in CSS px. It gives ErrNotReady while the bars are unknown.
func (in *Input) Size(ctx context.Context, boxW, boxH int) (wire.Screen, error) {
	if boxW <= 0 || boxH <= 0 {
		return wire.Screen{}, errors.New("view: no size")
	}
	bars, err := in.bars(ctx)
	if err != nil {
		return wire.Screen{}, err
	}
	height := math.Round(width * float64(boxH) / float64(boxW))
	page := wire.Screen{W: width, H: int(min(max(height, minHeight), maxHeight))}
	if err := in.resize(page.W*scale, (page.H+bars)*scale); err != nil {
		return wire.Screen{}, err
	}
	return page, nil
}

// Restore sets the screen the browser starts with, and gives the page's size on
// it. The screen is set even while the bars are unknown.
func (in *Input) Restore(ctx context.Context) (wire.Screen, error) {
	if err := in.resize(startW, startH); err != nil {
		return wire.Screen{}, err
	}
	bars, _ := in.bars(ctx) // only the figure given depends on them
	return wire.Screen{W: width, H: startH/scale - bars}, nil
}

// resize asks for a screen of w by h of its own pixels.
func (in *Input) resize(width, height int) error {
	w, h := uint16(width), uint16(height)
	// Xvnc 1.15.0 crashes on SetDesktopSize from a client that has not offered
	// ExtendedDesktopSize (-308).
	msg := []byte{msgEncodings, 0, 0, 1, 0xff, 0xff, 0xfe, 0xcc, msgDesktopSize, 0}
	msg = binary.BigEndian.AppendUint16(msg, w)
	msg = binary.BigEndian.AppendUint16(msg, h)
	msg = append(msg, 1, 0)       // one screen
	msg = append(msg, 0, 0, 0, 0) // its id
	msg = append(msg, 0, 0, 0, 0) // its place
	msg = binary.BigEndian.AppendUint16(msg, w)
	msg = binary.BigEndian.AppendUint16(msg, h)
	msg = append(msg, 0, 0, 0, 0) // flags

	in.mu.Lock()
	defer in.mu.Unlock()
	if _, err := in.conn.Write(msg); err != nil {
		return fmt.Errorf("view: screen: %w", err)
	}
	in.w, in.h = int(w), int(h)
	return nil
}

// Do carries out one tap, scroll, down, move, up, text, key or lift of the page, and for
// Back puts the pointer out of the way. No error holds what was typed. While the
// bars are unknown, what needs a place on the page gives ErrNotReady.
func (in *Input) Do(ctx context.Context, m wire.PageMessage) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	switch m.T {
	case wire.Back:
		// Into Chrome's bars, which the picture leaves out: left where it last tapped,
		// the pointer may lie on a link of the page gone back to, whose address Chrome then shows.
		return in.pointer(0, 0, 0)
	case wire.Tap:
		in.owedX, in.owedY = 0, 0
		x, y, err := in.point(ctx, m)
		if err != nil {
			return err
		}
		if err := in.pointer(x, y, 0, buttonLeft); err != nil {
			return err
		}
		return in.release(ctx, x, y, m.MS)
	case wire.Down:
		x, y, err := in.point(ctx, m)
		if err != nil {
			return err
		}
		return in.pointer(x, y, 0, buttonLeft)
	case wire.Move:
		if !in.held {
			return nil
		}
		x, y, err := in.point(ctx, m)
		if err != nil {
			return err
		}
		return in.pointer(x, y, buttonLeft)
	case wire.Up:
		if !in.held {
			return nil
		}
		// The button is let go whatever the point is like.
		x, y, err := in.point(ctx, m)
		if err != nil {
			x, y = in.x, in.y
		}
		return in.release(ctx, x, y, m.MS)
	case wire.Scroll:
		return in.scroll(ctx, m)
	case wire.Text:
		return in.text(ctx, m.S, m.Press)
	case wire.Key:
		sym, ok := keys[m.K]
		if !ok {
			return errors.New("view: unknown key")
		}
		return in.send(in.stroke(nil, sym, m.Press))
	case wire.Lift:
		up := in.lift(nil, func(k *key) bool {
			if k.press != m.Press {
				return false
			}
			wait := left(k.since, m.MS)
			if wait > 0 {
				k.end.Reset(wait)
			}
			return wait <= 0
		})
		if len(up) == 0 {
			return nil
		}
		return in.send(up)
	}
	return errors.New("view: not a touch or a key")
}

// Close lets go of the button and the keys that are down, and closes the connection.
func (in *Input) Close() error {
	in.mu.Lock()
	defer in.mu.Unlock()
	var err error
	if in.held {
		err = in.pointer(in.x, in.y, 0)
	}
	if up := in.lift(nil, func(*key) bool { return true }); len(up) > 0 {
		err = errors.Join(err, in.send(up))
	}
	return errors.Join(err, in.conn.Close())
}

// point turns the page's CSS px into the screen's pixels, below Chrome's bars.
func (in *Input) point(ctx context.Context, m wire.PageMessage) (x, y int, err error) {
	bars, err := in.bars(ctx)
	if err != nil {
		return 0, 0, err
	}
	// The far edge counts as inside: the page rounds to whole px.
	if !(m.X >= 0 && m.Y >= 0 && m.X <= float64(in.w)/scale && m.Y <= float64(in.h)/scale-float64(bars)) {
		return 0, 0, errOutside
	}
	x = min(int(math.Round(m.X*scale)), in.w-1)
	y = min(int(math.Round((m.Y+float64(bars))*scale)), in.h-1)
	return x, y, nil
}

// pointer puts the pointer at x and y with each mask of buttons in turn.
func (in *Input) pointer(x, y int, masks ...byte) error {
	var msg []byte
	for _, mask := range masks {
		msg = append(msg, msgPointer, mask)
		msg = binary.BigEndian.AppendUint16(msg, uint16(x))
		msg = binary.BigEndian.AppendUint16(msg, uint16(y))
		held := mask&buttonLeft != 0
		if held && !in.held {
			in.since = time.Now()
		}
		in.held = held
	}
	in.x, in.y = x, y
	return in.send(msg)
}

// left is how long a press that began at since still lasts, if it is to last ms in all.
func left(since time.Time, ms int) time.Duration {
	return time.Duration(min(max(ms, 0), maxPress))*time.Millisecond - time.Since(since)
}

// release lets go of the button at x and y once it was down as long as the finger, or
// at once if ctx ends.
func (in *Input) release(ctx context.Context, x, y, ms int) error {
	if wait := left(in.since, ms); wait > 0 {
		if x != in.x || y != in.y {
			if err := in.pointer(x, y, buttonLeft); err != nil {
				return err
			}
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
	}
	return in.pointer(x, y, 0)
}

func (in *Input) scroll(ctx context.Context, m wire.PageMessage) error {
	x, y, err := in.point(ctx, m)
	if err != nil {
		return err
	}
	across := clicks(&in.owedX, m.DX)
	down := clicks(&in.owedY, m.DY)
	var masks []byte
	wheel := func(n int, back, on byte) {
		button := on
		if n < 0 {
			button, n = back, -n
		}
		for range n {
			masks = append(masks, button, 0)
		}
	}
	wheel(across, wheelLeft, wheelRight)
	wheel(down, wheelUp, wheelDown)
	if len(masks) == 0 {
		return nil
	}
	return in.pointer(x, y, append([]byte{0}, masks...)...)
}

// clicks adds delta to what is owed and takes the whole clicks out of it. A turn
// of direction forgets what was owed the other way.
func clicks(owed *float64, delta float64) int {
	delta = min(max(delta, -maxScroll), maxScroll)
	if delta*(*owed) < 0 {
		*owed = 0
	}
	*owed += delta
	n := int(*owed / notch)
	*owed -= float64(n * notch)
	return n
}

// text types s and presses neither Enter nor Tab: those are keys. A text with a
// line break or a tab goes whole into the focused field instead, as does one with a
// character that has no key. The key of a single letter stays down until its lift, if
// press numbers it. Other text is typed too, however long: put in whole, it loses all but
// one letter in a row of one-letter boxes, and nothing tells.
func (in *Input) text(ctx context.Context, s string, press int) error {
	if strings.ContainsAny(s, "\r\n\t") ||
		strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf && !isAccented(uint32(r)) }) {
		return in.insert(ctx, s)
	}
	if utf8.RuneCountInString(s) != 1 {
		press = 0
	}
	var msg []byte
	for _, r := range s {
		if r >= ' ' && r != 0x7f {
			msg = in.stroke(msg, uint32(r), press)
		}
	}
	return in.send(msg)
}

// stroke presses the key of sym, with Shift where it needs it, and lets it go too
// unless press numbers it.
func (in *Input) stroke(msg []byte, sym uint32, press int) []byte {
	// Pressed anew, or for another of its signs, a key must first come up. Which key an
	// accented letter shares is the layout's affair.
	msg = in.lift(msg, func(k *key) bool {
		return unshifted(k.sym) == unshifted(sym) || isAccented(k.sym) || isAccented(sym)
	})
	if needs := unshifted(sym) != sym; needs != in.shift {
		msg = appendKey(msg, keyShift, needs)
		in.shift = needs
	}
	msg = appendKey(msg, sym, true)
	k := &key{press: press, sym: sym, since: time.Now()}
	is := func(other *key) bool { return other == k }
	k.end = time.AfterFunc(maxPress*time.Millisecond, func() {
		in.mu.Lock()
		defer in.mu.Unlock()
		if up := in.lift(nil, is); len(up) > 0 {
			_ = in.send(up) // a dead connection shows at the next message
		}
	})
	in.keys = append(in.keys, k)
	if press == 0 {
		msg = in.lift(msg, is)
	}
	return msg
}

// lift lets go of the keys that are meant, and of Shift once none that needs it is down.
func (in *Input) lift(msg []byte, meant func(*key) bool) []byte {
	in.keys = slices.DeleteFunc(in.keys, func(k *key) bool {
		if !meant(k) {
			return false
		}
		k.end.Stop()
		msg = appendKey(msg, k.sym, false)
		return true
	})
	if in.shift && !slices.ContainsFunc(in.keys, func(k *key) bool { return unshifted(k.sym) != k.sym }) {
		msg = appendKey(msg, keyShift, false)
		in.shift = false
	}
	return msg
}

func isAccented(sym uint32) bool { return strings.ContainsRune(accented, rune(sym)) }

// unshifted is the sign that the key of sym has without Shift.
func unshifted(sym uint32) uint32 {
	if i := strings.IndexRune(shifted, rune(sym)); i >= 0 {
		return uint32(plain[i])
	}
	return sym
}

func appendKey(msg []byte, sym uint32, down bool) []byte {
	var d byte
	if down {
		d = 1
	}
	return binary.BigEndian.AppendUint32(append(msg, msgKey, d, 0, 0), sym)
}

func (in *Input) send(msg []byte) error {
	in.sent = time.Now()
	if _, err := in.conn.Write(msg); err != nil {
		return fmt.Errorf("view: screen: %w", err)
	}
	return nil
}

// bars asks hand how high Chrome's bars are now: a pop-up's are not a tab's.
// With no page, 0 means unknown; a full-screen page has 0 and a page.
func (in *Input) bars(ctx context.Context) (int, error) {
	var state wire.State
	res, err := in.call(ctx, http.MethodGet, "/state", nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("view: state: status %d", res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, wire.MaxState)).Decode(&state); err != nil {
		return 0, fmt.Errorf("view: state: %w", err)
	}
	if state.Page == nil && state.Bars == 0 {
		return 0, ErrNotReady
	}
	return state.Bars, nil
}

// insert puts s into the focused field. It goes another way than keys and taps do, so
// that without a wait it could overtake them.
func (in *Input) insert(ctx context.Context, s string) error {
	select {
	case <-time.After(settle - time.Since(in.sent)):
	case <-ctx.Done():
		return ctx.Err()
	}
	body, err := json.Marshal(wire.InsertRequest{S: s})
	if err != nil {
		return errors.New("view: insert: cannot encode")
	}
	res, err := in.call(ctx, http.MethodPost, "/insert", bytes.NewReader(body))
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("view: insert: status %d", res.StatusCode)
	}
	return nil
}

func (in *Input) call(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, in.hand+path, body)
	if err != nil {
		return nil, fmt.Errorf("view: %w", err)
	}
	res, err := wire.ToHand.Do(req)
	if err != nil {
		return nil, fmt.Errorf("view: %w", err)
	}
	return res, nil
}
