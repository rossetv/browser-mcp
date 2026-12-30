package drive

import (
	"regexp"
	"strings"
)

var (
	// addressRe is for whatever may be an address, or the end of one, in a text.
	addressRe = regexp.MustCompile(`[^\s"<>]*(?:=|%(?:25)*3[dD])[^\s"<>]*`)
	// markRe is for what parts an address, encoded any number of times too.
	markRe   = regexp.MustCompile(`[?&;#=]|%(?:25)*(?:3[fF]|26|3[bB]|23|3[dD])`)
	escapeRe = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

	// signsInRe is for the names, without their gaps, of what alone signs somebody in or proves it.
	signsInRe = regexp.MustCompile(`token$|secret$|assertion$|verifier$|challenge$|nonce$|signature$|credentials?$|sess(ion)?id$` +
		`|^saml|^w(result|ctx)$|^(openid)?sig$|^(sid|ott|jwt|auth|authorization|bearer|magic)$` +
		`|^(relay|session|oauth|openid|auth|login)state$|^session(key|data)$|(api|access|secret|auth|login|private)key$` +
		`|^(oob|user|device|access|activation|invit(e|ation)|reset|exchange|magic|sso|grant)code$`)
	tokenRe = regexp.MustCompile(`\btoken\b`)
	// aroundRe is for an address that has to do with signing in.
	aroundRe = regexp.MustCompile(`(?i)callback|oauth|openid|oidc|saml|\bsso\b|log[-_]?in\b|sign[-_]?in\b|\bauth\b|authori[sz]|authenticat|verif(y|ication)|\bmagic\b`)

	// plainRe is, by a name that shops and maps use too, for the values that no
	// sign-in has there: a country, a language, a dialling code or a voucher, or words.
	plainRe = map[string]*regexp.Regexp{
		"code":    regexp.MustCompile(`^([A-Za-z]{1,3}([-_][A-Za-z]{2,4})?|\+?\d{1,3}|([A-Z]{3,12}|[a-z]{3,12})\d{0,3})$`),
		"state":   wordsRe,
		"ticket":  wordsRe,
		"session": wordsRe,
	}
	wordsRe = regexp.MustCompile(`^([A-Za-z]{1,15}([-_+ ][A-Za-z]{1,15}){0,3}|\d{1,3})$`)
)

// unescape decodes what is encoded, more than once too, and leaves the rest.
func unescape(s string) string {
	for range 5 {
		was := s
		s = escapeRe.ReplaceAllStringFunc(s, func(e string) string {
			return string([]byte{unhex(e[1])<<4 | unhex(e[2])})
		})
		if s == was {
			break
		}
	}
	return s
}

func unhex(c byte) byte {
	if c <= '9' {
		return c - '0'
	}
	return c&^0x20 - 'A' + 10
}

// hideSignIn hides in each address of a text what a sign-in put there.
func hideSignIn(s string) string { return addressRe.ReplaceAllStringFunc(s, hideIn) }

func hideIn(address string) string {
	marks := markRe.FindAllStringIndex(address, -1)
	kind := func(i int) string { return unescape(address[marks[i][0]:marks[i][1]]) }
	depth := func(i int) int { return marks[i][1] - marks[i][0] } // the more often encoded, the longer
	type param struct {
		from, to int
		surely   bool
	}
	var found []param
	surely := aroundRe.MatchString(unescape(address))
	for i := 1; i < len(marks); i++ {
		if kind(i) != "=" {
			continue
		}
		name := unescape(address[marks[i-1][1]:marks[i][0]])
		p := param{from: marks[i][1], to: len(address)}
		// An & that is encoded more often than the = belongs to the value.
		for j := i + 1; j < len(marks); j++ {
			if k := kind(j); (k == "&" || k == "#") && depth(j) <= depth(i) {
				p.to = marks[j][0]
				break
			}
		}
		if p.from == p.to {
			continue
		}
		plain := plainly(name)
		value, shared := plainRe[plain]
		squeezed := strings.ReplaceAll(plain, " ", "")
		switch {
		case shared:
			surely = surely || !value.MatchString(unescape(address[p.from:p.to]))
		case namesSecret(name) || signsInRe.MatchString(squeezed) || tokenRe.MatchString(plain):
			p.surely, surely = true, true
		default:
			continue
		}
		found = append(found, p)
	}
	var b strings.Builder
	from := 0
	for _, p := range found {
		if p.from < from || !p.surely && !surely {
			continue
		}
		b.WriteString(address[from:p.from] + hidden)
		from = p.to
	}
	return b.String() + address[from:]
}
