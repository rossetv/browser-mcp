package wire

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The page and the extension read these names without the Go types, so they are pinned as text.
func TestJSONNames(t *testing.T) {
	address := &Address{Before: "www.", Site: "harbourstays.example", After: ":8443", Secure: true}
	for name, c := range map[string]struct {
		value any
		json  string
	}{
		"state with nothing known": {
			&State{Chrome: ChromeGetting},
			`{"chrome":"getting","version":"","newest":"","checked":"0001-01-01T00:00:00Z","page":null,"bars":0,"focused":null}`,
		},
		"state with a page and a field": {
			&State{Chrome: ChromeUp, Version: "2", Newest: "3", Page: &Page{URL: "https://example.com/", Popup: true, Window: true, Target: "T1", Loaded: true}, Bars: 87,
				Focused: &Focused{Kind: KindTel, Code: true, ID: 5, Rect: &Rect{X: 0, Y: 2.5, W: 3, H: 4}}},
			`{"chrome":"up","version":"2","newest":"3","checked":"0001-01-01T00:00:00Z","page":{"url":"https://example.com/","popup":true,"window":true,"target":"T1","loaded":true},"bars":87,"focused":{"kind":"tel","code":true,"id":5,"x":0,"y":2.5,"w":3,"h":4}}`,
		},
		"field in a frame has no rectangle": {
			&Focused{Kind: KindPassword, ID: 6},
			`{"kind":"password","code":false,"id":6}`,
		},
		"claude": {&ClaudeRequest{}, `{"in":false}`},
		"open":   {&OpenRequest{URL: "https://example.com/"}, `{"url":"https://example.com/"}`},
		"insert": {&InsertRequest{S: "é"}, `{"s":"é"}`},
		"hello": {
			&PageMessage{T: Hello, Page: "p", Ask: "a", W: 390, H: 700},
			`{"t":"hello","page":"p","ask":"a","w":390,"h":700}`,
		},
		"take":           {&PageMessage{T: Take, URL: "https://example.com/"}, `{"t":"take","url":"https://example.com/"}`},
		"scroll":         {&PageMessage{T: Scroll, X: 1, Y: 2, DX: 3, DY: -4}, `{"t":"scroll","x":1,"y":2,"dx":3,"dy":-4}`},
		"text":           {&PageMessage{T: Text, S: "a"}, `{"t":"text","s":"a"}`},
		"key":            {&PageMessage{T: Key, K: KeyEnter}, `{"t":"key","k":"Enter"}`},
		"a numbered key": {&PageMessage{T: Key, K: KeyTab, N: 7}, `{"t":"key","k":"Tab","n":7}`},
		"ack":            {&Ack{T: AckType, N: 7}, `{"t":"ack","n":7}`},
		"page state": {
			&PageState{T: StateType, Holder: HolderPerson, Mine: true, Chrome: ChromeUp, Address: address,
				Adds: []string{"harbourstays.example"}, Bars: 35, Screen: Screen{W: 500, H: 900}},
			`{"t":"state","holder":"person","mine":true,"failed":false,"chrome":"up","outdated":false,` +
				`"address":{"before":"www.","site":"harbourstays.example","after":":8443","secure":true},"popup":false,` +
				`"adds":["harbourstays.example"],"bars":35,"screen":{"w":500,"h":900},"focused":null,"clean":false}`,
		},
		"given": {
			&Given{T: GivenType, Address: address},
			`{"t":"given","address":{"before":"www.","site":"harbourstays.example","after":":8443","secure":true}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(c.value)
			if err != nil || string(got) != c.json {
				t.Fatalf("Marshal = %s, %v; want %s", got, err, c.json)
			}
			back := reflect.New(reflect.TypeOf(c.value).Elem()).Interface()
			if err := json.Unmarshal(got, back); err != nil || !reflect.DeepEqual(back, c.value) {
				t.Fatalf("Unmarshal = %+v, %v; want %+v", back, err, c.value)
			}
		})
	}
}
