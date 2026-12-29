package drive

import (
	"cmp"
	"iter"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// known is what is known of the secrets of one tab.
type known struct {
	loader string // of the page that values are from
	// values were seen in secret fields of the page, those that went away too.
	// They are kept for as long as the page is there, and no longer.
	values map[string]bool
	// fields hold a secret, on any page of the tab, as going back shows one again.
	fields map[secretKey]bool
}

// secretKey names an element across connections, unlike a refKey.
type secretKey struct {
	loader string
	node   int
}

const (
	maxValues = 1000 // for one page, which may be hostile
	hidden    = "[hidden]"
	// masked is what Chrome gives for each letter of a field that shows none.
	masked = "•"
)

// knownOf is what is known of a tab whose page now is loader.
func (d *Driver) knownOf(tab, loader string) *known {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := &d.tabOf(tab).known
	if k.loader != loader {
		k.loader, k.values = loader, map[string]bool{}
	}
	return k
}

func (d *Driver) learn(k *known, values ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" && k.values != nil && len(k.values) < maxValues {
			k.values[v] = true
		}
	}
}

// left forgets the values of a page that its tab has left for another. d.mu is held.
func (d *Driver) left(tab, loader string) {
	if k := d.tabs[tab]; k != nil && k.loader != loader {
		k.loader, k.values = "", nil
	}
}

var (
	// secretRe is for the words of a name.
	secretRe = regexp.MustCompile(`passw|\bpass (wo?r?d|phrase)|passphrase|\bpwd` +
		`|\b(one ?time|sms|login|log ?in|sign ?in|verif(y|ication)|auth(enticat(e|ion|or)|ori[sz]ation)?|2 ?fa|two ?factor|two ?step) ?(pass|pin|code)` +
		`|\b[th]?otps?\b|\botc\b|\bm ?fa\b|\b2 ?fa\b|\bdigit \d`)
	// These are of a sign-in where nothing says what else they are for.
	codeRe = regexp.MustCompile(`pass ?code|\b\d digit ([a-z]+ )?code`)
	// otherRe is for the codes that a booking or an address needs, and so stay readable.
	otherRe = regexp.MustCompile(`\b(\d digit )?((zip|post|postal|area|region|country|city|station|airport|branch|sort` +
		`|booking|reservation|reference|ref|boarding|ticket|flight|trip|order|tracking|product|promo|discount|voucher|coupon|gift) ?code` +
		`|(boarding|day|week|season|ski|travel|bus|rail|park|parking) pass code)s?\b`)
	// A PIN is a secret, whatever it is for. Only India's post code is called one too:
	// it is told by the words of an address or a parcel beside it, or by being one
	// word, where nothing beside it is of a sign-in, a bank or a card.
	pinRe     = regexp.MustCompile(`\bpin(s| ?codes?)?\b`)
	twoWordRe = regexp.MustCompile(`\bpin(s| codes?)?\b`)
	postRe    = regexp.MustCompile(`\b(post(al|code)?|zip|deliver(y|ies)?|shipping|address(es)?|addr|street|landmark|locality|village|town` +
		`|city|state|district|area|pick ?up|parcels?|package|courier)\b`)
	signInRe = regexp.MustCompile(`passw|\b(log ?in|sign ?in|auth[a-z]*|verif[a-z]*|otp|sms|security|bank[a-z]*|atm|upi|wallet|cards?|debit|credit)\b` +
		`|\b(confirm|repeat|re ?enter|new|old|forgot|reset) (your )?pin`)
	mapPinRe = regexp.MustCompile(`\bpin locations?\b|\b(map|drop( a| the)?) pins?\b`)
	// A code to sign in with may be called a security code too, so that alone is
	// for a field that is not known to hold one.
	cardCodeRe   = regexp.MustCompile(`cv[cv]|\bcvn\b|\bcsc\b|card (security|verification)|\b3 digit`)
	securityRe   = regexp.MustCompile(`security code`)
	cardNumberRe = regexp.MustCompile(`(card|\bcc) ?(num(ber)?|no|nr)\b`)

	humpRe  = regexp.MustCompile(`([a-z])([A-Z])|([A-Z])([A-Z][a-z])`)
	digitRe = regexp.MustCompile(`([a-z])(\d)|(\d)([a-z])`)
	gapRe   = regexp.MustCompile(`[^\pL\pN]+`)
)

