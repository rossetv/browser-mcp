package drive_test

import (
	"strings"
	"testing"
	"time"

	"browser-mcp/internal/drive"
)

func TestASecretIsHiddenWhereverThePageShowsIt(t *testing.T) {
	r := newRig(t)
	secrets := []string{"unter2", "UNTER2", "four words", "482913,", "7351", `"book"`, "then book", "kept/unseen", "dotted", "closed-secret"}
	got := r.ok(r.Open(r.ctx, r.here+"/shown"))
	r.lacks(got, secrets...)
	r.has(got, `textbox "Digit A" (password, filled)`, `textbox "Your one-time code" (password, filled)`,
		`link "Lnk [hidden]"`, `gridcell "Pw [hidden]"`, "then [hidden] again",
		// What only looks like one is left alone.
		"Book a room", "Floor 1 of 3", "room 1482913 is free",
		"AB1 2CD", "SUMMER26", "+353", "560001", "HX7Q2Z", "small-print")

	// Its field has gone, and the page still shows it.
	got = r.ok(r.Click(r.ctx, r.ref(got, `button "Clear"`)))
	r.lacks(got, append(secrets, `textbox "Plain"`)...)
	r.has(got, `link "Lnk [hidden]"`)
	r.Detach()
	r.lacks(r.ok(r.Read(r.ctx, 1)), secrets...)

	// It is kept no longer than the page.
	r.has(r.ok(r.Open(r.ctx, r.here+"/done?name=482913")), "name=482913")
}

func TestAPasswordAFormPutInTheAddressIsHidden(t *testing.T) {
	r := newRig(t)
	got := r.ok(r.Open(r.ctx, r.here+"/next?city=Cork&user%5Bpassword%5D=hunter2&otp=1#pwd=hunter3"))
	r.has(got, "city=Cork", "password%5D=[hidden]")
	r.lacks(got, "hunter", "otp=1")
}

func TestARefusalHoldsNoSecret(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/covering"))
	_, err := r.Click(r.ctx, r.ref(page, `button "Under"`))
	if err == nil || !strings.Contains(err.Error(), "that says") || strings.Contains(err.Error(), "correct") {
		t.Errorf("what covers it: %v", err)
	}
	for _, link := range []string{`link "Named"`, `link "Known"`} {
		got := r.ok(r.Click(r.ctx, r.ref(page, link)))
		r.has(got, "is not a site the person added")
		r.lacks(got, "correct", "hunter2", "q=")
	}
}

func TestNoPictureIsGivenOfAPasswordThatShows(t *testing.T) {
	r := newRig(t)
	form := r.ok(r.Open(r.ctx, r.here+"/form"))
	if _, err := r.Picture(r.ctx); err != nil {
		t.Fatalf("a password that does not show: %v", err)
	}
	r.ok(r.Click(r.ctx, r.ref(form, `button "Show"`)))
	refused := func() {
		t.Helper()
		picture, err := r.Picture(r.ctx)
		if err == nil || !strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), "hunter2") || picture != nil {
			t.Errorf("%d bytes, %v", len(picture), err)
		}
	}
	refused()
	// It shows outside its field alone.
	page := r.ok(r.Open(r.ctx, r.here+"/shown"))
	r.ok(r.Click(r.ctx, r.ref(page, `button "Clear"`)))
	refused()
}

func TestLongWordsAndNumbersAreGivenWhole(t *testing.T) {
	r := newRig(t)
	got := r.ok(r.Open(r.ctx, r.here+"/long"))
	r.has(got, "The deposit of 400 is never refunded.", "This link costs 12.", "No dogs.", `value "1234567"`, `value "2500000"`)
}

func TestAFrameThatDoesNotAnswerHoldsUpNothing(t *testing.T) {
	t.Cleanup(drive.SetFrameTimeout(500 * time.Millisecond))
	r := newRig(t)
	got := r.ok(r.Open(r.ctx, r.here+"/frozen"))
	r.hears("asked")
	for !strings.Contains(got, "(this frame cannot be read)") && r.ctx.Err() == nil {
		got = r.ok(r.Read(r.ctx, 1))
	}
	r.has(got, "words before", "words after")

	r.Detach()
	r.attach(r.here + "/frozen")
	got = r.ok(r.Read(r.ctx, 1))
	r.has(got, "words before", "words after", "(this frame cannot be read)")
	if _, err := r.Picture(r.ctx); err == nil || !strings.Contains(err.Error(), "frame") {
		t.Errorf("a picture of a frame that was not checked: %v", err)
	}
}

func TestFramesAreCountedAndAreNotLeftOutInSilence(t *testing.T) {
	r := newRig(t)
	got := r.ok(r.Open(r.ctx, r.here+"/framed?0"))
	r.has(got, "level 0", "level 8", "(this frame is not read: it is inside too many others)")
	r.lacks(got, "level 9")
}

func TestAPageTooLargeToReadIsSaidToBe(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/home"))
	t.Cleanup(drive.SetMaxSize(1000))
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "too large to read", r.here+"/home")
	if _, err := r.Picture(r.ctx); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("a picture that was not checked: %v", err)
	}
}

func TestADialogThatOpensWhileThePageIsReadIsShownOnce(t *testing.T) {
	r := newRig(t)
	restore := drive.SetFrameTimeout(100 * time.Millisecond)
	r.ok(r.Open(r.ctx, r.here+"/interrupts"))
	restore()
	r.hears("asked")
	// The read is then waiting for the frame when the dialog opens.
	r.mu.Lock()
	r.asked = func() { go func() { r.when <- struct{}{} }() }
	r.mu.Unlock()
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "A dialog is open (confirm)")
	if strings.Count(got, "Address: ") != 1 || strings.Count(got, "Window: ") != 1 {
		t.Errorf("said twice:\n%s", got)
	}
}

func TestAPageWhoseSiteIsTakenAwayWhileItIsReadIsNotGiven(t *testing.T) {
	r := newRig(t)
	r.ok(r.Open(r.ctx, r.here+"/next"))
	r.mu.Lock()
	r.asked = func() { r.allow() }
	r.mu.Unlock()
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "is not a site the person added")
	r.lacks(got, "The next page")
}

func TestAttachingIsNotHeldUpByAPageThatNeverAnswers(t *testing.T) {
	r := newRig(t)
	address := r.here + "/freezes"
	r.Detach()
	p := r.person()
	if _, err := p.Browser().CreateTarget(r.ctx, address, "", false); err != nil {
		t.Fatal(err)
	}
	r.hears("asked")
	p.Close()
	r.attach(address)
	r.has(r.ok(r.Read(r.ctx, 1)), "The page does not answer.")
}
