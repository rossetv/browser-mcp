package view

import (
	"bytes"
	"io"
	"net"
	"slices"
	"testing"
)

var (
	opening     = append([]byte(version), securityNone, 1)
	pixelFormat = []byte{0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 0, 8, 16, 0, 0, 0}
	update      = []byte{3, 1, 0, 0, 0, 0, 3, 232, 7, 182}
	continuous  = []byte{150, 1, 0, 0, 0, 0, 3, 232, 7, 182}
	fence       = []byte{248, 0, 0, 0, 0, 0, 0, 1, 2, 'h', 'i'}
	// Tight, ExtendedDesktopSize, VMware cursor, quality 6.
	encodingList = []byte{2, 0, 0, 4, 0, 0, 0, 7, 0xff, 0xff, 0xfe, 0xcc, 'W', 'M', 'V', 'd', 0xff, 0xff, 0xff, 0xe6}

	keyPress = []byte{4, 1, 0, 0, 0, 0, 0, 'x'}
	click    = []byte{5, 1, 0, 10, 0, 10}
	paste    = []byte{6, 0, 0, 0, 0, 0, 0, 2, 'h', 'i'}
	// The extended clipboard marks itself with a negative length, here -4.
	extendedPaste = []byte{6, 0, 0, 0, 0xff, 0xff, 0xff, 0xfc, 1, 0, 0, 1}
	resize        = []byte{251, 0, 1, 0, 1, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 0, 0}
)

// through sends sent to a picture's socket, chunk bytes at a time, and gives
// what reached the screen and how Picture ended.
func through(t *testing.T, chunk int, sent []byte) ([]byte, error) {
	t.Helper()
	page, client := net.Pipe()
	screen, rfb := net.Pipe()
	ended := make(chan error, 1)
	go func() { ended <- Picture(client, rfb) }()
	go func() {
		for part := range slices.Chunk(sent, chunk) {
			if _, err := page.Write(part); err != nil {
				break
			}
		}
		_ = page.Close()
	}()
	got, err := io.ReadAll(screen)
	if err != nil {
		t.Fatal(err)
	}
	return got, <-ended
}

func TestPictureNeverTypesOrClicks(t *testing.T) {
	sent := slices.Concat(opening, pixelFormat, keyPress, encodingList, click, update, paste,
		continuous, extendedPaste, fence, resize, keyPress, update)
	want := slices.Concat(opening, pixelFormat, encodingList, update, continuous, fence, update)
	// One byte at a time is a message split over frames; all at once is many in one.
	for _, chunk := range []int{1, len(sent)} {
		got, err := through(t, chunk, sent)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("chunks of %d: screen got %v, %v; want %v", chunk, got, err, want)
		}
	}
}

func TestPictureEndsOnWhatItDoesNotKnow(t *testing.T) {
	for name, c := range map[string]struct{ sent, passed []byte }{
		// Below 3.7 the client sends no security type, and every message after would be misread.
		"an older version":     {[]byte("RFB 003.003\n\x01"), nil},
		"another security":     {append([]byte(version), 2), []byte(version)},
		"an extended key":      {slices.Concat(opening, []byte{255, 0, 0, 1, 0, 0, 0, 'x', 0, 0, 0, 1}), opening},
		"a power order":        {slices.Concat(opening, []byte{250, 0, 1, 2}), opening},
		"an overlong fence":    {slices.Concat(opening, []byte{248, 0, 0, 0, 0, 0, 0, 0, 65}), opening},
		"an endless clipboard": {slices.Concat(opening, []byte{6, 0, 0, 0, 0x7f, 0, 0, 0}), opening},
	} {
		got, err := through(t, 1, append(c.sent, update...))
		if err == nil || !bytes.Equal(got, c.passed) {
			t.Errorf("%s: screen got %v, %v; want %v and an error", name, got, err, c.passed)
		}
	}
}

func TestPictureOffersOnlyTheViewersEncodings(t *testing.T) {
	got, err := through(t, 3, slices.Concat(opening, []byte{2, 0, 0, 3, 0, 0, 0, 99, 0, 0, 0, 7, 0xff, 0xff, 0xff, 0}))
	want := slices.Concat(opening, []byte{2, 0, 0, 2, 0, 0, 0, 7, 0xff, 0xff, 0xff, 0})
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("screen got %v, %v; want %v", got, err, want)
	}
}

func TestPictureShowsWhatTheScreenSends(t *testing.T) {
	page, client := net.Pipe()
	screen, rfb := net.Pipe()
	go func() { _ = Picture(client, rfb) }()
	go func() {
		_, _ = screen.Write([]byte(version))
		_ = screen.Close()
	}()
	got, err := io.ReadAll(page)
	if err != nil || string(got) != version {
		t.Fatalf("page got %q, %v", got, err)
	}
}
