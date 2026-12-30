// Package wire holds what the gate, hand and the person's page say to each other.
package wire

import "time"

// HandHost is the one Host that hand answers to.
const HandHost = "browser:7000"

// Chrome is how far Chrome has got.
type Chrome string

// The states of Chrome.
const (
	ChromeGetting  Chrome = "getting"
	ChromeStarting Chrome = "starting"
	ChromeUp       Chrome = "up"
	ChromeDown     Chrome = "down"
	// ChromeAsleep is while nobody needs Chrome, so that neither it nor its screen runs.
	ChromeAsleep Chrome = "asleep"
)

// State is what hand answers to GET /state and sends on GET /events.
type State struct {
	Chrome  Chrome `json:"chrome"`
	Version string `json:"version"`
	Newest  string `json:"newest"`
	// Checked is when Chrome's version was last checked with success, zero if never.
	Checked time.Time `json:"checked"`
	// Page is nil whenever it is not known which page is in front.
	Page *Page `json:"page"`
	// Bars is the height of Chrome's own bars in CSS px.
	Bars    int      `json:"bars"`
	Focused *Focused `json:"focused"`
}

// Page is the page in front.
type Page struct {
	URL string `json:"url"`
	// Popup is true for a pop-up, and for a tab opened from another page.
	Popup bool `json:"popup"`
	// Window is true for a pop-up alone, which has a window of its own.
	Window bool `json:"window"`
	// Target is DevTools' name for its tab, "" when not known.
	Target string `json:"target"`
	// Loaded is false when Chrome shows an error page of its own in place of
	// URL, as for a bad certificate, and when that cannot be told.
	Loaded bool `json:"loaded"`
	// Back is true where the tab may have a page to go back to.
	Back bool `json:"back,omitempty"`
}

// Kind is the sort of field that has the focus.
type Kind string

// The kinds of field.
const (
	KindText     Kind = "text"
	KindEmail    Kind = "email"
	KindPassword Kind = "password"
	KindTel      Kind = "tel"
	KindNumber   Kind = "number"
	KindSearch   Kind = "search"
	KindURL      Kind = "url"
	KindLines    Kind = "lines"
)

// Focused is the field that has the focus. It never carries the field's value.
type Focused struct {
	Kind Kind `json:"kind"`
	// Code says the site asks for a one-time code.
	Code bool `json:"code"`
	// ID changes when another field has the focus, and means nothing else.
	ID int `json:"id"`
	// Rect is nil for a field inside a frame.
	*Rect
}

// Rect is in CSS px of the page.
type Rect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// ClaudeRequest is the body of POST /claude: whether Claude may reach Chrome.
type ClaudeRequest struct {
	In bool `json:"in"`
}

// OpenRequest is the body of POST /open.
type OpenRequest struct {
	URL string `json:"url"`
	// Target is the tab to show in place of URL, by DevTools' name, if it is
	// still there and on Site, a registrable domain. Both may be "".
	Target string `json:"target,omitempty"`
	Site   string `json:"site,omitempty"`
}

// InsertRequest is the body of POST /insert: text for the focused field.
type InsertRequest struct {
	S string `json:"s"`
}
