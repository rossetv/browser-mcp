// Package view is what passes between the person's page and the browser's screen:
// the picture out, the touches and the typing in.
package view

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// The messages of an RFB client that this package reads or writes.
const (
	msgPixelFormat       = 0
	msgEncodings         = 2
	msgUpdateRequest     = 3
	msgKey               = 4
	msgPointer           = 5
	msgCutText           = 6
	msgContinuousUpdates = 150
	msgFence             = 248
	msgDesktopSize       = 251
)

// Only this version makes the client choose the security type, which the parser counts on.
const version = "RFB 003.008\n"

const securityNone = 1

// The most a fence may carry, and the most clipboard that is read past before it is taken for noise.
const (
	maxFence   = 64
	maxCutText = 1 << 20
)

// Picture copies the screen from rfb to client and lets through from client only
// what asks for a picture. Keys, pointer, clipboard and resizing are dropped, and
// anything else ends it, so this connection can never type or click. It closes both.
func Picture(client, rfb io.ReadWriteCloser) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(client, rfb)
		_ = client.Close()
		_ = rfb.Close()
	}()
	err := filter(rfb, client)
	_ = client.Close()
	_ = rfb.Close()
	<-done
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// filter reads the client's side of the protocol and writes to w, a whole message
// at a time, what may pass.
func filter(w io.Writer, r io.Reader) error {
	var buf []byte
	// read appends the next n bytes of the message in hand.
	read := func(n int) error {
		at := len(buf)
		buf = append(buf, make([]byte, n)...)
		_, err := io.ReadFull(r, buf[at:])
		return err
	}
	pass := func() error {
		_, err := w.Write(buf)
		buf = buf[:0]
		return err
	}
	skip := func(n int64) error {
		buf = buf[:0]
		_, err := io.CopyN(io.Discard, r, n)
		return err
	}

	if err := read(len(version)); err != nil {
		return err
	}
	if string(buf) != version {
		return errors.New("view: unexpected protocol version")
	}
	if err := pass(); err != nil {
		return err
	}
	if err := read(1); err != nil {
		return err
	}
	if buf[0] != securityNone {
		return errors.New("view: unexpected security type")
	}
	if err := pass(); err != nil {
		return err
	}
	// ClientInit: a connection that is not shared would end the one that types.
	if err := read(1); err != nil {
		return err
	}
	buf[0] = 1
	if err := pass(); err != nil {
		return err
	}

	for {
		if err := read(1); err != nil {
			return err
		}
		var err error
		switch buf[0] {
		case msgPixelFormat:
			err = read(19)
		case msgUpdateRequest, msgContinuousUpdates:
			err = read(9)
		case msgEncodings:
			if err = read(3); err != nil {
				return err
			}
			n := int(binary.BigEndian.Uint16(buf[2:]))
			if err = read(4 * n); err != nil {
				return err
			}
			buf = keepEncodings(buf)
		case msgFence:
			if err = read(8); err != nil {
				return err
			}
			n := int(buf[8])
			if n > maxFence {
				return errors.New("view: fence too long")
			}
			err = read(n)
		case msgKey:
			err = skip(7)
		case msgPointer:
			err = skip(5)
		case msgCutText:
			if err = read(7); err != nil {
				return err
			}
			// A negative length marks the extended clipboard.
			n := int64(int32(binary.BigEndian.Uint32(buf[4:])))
			n = max(n, -n)
			if n > maxCutText {
				return errors.New("view: clipboard too long")
			}
			err = skip(n)
		case msgDesktopSize:
			if err = read(7); err != nil {
				return err
			}
			err = skip(16 * int64(buf[6]))
		default:
			return fmt.Errorf("view: unknown message %d", buf[0])
		}
		if err != nil {
			return err
		}
		if len(buf) > 0 {
			if err := pass(); err != nil {
				return err
			}
		}
	}
}

// keepEncodings cuts a SetEncodings message down to the encodings the viewer knows.
func keepEncodings(msg []byte) []byte {
	out := msg[:4]
	for at := 4; at < len(msg); at += 4 {
		if viewerEncoding(int32(binary.BigEndian.Uint32(msg[at:]))) {
			out = append(out, msg[at:at+4]...)
		}
	}
	binary.BigEndian.PutUint16(out[2:], uint16((len(out)-4)/4))
	return out
}

// viewerEncoding says whether noVNC 1.7.0 offers e.
func viewerEncoding(e int32) bool {
	switch e {
	case 0, 1, 2, 5, 6, 7, 16, 21, 50, -260, // pictures
		-223, -224, -239, -258, -261, -307, -308, -309, -312, -313, -316,
		0x574d5664, -0x3f5e1a32: // VMware cursor and extended clipboard
		return true
	}
	return (e >= -32 && e <= -23) || (e >= -256 && e <= -247) // quality and compression
}
