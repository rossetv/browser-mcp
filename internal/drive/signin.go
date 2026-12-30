package drive

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// span is a part of a text that is not told.
type span struct{ from, to int }

var (
	// signsInRe is for the names, without their gaps, of what alone signs somebody in or proves it.
	signsInRe = regexp.MustCompile(`token(hash|value|key|id|data|v?\d+)?$|secret$|assertion$|verifier$|challenge$|nonce$|signature$|credentials?$|sess(ion)?id$` +
		`|^saml|^w(result|ctx)$|^(openid)?sig$|^(sid|ott|jwt|auth|authorization|bearer|magic)$` +
		`|^(relay|session|oauth|openid|auth|login)state$|^session(key|data)$|(api|access|secret|auth|login|private)key$` +
		`|^(oob|user|device|access|activation|invit(e|ation)|reset|exchange|magic|sso|grant)code$`)
	// aroundRe is for an address that has to do with signing in.
	aroundRe = regexp.MustCompile(`(?i)callback|oauth|openid|oidc|saml|\bsso\b|log[-_]?in\b|sign[-_]?in\b|\bauth\b|authori[sz]|authenticat` +
		`|verif(y|ication)|\bmagic([-_]?link)?\b|passw|\binvit(e|ation)\b|\bactivat|action=rp\b` +
		`|\b(confirm|recover(y)?|resets?)([/?=.#&;]|$|[-_]?(e?mail|account|user|pass|pw|link|token|code|access))`)

	// plainRe is, by a name that shops and maps use too, for the values that no
	// sign-in has there: a country, a language, a dialling, post or error code or a
	// voucher, or words.
	plainRe = map[string]*regexp.Regexp{
		"code": regexp.MustCompile(`^([A-Za-z]{1,3}([-_][A-Za-z]{2,4})?|\+?\d{1,3}|\d{5}|([A-Z]{3,12}|[a-z]{3,12})\d{0,3}` +
			`|[A-Z]{1,2}\d[A-Z\d]?[+ ]\d[A-Z]{2}|[A-Z]{2,15}(_[A-Z]{2,15}){1,5}|[A-Z]\d{4,5}|[A-Za-z]+( [A-Za-z]+)+)$`),
		"pass":    regexp.MustCompile(`^\d{1,3}$`),
		"state":   wordsRe,
		"ticket":  wordsRe,
		"session": wordsRe,
	}
	wordsRe = regexp.MustCompile(`^([A-Za-z]{1,15}([-_+ ][A-Za-z]{1,15}){0,3}|\d{1,3})$`)
	// madeRe is for letters and digits that a person made: a word or a few, a year
	// behind it, or a number that is not as long as most codes to sign in with.
	madeRe = regexp.MustCompile(`^(\w{1,5}|\d{7,}|[A-Z]{1,15}\d{0,4}|[A-Za-z]?[a-z]{0,20}([A-Z][a-z]{2,20}){0,5}\d{0,4})$`)

	// jwtRe is for a signed token, which its first letters give away.
	jwtRe = regexp.MustCompile(`eyJ[\w-]{10,}(\.[\w-]*){1,4}`)
	// headRe is for a name before its value: in JSON, in JSON inside a string too, with
	// the quote that the value begins with, and in a header or a line of settings.
	headRe = regexp.MustCompile(`([\w$.-]+)(?:(\\*["']\s*:\s*)(\\*["'])?|:[ \t]*((?i:bearer|basic) +)?)`)
	tagRe  = regexp.MustCompile(`<([\w$.:-]+)[^<>]*>([^<>]+)</`)
	// joinedRe is for a name that only a program uses.
	joinedRe = regexp.MustCompile(`[A-Za-z][_-][A-Za-z]|[a-z][A-Z]`)
)