// plainly gives what a field is called, such as userOtp1, as words: user otp 1.
func plainly(s string) string {
	s = strings.ToLower(humpRe.ReplaceAllString(s, "$1$3 $2$4"))
	s = digitRe.ReplaceAllString(s, "$1$3 $2$4")
	return strings.TrimSpace(gapRe.ReplaceAllString(s, " "))
}

// namesSecret says whether what a field is called is the name of a password or
// of a code to sign in with.
func namesSecret(names ...string) bool {
	var all []string
	for _, s := range names {
		s = plainly(s)
		if secretRe.MatchString(s) || codeRe.MatchString(otherRe.ReplaceAllString(s, "")) {
			return true
		}
		all = append(all, mapPinRe.ReplaceAllString(s, ""))
	}
	s := strings.Join(all, " | ")
	return pinRe.MatchString(s) && (signInRe.MatchString(s) || twoWordRe.MatchString(s) && !postRe.MatchString(s))
}

// content is what a field holds that is not given as it stands.
type content int

const (
	ordinary   content = iota
	secret             // a password, or a code to sign in with: hidden wherever it stands
	cardCode           // a card's security code: hidden in its field alone
	cardNumber         // its last digits are given
)

// contentOf tells what a field holds by what it is called. hides says it does
// not show what is typed in it.
func contentOf(hides bool, names []string) content {
	any := func(re *regexp.Regexp) bool {
		return slices.ContainsFunc(names, func(name string) bool {
			return re.MatchString(otherRe.ReplaceAllString(plainly(name), ""))
		})
	}
	switch {
	case any(cardCodeRe):
		return cardCode
	case any(cardNumberRe):
		return cardNumber
	case hides || namesSecret(names...):
		return secret
	case any(securityRe):
		return cardCode
	}
	return ordinary
}

// lastDigits are the last four of a card's number, or "" where the field holds
// no more than those, as one of four boxes does.
func lastDigits(number string) string {
	digits := strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, number)
	if len(digits) <= 4 {
		return ""
	}
	return digits[len(digits)-4:]
}

// field is a field with something in it, as findFields gives it.
type field struct {
	Hides bool     `json:"hides"`
	Names []string `json:"names"`
	Value string   `json:"value"`
}

// findFields runs in a frame's window. It finds the fields that do not show too,
// as a page often shows a password in a second field, over the one that was typed in.
const findFields = `function() {
	const were = this.secrets ??= new WeakSet()
	const secret = [], other = [], roots = [this.document]
	const types = ['text', 'email', 'password', 'tel', 'number', 'search', 'url']
	for (let i = 0; i < roots.length; i++) {
		for (const el of roots[i].querySelectorAll('*')) {
			if (el.shadowRoot) roots.push(el.shadowRoot)
			if (!(el instanceof HTMLTextAreaElement) && !(el instanceof HTMLInputElement && types.includes(el.type))) continue
			if (el.type === 'password') were.add(el)
			if (!el.value) continue
			const is = were.has(el) || !['none', '', undefined].includes(getComputedStyle(el).webkitTextSecurity)
			const list = is ? secret : other
			if (list.length >= 1000) continue
			const label = [...el.labels ?? []].map(l => l.textContent).join(' ')
			const names = [el.autocomplete, el.name, el.id, el.placeholder, el.title, el.ariaLabel, label]
			list.push({ hides: is, names: names.map(s => (s ?? '').slice(0, 200)), value: el.value.slice(0, 1000) })
		}
	}
	return [...secret, ...other]
}`

// secretsOf picks the values of the secret fields. A code typed one digit to a
// box is one value.
func secretsOf(fields []field) []string {
	var values []string
	joined := ""
	end := func() {
		values, joined = append(values, joined), ""
	}
	for _, f := range fields {
		if contentOf(f.Hides, f.Names) != secret {
			end()
			continue
		}
		values = append(values, f.Value)
		if utf8.RuneCountInString(f.Value) < shortest {
			joined += f.Value
		} else {
			end()
		}
	}
	end()
	return values
}

const (
	// A value shorter than shortest is hidden in its own field alone, as every
	// "1" on the page would go with the code "1".
	shortest = 4
	// One shorter than sure is hidden where it stands as a word of its own.
	sure = 8
)

// veil hides the secrets that are known, wherever they stand. Nothing of a page
// goes into an answer but through it.
type veil []secretValue

type secretValue struct {
	probe string // is in every text that holds the value, lower-cased
	re    *regexp.Regexp
	word  bool
}

