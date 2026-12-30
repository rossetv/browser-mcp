package wire

import "net/http"

// ToHand is the client for what hand serves. It follows no redirect, as hand gives
// none, and a Chrome that got out of its bounds could send the gate anywhere with one.
var ToHand = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// MaxState is the longest State that is read from hand, in bytes.
const MaxState = 4 << 20
