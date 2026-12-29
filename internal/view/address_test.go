package view

import (
	"testing"

	"browser-mcp/internal/wire"
)

func TestAddress(t *testing.T) {
	for raw, want := range map[string]*wire.Address{
		"https://www.harbourstays.example/rooms?q=1":              {Before: "www.", Site: "harbourstays.example", Secure: true},
		"https://a.b.example.co.uk/":                              {Before: "a.b.", Site: "example.co.uk", Secure: true},
		"https://co.uk/":                                          {Site: "co.uk", Secure: true},
		"http://Sam.Example.com:8443/%zz":                         {Before: "sam.", Site: "example.com", After: ":8443"},
		"https://www.xn--bcher-kva.example/":                      {Before: "www.", Site: "xn--bcher-kva.example", Secure: true},
		"https://harbourstays.example@evil.example/":              {Site: "evil.example", Secure: true},
		`https://evil.example\@harbourstays.example/`:             {Site: "evil.example", Secure: true},
		"https://harbourstays.example.account-check.example.com.": {Before: "harbourstays.example.account-check.", Site: "example.com.", Secure: true},
		"http://192.0.2.7:8080/":                                  {Site: "192.0.2.7", After: ":8080"},
		"https://[2001:db8::1]/":                                  {Site: "[2001:db8::1]", Secure: true},
		"about:blank":                                             {Site: "about:blank"},
		"data:text/html,https://harbourstays.example/":            {Site: "data:"},
		"blob:https://harbourstays.example/1":                     {Site: "blob:"},
		// A look-alike that was not turned into punycode is not shown.
		"https://hаrbourstays.example/": nil,
		"https:///path":                 nil,
		"":                              nil,
	} {
		got := Address(raw)
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("Address(%q) = %+v; want %+v", raw, got, want)
		}
	}
}
