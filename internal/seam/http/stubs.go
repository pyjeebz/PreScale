package httpseam

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/store"
)

// live is a call the app just made, reduced to what matching needs.
type live struct {
	method, host, path string
	payload            string // hash of the whole call
	shape              string // the same, with numbers and IDs blanked out
	content            string // the query and the body, masked
}

// changing matches the parts of a call that may differ on every try: numbers, dates
// and IDs.
var changing = regexp.MustCompile(`[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|\b[0-9a-f]*[0-9][0-9a-f]{7,}\b|[0-9]+`)

func describe(red *redact.Redactor, method string, u *url.URL, h http.Header, body []byte) live {
	// Recorded calls had their secrets masked, so mask this one before comparing.
	address, _ := red.URL(u.EscapedPath() + "?" + u.RawQuery)
	path, query, _ := strings.Cut(address, "?")
	masked, _ := red.Body(h.Get("Content-Type"), body)
	content := query + "\x00" + string(masked)
	return live{
		method, u.Host, path,
		hash(method, u.Host, path, content),
		hash(method, u.Host, shape(path), changing.ReplaceAllString(content, "#")),
		content,
	}
}

var (
	word = regexp.MustCompile(`[A-Za-z0-9_-]+`)
	// unknown is one or more words that weren't recorded, with what base64 has between them.
	unknown = regexp.MustCompile(`\?(?:[/+=.~]*\?)*=*`)
)

// settledShape returns the shape of l, so that every try of one call has the same one. Many
// apps put a new random ID in each try, and an ID can look like anything. So in a call that
// wasn't recorded like this, every word that the recording doesn't have is blanked out.
func (s *stubs) settledShape(l live) string {
	known := map[string]bool{}
	for i := range s.all {
		st := &s.all[i]
		if st.shape == l.shape {
			return l.shape
		}
		if st.method == l.method && st.host == l.host && shape(st.path) == shape(l.path) {
			for _, w := range word.FindAllString(st.content, -1) {
				known[changing.ReplaceAllString(w, "#")] = true
			}
		}
	}
	content := word.ReplaceAllStringFunc(strings.ReplaceAll(l.content, "?", " "), func(w string) string {
		if w = changing.ReplaceAllString(w, "#"); known[w] && w != "#" {
			return w
		}
		return "?" // a number too, because a part of a random ID can be one
	})
	return hash(l.method, l.host, shape(l.path), unknown.ReplaceAllString(content, "?"))
}

func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

type stub struct {
	live
	call store.Call
}

// stubs finds the recorded answer for a call. Its choice depends only on what the
// same request has asked before, never on other requests.
type stubs struct {
	all []stub

	mu       sync.Mutex
	asked    map[string][]string // different payloads so far, by request and route
	answered map[string]int      // answers given so far, by request and payload
}

func newStubs(red *redact.Redactor, calls []store.Call) (*stubs, error) {
	s := &stubs{asked: map[string][]string{}, answered: map[string]int{}}
	for _, c := range calls {
		if c.Statement != nil {
			continue // the database answers those itself
		}
		u, err := url.Parse(c.Request.URL)
		if err != nil {
			return nil, err
		}
		s.all = append(s.all, stub{describe(red, c.Request.Method, u, c.Request.Header, c.Request.Body), c})
	}
	return s, nil
}

// match finds the answer for the call l made by request. It tries, in order:
//
//  1. The same call. When it was recorded several times, as with polling, the answers
//     are given in turn and the last one repeats.
//  2. The same method, host and path with different content, such as a new ID or a
//     timestamp. The first new content gets the first answer, and so on.
//  3. The same, when the paths differ only in parts that look like IDs.
func (s *stubs) match(request string, l live) *store.Call {
	s.mu.Lock()
	defer s.mu.Unlock()

	var same, route, alike []*store.Call
	for i := range s.all {
		st := &s.all[i]
		if st.method != l.method || st.host != l.host {
			continue
		}
		switch {
		case st.payload == l.payload:
			same = append(same, &st.call)
			fallthrough
		case st.path == l.path:
			route = append(route, &st.call)
		case shape(st.path) == shape(l.path):
			alike = append(alike, &st.call)
		}
	}
	if len(same) > 0 {
		return same[min(s.answered[request+l.payload], len(same)-1)]
	}
	if len(route) == 0 {
		route = alike
	}
	if len(route) == 0 {
		return nil
	}
	key := request + " " + l.method + " " + l.host + shape(l.path)
	i := slices.Index(s.asked[key], l.payload)
	if i < 0 {
		i = len(s.asked[key])
		s.asked[key] = append(s.asked[key], l.payload)
	}
	return route[min(i, len(route)-1)]
}

// used notes that the app got an answer, so a repeat of the call gets the next one. A
// call that was refused doesn't count.
func (s *stubs) used(request string, l live) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answered[request+l.payload]++
}

var version = regexp.MustCompile(`^v\d+$`)

// shape replaces the parts of a path that look like IDs: those with a digit in them,
// other than an API version.
func shape(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if strings.ContainsAny(p, "0123456789") && !version.MatchString(p) {
			parts[i] = "*"
		}
	}
	return strings.Join(parts, "/")
}
