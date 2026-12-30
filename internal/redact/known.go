package redact

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Learn returns a Redactor that also masks what search masked, wherever else it turns up:
// a token from one answer can be in the address of the next call. All of a recording has to
// be searched before anything is masked, so that the order makes no difference.
func (r *Redactor) Learn(search func(*Redactor)) *Redactor {
	learner := &Redactor{extra: r.extra, whole: r.whole, found: map[string]bool{}}
	search(learner)
	out := &Redactor{extra: r.extra, whole: r.whole}
	for v := range learner.found {
		out.known = append(out.known, v, url.QueryEscape(v), url.PathEscape(v))
	}
	slices.SortFunc(out.known, func(a, b string) int { // one can be a part of another
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	out.known = slices.Compact(out.known)
	return out
}

// scheme is the first word of a header such as "Authorization: Bearer x".
var scheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]* +(\S+)$`)

// learn keeps a value that was masked, if it can be recognized elsewhere. sure is false if
// it may be harmless; see cover.
func (r *Redactor) learn(v string, sure bool) {
	if r.found == nil {
		return
	}
	if m := scheme.FindStringSubmatch(v); m != nil {
		v = m[1]
	}
	keep := func(v string, sure bool) {
		// "session=x" in a cookie. A = at the end belongs to base64.
		if name, value, _ := strings.Cut(v, "="); strings.Trim(value, "=") != "" && settingName.MatchString(name) {
			if n := normalize(name); strings.HasSuffix(n, "id") && !strings.HasSuffix(n, "sid") && !strings.HasSuffix(n, "sessionid") {
				return // the same cart_id in a body tells the copies apart
			}
			v = value
		}
		v = strings.TrimLeft(v[endOfHost(v):], "/") // the host of an address isn't secret
		if unusual(v, sure) {
			r.found[v] = true
		}
	}
	keep(v, sure)
	for _, part := range strings.FieldsFunc(v, func(c rune) bool { return strings.ContainsRune(" \t\r\n;,", c) }) {
		keep(part, false)
	}
	if plain, err := url.PathUnescape(v); err == nil && plain != v {
		r.learn(plain, sure)
	}
}

var (
	// ordinary is a word, two or three written together, a number, or a short name with a
	// number, such as "v1" and "SHA256".
	ordinary = regexp.MustCompile(`^(?:[A-Za-z]?[a-z]{0,20}(?:[A-Z][a-z]+){0,2}|[A-Z]{0,20}|[0-9]+|[A-Za-z]{1,4}[0-9]{1,3})$`)
	date     = regexp.MustCompile(`^[0-9]{4}-?[0-9]{2}-?[0-9]{2}(?:[T ][0-9:.]*(?:Z|[+-][0-9:]+)?)?$`)
)

// unusual reports whether a value can only be this one wherever it turns up. Short values,
// words, numbers and dates mean something else in other places, and so does "us-east-1"
// unless we are sure that it is a secret.
func unusual(v string, sure bool) bool {
	if len(v) < 8 || date.MatchString(v) || strings.Contains(v, Mask) {
		return false
	}
	if cardNumber.MatchString(v) || sure && strings.ContainsAny(v, "0123456789") && strings.ContainsFunc(v, isLetter) {
		return true
	}
	n := 0
	for _, w := range wordsOf(v) {
		if !ordinary.MatchString(w) {
			n += len(w)
		}
	}
	return n >= 6
}

func isLetter(c rune) bool { return c < 0x80 && isAlphanumeric(byte(c)) && !isDigit(byte(c)) }

func wordsOf(s string) []string {
	return strings.FieldsFunc(s, func(c rune) bool { return c >= 0x80 || !isAlphanumeric(byte(c)) })
}

// knownValues masks the values that Learn found.
func (p *pass) knownValues(s string) string {
	from := 0
	if p.address && p.depth == 0 {
		from = endOfHost(s)
	}
	for _, v := range p.r.known {
		if strings.Contains(s[from:], v) {
			s = s[:from] + strings.ReplaceAll(s[from:], v, p.hide(v))
		}
	}
	return s
}

// endOfHost returns where the path of an address begins.
func endOfHost(s string) int {
	i := strings.Index(s, "://")
	if i < 0 {
		return 0
	}
	i += len("://")
	if n := strings.IndexAny(s[i:], "/?#"); n >= 0 {
		return i + n
	}
	return len(s)
}

// Call masks the address and the body of a call the way a recording has them, so that the
// two can be compared. Like there, what is masked in one part is masked in all of them.
//
// An object under a secret name becomes one mask here, because that is how older recordings
// have it.
func (r *Redactor) Call(address string, h http.Header, body []byte) (string, string) {
	kind := h.Get("Content-Type")
	mask := func(r *Redactor) {
		address, _ = r.URL(address)
		body, _ = r.Body(kind, body)
	}
	r = (&Redactor{extra: r.extra, whole: true}).Learn(func(r *Redactor) {
		r.Header(h)
		mask(r)
	})
	// Masking a big body takes long, so only do it again if there may be something to find.
	text := string(body)
	if slices.ContainsFunc(r.known, func(v string) bool {
		// Look for one word, because the rest can be written in another way in JSON.
		w := slices.MaxFunc(wordsOf(v), func(a, b string) int { return len(a) - len(b) })
		return strings.Contains(address, w) || strings.Contains(text, w)
	}) {
		mask(r)
		text = string(body)
	}
	return address, escapedMask.Replace(text)
}

// Name takes the values that Learn found out of a name that was made from an address. In
// such a name, everything but letters and digits has become "-".
func (r *Redactor) Name(name string) string {
	const longest = 64 // a longer name was cut off, maybe in the middle of a value
	out, cut := name, len(name) >= longest-1
	for _, v := range r.known {
		slug := strings.Join(wordsOf(v), "-")
		if len(slug) < 8 {
			continue
		}
		out = strings.ReplaceAll(strings.ReplaceAll(out, v, "-"), slug, "-")
		for n := len(slug) - 1; cut && n >= 8; n-- {
			if rest, ok := strings.CutSuffix(out, slug[:n]); ok {
				out = rest
				break
			}
		}
	}
	if out == name {
		return name
	}
	return strings.Join(strings.FieldsFunc(out, func(c rune) bool { return c == '-' }), "-")
}
