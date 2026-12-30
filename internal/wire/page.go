package wire

// The t of a message from the page to the gate.
const (
	Hello  = "hello"
	Take   = "take"
	Give   = "give"
	Close  = "close"
	Back   = "back"
	Lock   = "lock"
	Unlock = "unlock"
	Tap    = "tap"
	Scroll = "scroll"
	Down   = "down"
	Move   = "move"
	Up     = "up"
	Text   = "text"
	Key    = "key"
	// Lift ends the press that a text or a key began.
	Lift = "lift"
)

// The k of a key message.
const (
	KeyEnter      = "Enter"
	KeyBackspace  = "Backspace"
	KeyTab        = "Tab"
	KeyEscape     = "Escape"
	KeyArrowLeft  = "ArrowLeft"
	KeyArrowRight = "ArrowRight"
)

// PageMessage is any message from the page to the gate; T says which fields count.
type PageMessage struct {
	T string `json:"t"`

	// hello: Page is the page's own random id, Ask the id from Claude's link,
	// W and H the size of the picture's box.
	Page string `json:"page,omitempty"`
	Ask  string `json:"ask,omitempty"`
	W    int    `json:"w,omitempty"`
	H    int    `json:"h,omitempty"`

	// take: the address to open, if any.
	URL string `json:"url,omitempty"`

	// tap, scroll, down, move, up: CSS px of the page; DX and DY for scroll alone.
	X  float64 `json:"x,omitempty"`
	Y  float64 `json:"y,omitempty"`
	DX float64 `json:"dx,omitempty"`
	DY float64 `json:"dy,omitempty"`

	S string `json:"s,omitempty"` // text
	K string `json:"k,omitempty"` // key

	// Press numbers the key that is down on the keyboard while a text of one letter
	// or a key is sent; the lift that follows names it. 0 when no key is known.
	Press int `json:"press,omitempty"`
	// MS goes with tap, up and lift: how many ms the finger or the key was down.
	MS int `json:"ms,omitempty"`

	// N is the message's running number, which the gate answers once it has read it.
	N int `json:"n,omitempty"`
}

// The t of a message from the gate to the page.
const (
	StateType = "state"
	GivenType = "given"
	AckType   = "ack"
)

// Holder is who has control.
type Holder string

// The holders.
const (
	HolderClaude Holder = "claude"
	HolderPerson Holder = "person"
	HolderLocked Holder = "locked"
)

// PageState is the gate's state message.
type PageState struct {
	T      string `json:"t"`
	Holder Holder `json:"holder"`
	// Mine says this page has control.
	Mine bool `json:"mine"`
	// Failed says the last take or lock did not work.
	Failed   bool   `json:"failed"`
	Chrome   Chrome `json:"chrome"`
	Outdated bool   `json:"outdated"`
	// Address is nil when the page in front is not known.
	Address *Address `json:"address"`
	Popup   bool     `json:"popup"`
	// Back says the page in front has a page before it; said only to the page in control.
	Back bool `json:"back,omitempty"`
	// Adds are the sites, not added yet, that a hand-back would add now.
	Adds    []string `json:"adds"`
	Bars    int      `json:"bars"`
	Screen  Screen   `json:"screen"`
	Focused *Focused `json:"focused"`
	Clean   bool     `json:"clean"`
}

// Address is an address cut for showing, its host in ASCII: the sub-domains,
// the registrable domain and the port.
type Address struct {
	Before string `json:"before"`
	Site   string `json:"site"`
	After  string `json:"after"`
	Secure bool   `json:"secure"`
}

// Screen is the size of the page in CSS px.
type Screen struct {
	W int `json:"w"`
	H int `json:"h"`
}

// Given is the gate's message after a hand-back, with the page that was left.
type Given struct {
	T       string   `json:"t"`
	Address *Address `json:"address"`
}

// Ack is the gate's answer to the page's message N: that it arrived, no more.
type Ack struct {
	T string `json:"t"`
	N int    `json:"n"`
}
