package drive_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"browser-mcp/internal/drive"
)

func TestASecretIsHiddenWhereverThePageShowsIt(t *testing.T) {
	r := newRig(t)
	secrets := []string{"unter2", "UNTER2", "four words", "482913,", "7351", `"book"`, "then book", "kept/unseen", "dotted", "closed-secret", "246810"}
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

func TestADialogThatOpensFarDownThePageIsGiven(t *testing.T) {
	r := newRig(t)
	page := r.ok(r.Open(r.ctx, r.here+"/rules"))
	r.has(page, "Page, part 1 of ")
	r.lacks(page, "Free until")
	got := r.ok(r.Click(r.ctx, r.ref(page, `button "Cancellation rules"`)))
	r.has(got, `dialog "Rules"`, "Free until the day before")
	r.lacks(got, "Page, part 1 of ")

	// It is not new the next time, but where it is stays said.
	got = r.ok(r.Click(r.ctx, r.ref(page, `button "Another"`)))
	r.has(got, "Page, part 1 of ", "The page shows a dialog in part ")
}

func TestADialogThatIsCutSaysThatItGoesOn(t *testing.T) {
	r := newRig(t)
	r.has(r.ok(r.Open(r.ctx, r.here+"/terms")), "Page, part 1 of 2", "The dialog goes on in part 2")
	last := r.ok(r.Read(r.ctx, 2))
	r.has(last, "Term 299", "After the terms")
	r.lacks(last, "goes on")
}

func TestAFrameThatDoesNotAnswerHoldsUpNothing(t *testing.T) {
	r := newRig(t)
	r.SetFrameTimeout(500 * time.Millisecond)
	got := r.ok(r.Open(r.ctx, r.here+"/frozen"))
	r.hears("asked")
	for !strings.Contains(got, "(this frame cannot be read)") && r.ctx.Err() == nil {
		got = r.ok(r.Read(r.ctx, 1))
	}
	r.has(got, "words before", "words after")

	r.Detach()
	r.attach(r.tab(r.here + "/frozen"))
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
	r.SetMaxSize(1000)
	got := r.ok(r.Read(r.ctx, 1))
	r.has(got, "too large to read", r.here+"/home")
	if _, err := r.Picture(r.ctx); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("a picture that was not checked: %v", err)
	}
}

func TestADialogThatOpensWhileThePageIsReadIsShownOnce(t *testing.T) {
	r := newRig(t)
	r.SetFrameTimeout(100 * time.Millisecond)
	r.ok(r.Open(r.ctx, r.here+"/interrupts"))
	r.SetFrameTimeout(5 * time.Second)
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
	r.attach(r.tab(address))
	r.has(r.ok(r.Read(r.ctx, 1)), "The page does not answer.")
}

func TestAPasswordIsToldFromTheCodesOfABooking(t *testing.T) {
	for name, want := range map[string]bool{
		// By what sites call their fields, in their labels and in their code.
		"Password": true, "userPwd": true, "new-password": true, "loginPasswd": true, "Passwort": true, "passWord2": true,
		"Pass phrase": true, "Passcode": true, "Enter your pass code": true, "PIN": true, "pin_1": true, "Card PIN number": true,
		"one-time-code": true, "onetimecode": true, "smsCode": true, "SMS PIN code": true, "verificationCode": true,
		"verificationcode": true, "auth_code": true, "Authentication code": true, "Login code": true, "signincode": true,
		"otp": true, "TOTP": true, "mfa": true, "2FA code": true, "6-digit code": true, "4 digit code": true,
		"6-digit confirmation code": true, "6-digit SMS code": true, "6-digit verification code": true, "digit-3": true,
		"Booking.com verification code": true, "Two-factor code": true,
		"Bank PIN": true, "bank_pin": true, "Enter 6-digit PIN code": true, "6-digit PIN code": true, "Store PIN": true,
		"Your order PIN": true, "Region PIN": true, "Booking PIN": true, "ticket pin": true, "Bank PIN code": true,
		"PIN code": true, "Enter your PIN code": true, "Your PIN code": true, "PIN code input field": true, "id_pin_code": true,
		"Enter PIN to sign in": true, "Bank pincode": true, "Login pincode": true, "Confirm pincode": true, "Debit card PIN, city branch": true,
		"cardPincode": true, "PIN (4 digits)": true, "6-digit bank code": true, "6-digit store code": true, "Parking passcode": true,

		"Boarding pass with name": false, "Day pass weekday": false, "Boarding pass code": false, "Boarding pass number": false,
		"5-digit ZIP code": false, "6 digit postal code": false, "pincode": false, "Enter your delivery PIN code": false,
		"PIN code of the area": false, "Delivery address PIN code": false, "Pickup PIN": false, "Postal PIN code": false,
		"Enter pincode": false, "Pin location": false, "Drop a pin": false, "Map pin": false,
		"shippingAddress[pincode]": false, "Bank code": false, "6-digit sort code": false,
		"postcode": false, "Post code": false, "3-digit area code": false, "6-digit booking code": false, "Booking code": false,
		"bookingReference": false, "Reservation code": false, "Reference code": false,
		"6-digit reference code": false, "Confirmation code": false, "Issuing authority code": false, "Sort code": false,
		"Promo code": false, "Passport number": false, "Passengers": false, "Ski pass days": false, "Country code": false,
		"Tracking code": false, "Shipping": false, "compassWidth": false, "Author code": false,
	} {
		if got := drive.NamesSecret(name); got != want {
			t.Errorf("%q is taken for a secret: %v", name, got)
		}
	}
	// What one of its names leaves open, another may tell.
	if drive.NamesSecret("PIN code", "postalCode", "shipping postal-code") || !drive.NamesSecret("PIN code", "pincode") {
		t.Error("the names of a field are not taken together")
	}
}

func TestASentenceStaysOnOneLineWithItsLinks(t *testing.T) {
	r := newRig(t)
	got := r.ok(r.Open(r.ctx, r.here+"/article"))
	if !regexp.MustCompile(`(?m)^text "The town lies on" \[\d+\] link "the river" "," "north" "of" \[\d+\] link "the hills" "\."\n`).MatchString(got) ||
		strings.Count(got, "the river") != 1 {
		t.Errorf("%s", got)
	}
	r.has(got, "\ntext \"It has\"\n", "] button \"Two\"\n")
	r.has(r.ok(r.Click(r.ctx, r.ref(got, `link "the hills"`))), "/other")
}
