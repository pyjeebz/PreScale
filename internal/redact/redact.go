// Package redact removes secrets from recorded traffic before it reaches disk.
//
// It works in two ways. Values stored under a sensitive name ("authorization",
// "api_key") are always masked. Values that look like a secret (a JWT, a Stripe
// key) are masked wherever they appear.
//
// A replay masks the app's calls again and looks for the same text in the recording.
// So masking has to give the same answer every time, and change nothing more when it
// is done twice.
//
// A value that was masked in one place can turn up in another, such as a token in the
// address of the next call. See Learn.
//
// Known limit: a secret split across several streamed chunks can't be spotted by
// its shape, because no single chunk holds all of it.
package redact

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Mask replaces every secret.
const Mask = "[REDACTED]"

// Redactor masks secrets. It is safe for concurrent use.
type Redactor struct {
	extra map[string]bool
	known []string        // secret wherever they turn up; see Learn
	found map[string]bool // what was masked, while learning
	whole bool            // see Call
}

// New returns a Redactor that masks the default names plus the extra ones. The
// defaults can't be turned off.
func New(extraNames ...string) *Redactor {
	r := &Redactor{extra: make(map[string]bool, len(extraNames))}
	for _, n := range extraNames {
		if n = normalize(n); n != "" {
			r.extra[n] = true
		}
	}
	return r
}

// Sensitive reports whether values stored under name are masked.
func (r *Redactor) Sensitive(name string) bool { return r.secrecy(name, false) != open }

// Header returns a masked copy of h and the number of values it masked.
func (r *Redactor) Header(h http.Header) (http.Header, int) {
	if h == nil {
		return nil, 0
	}
	p := &pass{r: r}
	out := make(http.Header, len(h))
	for name, values := range h {
		masked := make([]string, len(values))
		for i, v := range values {
			masked[i] = p.value(name, v)
		}
		out[name] = masked
	}
	return out, p.n
}

var settingName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// Args returns a masked copy of a command line. It handles "--api-key=x",
// "--api-key x" and "API_KEY=x".
func (r *Redactor) Args(args []string) ([]string, int) {
	p, names := &pass{r: r}, &pass{r: r, loose: true}
	out := make([]string, len(args))
	flag := "" // the argument before, if this one can be its value
	for i, a := range args {
		name, value, assigned := strings.Cut(a, "=")
		switch {
		case flag != "" && !strings.HasPrefix(a, "-") && names.secret(flag, a):
			out[i] = p.hide(a)
		case assigned && settingName.MatchString(name) && names.secret(name, value):
			// All of the argument is the value, whatever characters it has.
			out[i] = name + "=" + p.hide(value)
		default:
			out[i] = p.text(a)
		}
		if flag = ""; strings.HasPrefix(a, "-") && !assigned {
			flag = a
		}
	}
	return out, p.n
}

// Text masks secrets inside free text, URLs and command arguments.
func (r *Redactor) Text(s string) (string, int) {
	return settle(s, func(s string) (string, int) {
		p := &pass{r: r}
		return p.text(s), p.n
	})
}

// settle repeats a search until it finds nothing more. In broken text, a mask can change how
// the rest is read, and a second time must change nothing.
func settle[T string | []byte](s T, search func(T) (T, int)) (T, int) {
	total := 0
	for range 10 {
		out, n := search(s)
		if s, total = out, total+n; n == 0 {
			break
		}
	}
	return s, total
}

// Output masks secrets in what a program printed. Programs print their settings in many
// ways, and this can end up in a public pull request. So when in doubt, it masks.
func (r *Redactor) Output(s string) (string, int) {
	p := &pass{r: r, loose: true}
	return p.text(s), p.n
}

// URL masks secrets in an address, or in the part of one from the path on.
func (r *Redactor) URL(s string) (string, int) {
	return settle(s, func(s string) (string, int) {
		p := &pass{r: r, address: true}
		return p.url(s), p.n
	})
}

