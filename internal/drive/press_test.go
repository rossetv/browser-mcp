package drive_test

import (
	"errors"
	"strings"
	"testing"

	"browser-mcp/internal/drive"
)

func TestAPressReachesWhatWasAskedForInTheShapesOfRealSites(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/shapes"))
	for _, c := range []struct{ element, says string }{
		// A link or a button whose content lies outside its own box, or that has none.
		{`link "Floated"`, "floated"},
		{`link "Placed"`, "placed"},
		{`button "Contents"`, "contents"},
		{`button "Bare words"`, "bare"},
		{`link "Deep"`, "deep"},
		// A card whose overlay leads where its title does.
		{`link "Quay room"`, "overlay"},
		{`link "Pier room"`, "hidden overlay"},
		// A box to tick that is drawn by what stands beside it.
		{`checkbox "Breakfast"`, "breakfast"},
		{`radio "One"`, "one"},
		{`radio "Two"`, "two"},
		// A link around the button that is all of it.
		{`link "Buy the Quay ticket"`, "bought"},
		{`button "Closed pay"`, "closed"},
		{`option "Lisbon"`, "lisbon"},
		// What is only an ordinary element with a listener.
		{`clickable "First class"`, "first class"},
		{`clickable "Plain div"`, "plain div"},
		{`clickable "With a hand"`, "hand"},
		{"clickable\n", "row"},
		{`treeitem "North`, "north"},
	} {
		if !strings.Contains(page, "] "+c.element) {
			t.Errorf("%s has no number", c.element)
			continue
		}
		got, err := r.Click(r.ctx, r.ref(page, c.element))
		if err != nil || !strings.Contains(got, `"pressed `+c.says+`"`) {
			t.Errorf("%s: %v\n%.300s", c.element, err, got)
		}
	}
	r.has(page, `clickable "Economy" checked=true`, `clickable "First class" checked=false`)
	if n := strings.Count(page, "clickable"); n != 5 {
		t.Errorf("%d plain elements are numbered, want 5, in:\n%s", n, page)
	}
	r.has(r.ok(r.Read(r.ctx, 1)), `checkbox "Breakfast" checked=true`)
}

func TestAPressOnAnotherControlIsRefused(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/shapes"))
	pressed := false
	for _, element := range []string{
		`link "Mole room"`,      // under a link that deletes what is at the same address
		`link "Dock room"`,      // under another button by the look of a link
		`checkbox "Seen"`,       // it can be seen, so what lies over it is no picture of it
		`checkbox "Insurance"`,  // under a button
		`button "Room details"`, // filled by a button of another name
		`button "Whole card"`,   // filled by two buttons
		`button "Open card"`,    // filled by the button of a component
		`listbox "Towns"`,       // a press picks one of its options
		`listbox "Rooms"`,
	} {
		if got, err := r.Click(r.ctx, r.ref(page, element)); err == nil || !strings.Contains(err.Error(), "nothing was pressed") {
			t.Errorf("%s: %v\n%.300s", element, err, got)
			pressed = true
		}
	}
	if !pressed {
		r.has(r.ok(r.Read(r.ctx, 1)), `"nothing yet"`)
	}
	r.has(r.ok(r.Choose(r.ctx, r.ref(page, `listbox "Rooms"`), "2 rooms")), `option "2 rooms" selected=true`)
}

func TestAPressOnOneThingNeverReachesAnotherInsideOrOverIt(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/within"))
	for _, c := range []struct{ element, says string }{ // refused where it says nothing
		// Beside what is another thing in it.
		{`link "Quay room`, "quay room"},
		{`link "Mole room`, "mole room"},
		{`button "Dock room`, "dock room"},
		// Filled by another thing.
		{`button "Pier room"`, ""},
		{`button "Cove room"`, ""},
		{`button "Sand room"`, ""},
		{`button "Bay room"`, ""},
		{`link "Reef room"`, ""},
		{`link "Tide room"`, ""},
		{`link "Next slide"`, ""},
		{`button "Arrival"`, ""},
		{`button "Isle room"`, ""}, // by a frame
		{`button "Rock room"`, ""},
		{`link "Lake room"`, ""}, // by one without a name
		{`link "Pond room"`, ""},
		{`button "Dune room"`, ""},
		{`button "Hill room"`, ""}, // by one in a tree that is closed to scripts
		{`button "Cliff room"`, ""},
		{`button "Marsh room"`, ""},
		{`button "Fen room"`, ""},
		{`button "Glen"`, ""},
		{`link "Withdraw all Dale"`, ""},
		{`button "Shore room"`, ""},
		{`button "Wood room"`, ""}, // by one that is not in the list
		// Filled by what is one with it.
		{`link "Beach room"`, "beach room"},
		{`combobox "Destination"`, "destination"},
		{`button "Save"`, "saved"},
		{`button "Departure, 14 March"`, "departure"},
		{`checkbox "Breakfast"`, "breakfast"},
		{`checkbox "Parking"`, "parking"},
		{`checkbox "Sauna"`, ""},
		{`checkbox "Steam"`, ""},
		// Under the control that is around it.
		{`button "Mill"`, "mill"},
		{`button "Loft"`, ""}, // which goes by another name
		{`button "Barn"`, ""}, // in which there is more
		// Under a link that is not in the list.
		{`link "Harbour one"`, "harbour one"},
		{`link "Harbour two"`, ""},
		{`link "Harbour three"`, ""},
		{`link "Harbour four"`, ""},
		{`link "Harbour five"`, ""},
		{`link "Harbour six"`, ""},
		// What another was refused for can be pressed itself.
		{`button "Remove"`, "removed"},
		{`clickable "Reserve"`, "reserved"},
		{`clickable "Erase"`, "erased"},
		{`clickable "Cancel it"`, "cancelled"},
		{`clickable "Delete it"`, "deleted"},
		{`button "Pay shut"`, "paid in x-shut"},
	} {
		if !strings.Contains(page, "] "+c.element) {
			t.Errorf("%s has no number in:\n%s", c.element, page)
			continue
		}
		got, err := r.Click(r.ctx, r.ref(page, c.element))
		switch {
		case c.says == "" && (err == nil || !strings.Contains(err.Error(), "nothing was pressed")):
			t.Errorf("%s was pressed: %v\n%.300s", c.element, err, got)
		case c.says != "" && (err != nil || !strings.Contains(got, `"pressed `+c.says+`"`)):
			t.Errorf("%s: %v\n%.300s", c.element, err, got)
		}
	}
	// What is one with its control is not listed beside it.
	r.lacks(page, `clickable "14 March"`, `clickable "Breakfast"`)
}

