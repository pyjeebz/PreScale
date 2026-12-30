package httpseam

import (
	"regexp"
	"slices"
	"strings"
)

// Two calls are the same call if they differ only in what may change from one try to the
// next: numbers, dates and IDs. An ID can look like anything, so a call is compared word by
// word with the recorded ones.

// word matches what may change as a whole. IDs can have all of these characters in them.
var word = regexp.MustCompile(`[A-Za-z0-9_%/+.~\\-]+`)

// text is a query and a body, cut into words and what is between them.
type text struct{ words, between []string }

func cut(content string) text {
	var t text
	from := 0
	for _, m := range word.FindAllStringIndex(content, -1) {
		t.words, t.between = append(t.words, content[m[0]:m[1]]), append(t.between, content[from:m[0]])
		from = m[1]
	}
	t.between = append(t.between, content[from:])
	return t
}

// changes reports whether a word may be another one on the next try.
func changes(w string) bool {
	return strings.ContainsAny(w, "0123456789") || w == "true" || w == "false" || w == "null"
}

// blank puts a # in the place of every word that hide picks.
func (t text) blank(hide func(string) bool) string {
	var out strings.Builder
	for i, w := range t.words {
		out.WriteString(t.between[i])
		if hide(w) {
			w = "#"
		}
		out.WriteString(w)
	}
	out.WriteString(t.between[len(t.words)])
	return out.String()
}

// differs counts the words that are different in live, although they shouldn't change. ok
// is false if the two aren't built alike.
func (t text) differs(live text) (n int, ok bool) {
	if !slices.Equal(t.between, live.between) {
		return 0, false
	}
	for i, w := range t.words {
		if w != live.words[i] && !changes(w) {
			n++
		}
	}
	return n, true
}

// settle returns the shape of a live call. It is that of a recorded call, if they are the
// same. If not, like may name the recorded call that comes closest. An ID without a digit is
// a word like any other, so only the detector, which sees every try, can tell whether it is
// that call with a new ID.
func (s *stubs) settle(l live) (shapeOf, like string) {
	known := map[string]bool{}
	best, tie := -1, false
	for i := range s.all {
		st := &s.all[i]
		if st.method != l.method || st.host != l.host || !samePlace(st.path, l.path) {
			continue
		}
		for _, w := range st.text.words {
			known[w] = true
		}
		n, ok := st.text.differs(l.text)
		switch {
		case !ok:
		case n == 0:
			return st.shape, ""
		case best < 0 || n < best:
			best, like, tie = n, st.shape, false
		case n == best && like != st.shape:
			tie = true
		}
	}
	if tie {
		like = ""
	}
	return hash("new", l.method, l.host, shape(l.path), l.text.blank(func(w string) bool { return changes(w) || !known[w] })), like
}

var version = regexp.MustCompile(`^v\d+$`)

// isID reports whether a part of a path looks like an ID: it has a digit in it and isn't an
// API version.
func isID(part string) bool {
	return strings.ContainsAny(part, "0123456789") && !version.MatchString(part)
}

// shape replaces the parts of a path that look like IDs.
func shape(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if isID(p) {
			parts[i] = "*"
		}
	}
	return strings.Join(parts, "/")
}

// samePlace reports whether live is the path of a recorded call, if one that differs only in
// an ID counts. The new ID doesn't have to look like one.
func samePlace(recorded, live string) bool {
	a, b := strings.Split(recorded, "/"), strings.Split(live, "/")
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] && (!isID(a[i]) || b[i] == "") {
			return false
		}
	}
	return true
}
