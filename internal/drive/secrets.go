package drive

import (
	"cmp"
	"iter"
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
	size   int // of the values, in bytes
	// fields hold a secret, on any page of the tab, as going back shows one again.
	fields map[secretKey]bool
}

// secretKey names an element across connections, unlike a refKey.
type secretKey struct {
	loader string
	node   int
}

const (
	maxKnown = 1 << 16 // bytes of the values of one page, which may be hostile
	hidden   = "[hidden]"
	// masked is what Chrome gives for each letter of a field that shows none.
	masked = "•"
)

// knownOf is what is known of a tab whose page now is loader.
func (d *Driver) knownOf(tab, loader string) *known {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := &d.tabOf(tab).known
	if k.loader != loader {
		k.loader, k.values, k.size = loader, map[string]bool{}, 0
	}
	return k
}

func (d *Driver) learn(k *known, values ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" && k.values != nil && !k.values[v] && k.size+len(v) <= maxKnown {
			k.values[v] = true
			k.size += len(v)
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
	// secretRe is for the words of a name. India's post code is called a PIN too, and
	// is hidden with the others: nothing beside a field tells them apart for certain.
	secretRe = regexp.MustCompile(`passw|\bpass (wo?r?d|phrase)|passphrase|\bpwd` +
		`|\b(one ?time|sms|login|log ?in|sign ?in|verif(y|ication)|auth(enticat(e|ion|or)|ori[sz]ation)?|2 ?fa|two ?factor|two ?step) ?(pass|pin|code)` +
		`|\b[th]?otps?\b|\botc\b|\bm ?fa\b|\b2 ?fa\b|\bdigit \d|\bpin(s| ?codes?)?\b`)
	// These are of a sign-in where nothing says what else they are for.
	codeRe = regexp.MustCompile(`pass ?code|\b\d digit ([a-z]+ )?code`)
	// otherRe is for the codes that a booking or an address needs, and so stay readable.
	otherRe = regexp.MustCompile(`\b(\d digit )?((zip|post|postal|area|region|country|city|station|airport|branch|sort` +
		`|booking|reservation|reference|ref|boarding|ticket|flight|trip|order|tracking|product|promo|discount|voucher|coupon|gift) ?code` +
		`|(boarding|day|week|season|ski|travel|bus|rail|park|parking) pass code)s?\b`)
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
func namesSecret(name string) bool {
	s := plainly(name)
	return secretRe.MatchString(s) || codeRe.MatchString(otherRe.ReplaceAllString(s, ""))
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
	case hides || slices.ContainsFunc(names, namesSecret):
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

// veil hides the secrets that are known, and what signs in, wherever they stand.
// Nothing of a page goes into an answer but through it. It looks for all that is
// known at once, so that a text takes no longer where a page has many secrets.
type veil struct {
	// words are those shorter than sure, and whether other capitals make the same of them.
	words map[string]bool
	// The others are a tree of their letters, whose root is 0.
	next map[step]int
	// back is, for what leads to a place in the tree, the place of its longest end
	// that leads to one too, and ends how long the value is that ends there.
	back, ends []int
}

type step struct {
	at     int
	letter rune
}

// veil is of all tabs together, as the title of one stands beside the text of another.
func (d *Driver) veil() veil {
	var values [][]rune
	d.mu.Lock()
	for _, k := range d.tabs {
		for v := range k.values {
			value, _ := flat(v)
			values = append(values, value)
			if slices.Contains(value, ' ') { // a form writes it so in an address
				values = append(values, []rune(strings.ReplaceAll(string(value), " ", "+")))
			}
		}
	}
	d.mu.Unlock()
	v := veil{words: map[string]bool{}, next: map[step]int{}, back: []int{0}, ends: []int{0}}
	values = slices.DeleteFunc(values, func(value []rune) bool {
		if len(value) >= sure {
			return false
		}
		// A page may show it in capitals. A short word is left alone there: "Book" is not "book".
		if len(value) < shortest {
			return true
		}
		if s := string(value); slices.ContainsFunc(value, func(r rune) bool { return !unicode.IsLetter(r) }) {
			v.words[strings.ToLower(s)] = true
		} else {
			v.words[s] = false
		}
		return true
	})
	// Letter by letter of all of them, so that every shorter start is there already.
	at := make([]int, len(values))
	longest := 0
	for _, value := range values {
		longest = max(longest, len(value))
	}
	for i := range longest {
		for j, value := range values {
			if i >= len(value) {
				continue
			}
			s := step{at[j], unicode.ToLower(value[i])}
			to, ok := v.next[s]
			if !ok {
				back := 0
				if s.at != 0 {
					back = v.follow(v.back[s.at], s.letter)
				}
				to = len(v.back)
				v.next[s], v.back, v.ends = to, append(v.back, back), append(v.ends, v.ends[back])
			}
			if at[j] = to; i == len(value)-1 {
				v.ends[to] = len(value)
			}
		}
	}
	return v
}

// follow is where a letter leads to from a place in the tree.
func (v veil) follow(at int, letter rune) int {
	for {
		if to, ok := v.next[step{at, letter}]; ok || at == 0 {
			return to
		}
		at = v.back[at]
	}
}

// flat gives the letters of a text, decoded where they are encoded as in an address
// and with one space for several, and where each stands, with the end behind them.
func flat(s string) (letters []rune, from []int) {
	decoded, starts := make([]byte, 0, len(s)), make([]int, 0, len(s))
	for i := 0; i < len(s); {
		b, long := letter(s, i)
		decoded, starts = append(decoded, b), append(starts, i)
		i += long
	}
	for i, r := range string(decoded) {
		if unicode.IsSpace(r) || unicode.Is(unicode.Z, r) {
			if r = ' '; len(letters) > 0 && letters[len(letters)-1] == ' ' {
				continue
			}
		}
		letters, from = append(letters, r), append(from, starts[i])
	}
	return letters, append(from, len(s))
}

// secrets finds all in a text that is not told, in order.
func (v veil) secrets(s string) []span {
	found := signIns(s)
	if len(v.words) > 0 || len(v.next) > 0 {
		letters, from := flat(s)
		at := 0
		for i, r := range letters {
			at = v.follow(at, unicode.ToLower(r))
			if long := v.ends[at]; long > 0 {
				found = append(found, span{from[i+1-long], from[i+1]})
			}
			if i > 0 && inWord(letters[i-1]) {
				continue
			}
			for end := i + shortest; end < i+sure && end <= len(letters); end++ {
				if end < len(letters) && inWord(letters[end]) {
					continue
				}
				word := string(letters[i:end])
				_, same := v.words[word]
				if same || v.words[strings.ToLower(word)] {
					found = append(found, span{from[i], from[end]})
				}
			}
		}
	}
	slices.SortFunc(found, func(a, b span) int { return a.from - b.from })
	var one []span // of those that overlap
	for _, at := range found {
		if last := len(one) - 1; last >= 0 && at.from <= one[last].to {
			one[last].to = max(one[last].to, at.to)
		} else {
			one = append(one, at)
		}
	}
	return one
}

// cover gives the part of a text from one place to another without what is not told.
func cover(s string, not []span, from, to int) string {
	var b strings.Builder
	for _, n := range not {
		if n.to <= from {
			continue
		}
		if n.from >= to {
			break
		}
		b.WriteString(s[from:max(from, n.from)] + hidden)
		from = min(n.to, to)
	}
	return b.String() + s[from:to]
}

// mask gives a text without the secrets in it, nor what signs in.
func (v veil) mask(s string) string { return cover(s, v.secrets(s), 0, len(s)) }

// texts gives the names and the values of lines as they are told. They are looked
// at as one text, as the page may break a secret off and go on with it in another line.
func (v veil) texts(lines []line) (names, values []string) {
	var b strings.Builder
	var parts []span
	add := func(s string) {
		from := b.Len()
		b.WriteString(s)
		parts = append(parts, span{from, b.Len()})
	}
	for _, l := range lines {
		b.WriteString(l.gap.String())
		add(cmp.Or(l.words, l.name))
		if l.value != "" {
			b.WriteString(apart.String())
		}
		add(l.value)
	}
	all := b.String()
	not := v.secrets(all)
	told := func(part span) string {
		for len(not) > 0 && not[0].to <= part.from {
			not = not[1:]
		}
		return cover(all, not, part.from, part.to)
	}
	for i, l := range lines {
		name := told(parts[2*i])
		if name == l.words {
			name = v.mask(l.name)
		}
		names, values = append(names, name), append(values, told(parts[2*i+1]))
	}
	return names, values
}

func inWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// blocked is the refusal of a load. Only the address of the very link that Claude
// pressed is told: any other may hold what one site sent the browser to another with.
func (d *Driver) blocked(address string, by cause) *Blocked {
	b := &Blocked{Site: siteOf(address), by: by}
	d.mu.Lock()
	link := d.following
	d.mu.Unlock()
	// Chrome gives where a load goes without what follows the #.
	if page, _, _ := strings.Cut(link, "#"); by == pressed && link != "" && page == strings.Split(address, "#")[0] && harmless(link) {
		b.Address = d.veil().whole(link)
	}
	return b
}

// whole is an address as it can be told and opened again, "" for one with a secret in it.
func (v veil) whole(address string) string {
	if v.mask(address) != address {
		return ""
	}
	return address
}

// render makes the lines what is read, with the secrets in them hidden, each
// beside the elements it numbers. The texts and links of a sentence stay on one.
func (v veil) render(lines []line) iter.Seq2[string, []*numbered] {
	const longest = 2000 // where a sentence is broken off
	names, values := v.texts(lines)
	return func(yield func(string, []*numbered) bool) {
		var s string // not given yet, as more may follow on it
		var gives []*numbered
		for i, l := range lines {
			indent := strings.Repeat("  ", min(l.depth, 12))
			what, long := l.what, values[i]
			if l.what == "text" {
				long = names[i]
			} else if l.name != "" || l.what == "frame" {
				what += " " + quote(names[i])
			}
			if l.value != "" {
				what += " value"
			}
			p := []string{""}
			if long != "" {
				p = pieces(long)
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