// pass is one search through one piece of text.
type pass struct {
	r *Redactor
	// loose also masks what is only likely to be a secret.
	loose bool
	// exact keeps the length of what it masks. In a binary format, the length of a text is
	// often written in front of it.
	exact bool
	// address is true for the address of a call. It is recognized by its host, so that stays.
	address bool
	depth   int // of addresses inside addresses
	n       int // how many values it has masked
}

// hide masks a whole value.
func (p *pass) hide(s string) string { return p.cover(s, true) }

// cover is hide. sure is false if the value may be harmless, and only had to be masked
// because of what is around it.
func (p *pass) cover(s string, sure bool) string {
	masked := Mask
	if p.exact {
		if masked = ""; len(s) >= len(Mask) {
			masked = Mask // a part of it would look like an open bracket
		}
		masked += strings.Repeat("*", len(s)-len(masked))
	}
	if s == "" || s == masked {
		return s
	}
	if p.loose {
		switch s {
		case "true", "false", "null", "undefined", "nil", "None": // "no password" helps to explain a crash
			return s
		}
	}
	p.n++
	p.r.learn(s, sure)
	return masked
}

// value masks what is stored under a name.
func (p *pass) value(name, v string) string {
	if p.secret(name, v) {
		return p.hide(v)
	}
	return p.text(v)
}

// secret reports whether all of a value has to be masked because of its name.
func (p *pass) secret(name, v string) bool {
	switch p.r.secrecy(name, p.loose) {
	case secret, words:
		return true
	case list:
		return !isNumber(v)
	}
	return general(name, v)
}

var wholeAddress = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://[^\s"<>]*\?[^\s"<>]*$`)

func (p *pass) text(s string) string {
	if len(s) < 4 {
		return s
	}
	s = p.shapes(s)
	if strings.Contains(s, "</") {
		s = p.elements(s)
	}
	if strings.Contains(s, "://") {
		if !p.exact && p.depth < 3 && len(s) < 8<<10 && wholeAddress.MatchString(s) {
			return p.url(s)
		}
		s = p.passwords(s)
	}
	return p.fields(s)
}

// A client can write the mask like this when it puts it into an address.
var escapedMask = strings.NewReplacer("%5BREDACTED%5D", Mask, "%5bREDACTED%5d", Mask)

func (p *pass) url(s string) string {
	s = escapedMask.Replace(s)
	front, query, ok := strings.Cut(s, "?")
	front = p.text(front)
	if !ok {
		return front
	}
	p.depth++
	pairs := strings.Split(query, "&")
	for i, pair := range pairs {
		name, v, ok := strings.Cut(pair, "=")
		if !ok {
			pairs[i] = p.text(pair)
			continue
		}
		plain := unescape(v)
		if p.secret(unescape(name), plain) || isKeyParam(name, plain) {
			v = p.hide(v)
		} else {
			v = p.text(v)
			// Look inside what is escaped, such as an address with a token in this one.
			if plain = unescape(v); plain != v {
				if masked := p.text(plain); masked != plain {
					v = escapedMask.Replace(url.QueryEscape(masked))
				}
			}
		}
		pairs[i] = name + "=" + v
	}
	p.depth--
	return p.knownValues(front + "?" + strings.Join(pairs, "&"))
}

// isKeyParam spots the key for a service in ?key= and ?appid=. A name for something else,
// such as the key of a file, is short or has punctuation in it.
func isKeyParam(name, v string) bool {
	return (strings.EqualFold(name, "key") || strings.EqualFold(name, "appid")) && len(v) >= 20 && strings.ContainsAny(v, "0123456789") &&
		!strings.ContainsFunc(v, func(c rune) bool { return c >= 0x80 || !isAlphanumeric(byte(c)) })
}

func unescape(s string) string {
	if plain, err := url.QueryUnescape(s); err == nil {
		return plain
	}
	return s
}
