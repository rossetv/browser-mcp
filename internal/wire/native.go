package wire

// NativeHost is the name of hand's native messaging host, and NativeSocket where
// that host reaches hand.
const (
	NativeHost   = "browser_mcp"
	NativeSocket = "/run/browser-mcp/native.sock"
)

// The t of a native message: State and Done from the extension, the rest are
// hand's orders to it.
const (
	NativeState  = "state"
	NativeDone   = "done"
	NativeOpen   = "open"
	NativeClose  = "close"
	NativeBack   = "back"
	NativeInsert = "insert"
)

// FromExtension is any message from the extension; T says which fields count.
type FromExtension struct {
	T string `json:"t"`

	// state: always whole. Page is nil when Chrome's window is not in front.
	Page    *Page    `json:"page"`
	Bars    int      `json:"bars"`
	Focused *Focused `json:"focused"`

	// done: the order's id, and whether it worked.
	ID int  `json:"id"`
	OK bool `json:"ok"`
}

// ToExtension is an order. Ids go up by one.
type ToExtension struct {
	T      string `json:"t"`
	ID     int    `json:"id"`
	URL    string `json:"url,omitempty"`    // open
	Target string `json:"target,omitempty"` // open
	Site   string `json:"site,omitempty"`   // open
	S      string `json:"s,omitempty"`      // insert
}