// letter gives the byte that stands at i, decoded where it is encoded as in an
// address, more than once too, or in JSON, and how long it is there.
func letter(s string, i int) (b byte, long int) {
	hex := func(i int) (byte, bool) {
		if i+2 > len(s) {
			return 0, false
		}
		v, err := strconv.ParseUint(s[i:i+2], 16, 8)
		return byte(v), err == nil
	}
	switch {
	case s[i] == '%':
		for j := i + 1; ; j += 2 {
			b, ok := hex(j)
			if !ok {
				break
			}
			if _, more := hex(j + 2); b != '%' || !more {
				return b, j + 2 - i
			}
		}
	case strings.HasPrefix(s[i:], `\/`):
		return '/', 2
	case strings.HasPrefix(s[i:], `\u00`):
		if b, ok := hex(i + 4); ok && b < 0x80 {
			return b, 6
		}
	}
	return s[i], 1
}

// closing is where the value ends that a quote behind so many backslashes began. One
// behind more of them is part of it.
func closing(s string, from, slashes int) int {
	i, behind := from, 0
	for ; i < len(s) && s[i] != '\n'; i++ {
		if s[i] == '\\' {
			behind++
			continue
		}
		if s[i] == s[from-1] && behind <= slashes {
			return i - behind
		}
		behind = 0
	}
	return i
}

// decoded gives a text decoded, and where each byte of it stands.
func decoded(s string) (string, []int) {
	b, from := make([]byte, 0, len(s)), make([]int, 0, len(s))
	for i := 0; i < len(s); {
		c, long := letter(s, i)
		b, from = append(b, c), append(from, i)
		i += long
	}
	return string(b), from
}

func unescape(s string) string {
	s, _ = decoded(s)
	return s
}

// parts says that a letter is in no address, so that one ends there.
func parts(r rune) bool { return unicode.IsSpace(r) || r == '"' || r == '<' || r == '>' }

// signIns finds what signs in in a text: in its addresses, in its JSON, and tokens
// that stand alone. It goes through a text once, as a page may be long and hostile.
func signIns(s string) []span {
	var found []span
	for _, at := range jwtRe.FindAllStringIndex(s, -1) {
		found = append(found, span{at[0], at[1]})
	}
	for _, at := range tagRe.FindAllStringSubmatchIndex(s, -1) {
		if surely, _ := named(s[at[2]:at[3]]); surely {
			found = append(found, span{at[4], at[5]})
		}
	}
	until := func(from int, end func(rune) bool) int {
		if i := strings.IndexFunc(s[from:], end); i >= 0 {
			return from + i
		}
		return len(s)
	}
	last := 0 // where the last value ended
	for _, at := range headRe.FindAllStringSubmatchIndex(s, -1) {
		if at[0] < last {
			continue
		}
		name := s[at[2]:at[3]]
		surely, plain := named(name)
		if !surely && plain == nil {
			continue
		}
		value := span{at[1], at[1]}
		switch {
		case at[6] >= 0:
			value.to = closing(s, at[1], at[7]-at[6]-1)
		case at[4] >= 0:
			value.to = until(at[1], func(r rune) bool { return !unicode.IsDigit(r) })
		default:
			value.to = until(at[1], func(r rune) bool { return parts(r) || r == '\'' })
			// "Password: at least" and "Code: HX7Q2Z" are for people.
			surely = surely && (at[8] >= 0 || joinedRe.MatchString(name) || byChance(s[value.from:value.to], true))
			plain = nil
		}
		last = value.to
		if value.from < value.to && (surely || plain != nil && !isPlain(plain, s[value.from:value.to])) {
			found = append(found, value)
		}
	}
	open := false // the last address ended in a secret, which may go on after a line break
	for i := 0; i < len(s); {
		if r, long := utf8.DecodeRuneInString(s[i:]); parts(r) {
			open = open && unicode.IsSpace(r)
			i += long
			continue
		}
		end := until(i, parts)
		address := s[i:end]
		in := inAddress(address)
		if len(in) == 0 && open && byChance(address, false) {
			in = []span{{0, len(address)}}
		}
		open = false
		for _, at := range in {
			open = open || at.to == len(address)
			found = append(found, span{i + at.from, i + at.to})
		}
		i = end
	}
	return found
}