func TestAPageThatScrollsUnderTheMouseIsLookedAtAgain(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/scrolls"))
	r.has(r.ok(r.Click(r.ctx, r.ref(page, `button "Keep"`))), `"kept"`)
}

func TestWhatOpensUnderTheMouseIsNotPressed(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/scrolls?still"))
	if got, err := r.Click(r.ctx, r.ref(page, `button "Menu"`)); err == nil || !strings.Contains(err.Error(), `"Buy"`) {
		t.Errorf("%v\n%.300s", err, got)
	}
}

func TestAThingFullOfOthersIsStillScrolled(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/within"))
	r.ok(r.Scroll(r.ctx, r.ref(page, `button "Cove room"`), "down"))
}

func TestThingsLeftWithoutANumberAreSaid(t *testing.T) {
	const left = "some of it may have no number"
	r := newRig(t)
	r.has(r.ok(r.Open(r.ctx, r.here+"/many?501")), left, `clickable "Row 500"`)
	r.lacks(r.ok(r.Open(r.ctx, r.here+"/many?499")), left)
}

func TestAThingInsideAnotherOfItsNameCostsNothing(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/nested"))
	r.has(page, `"Room"`, "from 90", `button "Show"`)
	r.has(r.ok(r.Click(r.ctx, r.ref(page, `button "Show"`))), "shown")
}

func TestAnActWaitsForWhatItBrings(t *testing.T) {
	const unfinished = "still looks unfinished"
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/results"))
	r.has(r.ok(r.Click(r.ctx, r.ref(page, `button "Search"`))), "forty rooms found")

	got := r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(page, `textbox "Town"`), Value: "Nowhere"}}, true))
	r.has(got, `button "Loading"`, unfinished)
	// Asked to read again, Claude would else go round.
	r.has(r.ok(r.Read(r.ctx, 1)), unfinished)
	// What moved before is not what the act brings.
	got = r.ok(r.Click(r.ctx, r.ref(got, `button "Turn"`)))
	r.has(got, "turned")
	r.lacks(got, unfinished)
}

func TestASliderThatIsDrawnOverTakesANumber(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/slider"))
	price := r.ref(page, `slider "Highest price"`)
	for _, wrong := range []string{"301", "cheap", ""} {
		if _, err := r.Fill(r.ctx, []drive.Field{{Ref: price, Value: wrong}}, false); err == nil || !strings.Contains(err.Error(), "from its lowest to its highest") {
			t.Errorf("%q: %v", wrong, err)
		}
	}
	got := r.ok(r.Fill(r.ctx, []drive.Field{{Ref: price, Value: "150"}}, false))
	r.has(got, `Title: "Slider moved"`, `"Highest price" value "150"`, "up to 150")
	// Once, though a press on its middle would move it too.
	got = r.ok(r.Fill(r.ctx, []drive.Field{{Ref: r.ref(got, `slider "Rooms"`), Value: "2"}}, false))
	r.has(got, `Title: "Slider moved again"`, `"Rooms" value "2"`)
}

func TestAFaultWhileThePageIsReadDoesNotHideThatAnActWasSent(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/uses"))
	var asked func()
	asked = func() {
		select {
		case <-r.said:
			panic("once the press has reached the site")
		default:
			r.mu.Lock()
			defer r.mu.Unlock()
			r.asked = asked
		}
	}
	r.mu.Lock()
	r.asked = asked
	r.mu.Unlock()
	_, err := r.Click(r.ctx, r.ref(page, `button "Buy"`))
	var sent *drive.Sent
	if !errors.As(err, &sent) || !strings.Contains(err.Error(), "a fault in these tools") {
		t.Fatalf("%v", err)
	}
	r.has(r.ok(r.Read(r.ctx, 1)), `button "Buy"`)
}