// veil is of all tabs together, as the title of one stands beside the text of another.
func (d *Driver) veil() veil {
	d.mu.Lock()
	all := map[string]bool{}
	for _, k := range d.tabs {
		for v := range k.values {
			all[v] = true
			all[url.QueryEscape(v)] = true
			all[url.PathEscape(v)] = true
		}
	}
	d.mu.Unlock()
	var values []string
	for v := range all {
		if utf8.RuneCountInString(v) >= shortest {
			values = append(values, v)
		}
	}
	// The longest first, or what is left of it would show.
	slices.SortFunc(values, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	var v veil
	for _, value := range values {
		words := strings.Fields(value)
		word := utf8.RuneCountInString(value) < sure
		// A page may show it in capitals. A short word is left alone there: "Book" is not "book".
		fold := "(?i)"
		if word && !strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsLetter(r) }) {
			fold = ""
		}
		quoted := make([]string, len(words))
		for i, w := range words {
			quoted[i] = regexp.QuoteMeta(w)
		}
		v = append(v, secretValue{strings.ToLower(words[0]), regexp.MustCompile(fold + strings.Join(quoted, `[\s\pZ]+`)), word})
	}
	return v
}

// mask gives a text without the secrets in it.
func (v veil) mask(s string) string {
	if len(v) == 0 {
		return s
	}
	lower := strings.ToLower(s)
	for _, known := range v {
		if !strings.Contains(lower, known.probe) {
			continue
		}
		var b strings.Builder
		from := 0
		for _, at := range known.re.FindAllStringIndex(s, -1) {
			before, _ := utf8.DecodeLastRuneInString(s[:at[0]])
			after, _ := utf8.DecodeRuneInString(s[at[1]:])
			if known.word && (inWord(before) || inWord(after)) {
				continue
			}
			b.WriteString(s[from:at[0]] + hidden)
			from = at[1]
		}
		if from > 0 {
			s = b.String() + s[from:]
		}
	}
	return s
}

func inWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

var paramRe = regexp.MustCompile(`([?&;#])([^=?&;#]+)=[^&;#]+`)

// address gives an address without the secrets in it, and without what a form
// sent in it under a secret's name.
func (v veil) address(s string) string {
	return v.mask(paramRe.ReplaceAllStringFunc(s, func(param string) string {
		m := paramRe.FindStringSubmatch(param)
		if name, err := url.QueryUnescape(m[2]); err != nil || namesSecret(name) {
			return m[1] + m[2] + "=" + hidden
		}
		return param
	}))
}

// blocked is the refusal of a load. Where another tab was going is told by the
// site alone, as it may be the person's.
func (d *Driver) blocked(address string, by cause) *Blocked {
	b := &Blocked{Site: siteOf(address), by: by}
	if by != elsewhere {
		b.Address = d.veil().whole(address)
	}
	return b
}

// whole is an address as it can be told and opened again, "" for one with a secret in it.
func (v veil) whole(address string) string {
	if v.address(address) != address {
		return ""
	}
	return address
}

// render makes the lines what is read, with the secrets in them hidden, each
// beside the elements it numbers. The texts and links of a sentence stay on one.
func (v veil) render(lines []line) iter.Seq2[string, []*numbered] {
	const longest = 2000 // where a sentence is broken off
	return func(yield func(string, []*numbered) bool) {
		var s string // not given yet, as more may follow on it
		var gives []*numbered
		for i, l := range lines {
			indent := strings.Repeat("  ", min(l.depth, 12))
			what, long := l.what, l.value
			if l.what == "text" {
				long = l.name
			} else if l.name != "" || l.what == "frame" {
				what += " " + quote(v.mask(l.name))
			}
			if l.value != "" {
				what += " value"
			}
			p := []string{""}
			if long != "" {
				p = pieces(v.mask(long))
			}
			for j, piece := range p {
				if long != "" {
					what += " " + quote(piece)
				}
				if j == 0 {
					what += l.tail
				}
				follows := j == 0 && i > 0 && l.run != 0 && l.run == lines[i-1].run && len(s)+len(what) < longest &&
					(l.what == "text" || lines[i-1].what == "text")
				switch {
				case follows:
					s += " " + strings.TrimPrefix(what, "text ")
				case s != "" && !yield(s, gives):
					return
				default:
					s, gives = indent+what, nil
				}
				if j == 0 && l.gives != nil {
					gives = append(gives, l.gives)
				}
				if j == len(p)-1 {
					gives = append(gives, l.ends...)
				}
				what = "text"
			}
		}
		if s != "" {
			yield(s, gives)
		}
	}
}