// named says what a name in an address or in JSON tells of its value: that it is
// surely a secret, or that it is one unless it is plain.
func named(name string) (surely bool, plain *regexp.Regexp) {
	words := plainly(name)
	if strings.HasSuffix(words, "ticket") {
		words = "ticket"
	}
	if plain := plainRe[words]; plain != nil {
		return false, plain
	}
	return signsInRe.MatchString(strings.ReplaceAll(words, " ", "")) || namesSecret(name), nil
}

func isPlain(plain *regexp.Regexp, value string) bool {
	return len(value) < 200 && plain.MatchString(unescape(value))
}

// inAddress finds what signs in in what may be an address, or the end of one.
func inAddress(s string) []span {
	type mark struct {
		span
		is byte
		// ends is where the value after an = does.
		ends int
	}
	var marks []mark
	for i := 0; i < len(s); {
		c, long := letter(s, i)
		if strings.IndexByte("/?&;#=", c) >= 0 {
			marks = append(marks, mark{span: span{i, i + long}, is: c})
		}
		i += long
	}
	if len(marks) == 0 {
		return nil
	}
	// An & that is encoded more often than the =, and so is longer, belongs to the value.
	var next [8]int
	for i := range next {
		next[i] = len(s)
	}
	for i := len(marks) - 1; i >= 0; i-- {
		m := &marks[i]
		depth := 0
		if s[m.from] == '%' {
			depth = min((m.to-m.from)/2, len(next)-1)
		}
		switch m.is {
		case '=':
			m.ends = slices.Min(next[:depth+1])
		case '&', '#':
			next[depth] = m.from
		}
	}

	around := aroundRe.MatchString(unescape(s))
	surely := around
	var found, perhaps []span
	marks = append(marks, mark{span: span{len(s), len(s)}})
	from := 0 // of what stands before a mark
	for i, m := range marks {
		part := s[from:m.from]
		value := span{m.to, m.ends}
		// What only looks like a name is the end of a value in base64.
		isName := m.is == '=' && marks[i+1].from > value.from
		host := i > 1 && marks[i-1].is == '/' && marks[i-2].is == '/' && marks[i-2].to == marks[i-1].from
		if around && !isName && !host && byChance(part, true) {
			found = append(found, span{from, m.from})
		}
		from = m.to
		if m.is != '=' || value.from >= value.to || part == "" {
			continue
		}
		if is, plain := named(unescape(part)); is {
			found, surely = append(found, value), true
		} else if plain != nil {
			perhaps = append(perhaps, value)
			surely = surely || !isPlain(plain, s[value.from:value.to])
		}
	}
	if surely {
		found = append(found, perhaps...)
	}
	return found
}

// byChance says that a part of an address, between two marks, looks made by chance
// and not by a person. Around a sign-in little is enough. Elsewhere it takes a long
// one, as products, films and documents go by such numbers too.
func byChance(part string, around bool) bool {
	part = unescape(part)
	for _, run := range strings.FieldsFunc(part, func(r rune) bool { return r > 'z' || !inWord(r) }) {
		if madeRe.MatchString(run) {
			continue
		}
		if around {
			return true
		}
		upper, lower := strings.ToLower(run) != run, strings.ToUpper(run) != run
		if upper && lower && len(part) >= 16 || (upper || lower) && len(run) >= 12 && strings.ContainsAny(run, "0123456789") {
			return true
		}
	}
	return false
}

// harmless says that no part of a link looks like what signs in whoever opens it.
func harmless(link string) bool {
	parts := strings.FieldsFunc(unescape(link), func(r rune) bool { return strings.ContainsRune("/?&;#=", r) })
	return !slices.ContainsFunc(parts[min(2, len(parts)):], func(part string) bool { return byChance(part, false) })
}
