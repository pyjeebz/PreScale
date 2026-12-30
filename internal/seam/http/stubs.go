package httpseam

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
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
	text               text   // the same, in words
}

func describe(red *redact.Redactor, method string, u *url.URL, h http.Header, body []byte) live {
	// Recorded calls had their secrets masked, so mask this one before comparing.
	address, masked := red.Call(u.EscapedPath()+"?"+u.RawQuery, h, body)
	path, query, _ := strings.Cut(address, "?")
	content := query + "\x00" + masked
	words := cut(content)
	return live{
		method, u.Host, path,
		hash(method, u.Host, path, content),
		hash(method, u.Host, shape(path), words.blank(changes)),
		content, words,
	}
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
	guessed  map[int]bool        // requests that got an answer to a call that may not be theirs
}

func newStubs(red *redact.Redactor, calls []store.Call) (*stubs, error) {
	s := &stubs{asked: map[string][]string{}, answered: map[string]int{}, guessed: map[int]bool{}}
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
//  2. The same call, if only numbers, dates and IDs differ.
//  3. The same method, host and path with different content. The first new content gets the
//     first answer, and so on.
//  4. The same, when the paths differ only in parts that look like IDs.
func (s *stubs) match(request string, l live) *store.Call {
	s.mu.Lock()
	defer s.mu.Unlock()

	var same, close, route, alike []*store.Call
	place := ""
	for i := range s.all {
		st := &s.all[i]
		if st.method != l.method || st.host != l.host || !samePlace(st.path, l.path) {
			continue
		}
		place = shape(st.path)
		if st.payload == l.payload {
			same = append(same, &st.call)
		}
		if n, ok := st.text.differs(l.text); ok && n == 0 {
			close = append(close, &st.call)
		}
		if st.path == l.path {
			route = append(route, &st.call)
		}
		alike = append(alike, &st.call)
	}
	if len(same) > 0 {
		return same[min(s.answered[request+l.payload], len(same)-1)]
	}
	if len(close) > 0 {
		route = close
	} else if len(route) == 0 {
		route = alike
	}
	if len(route) == 0 {
		return nil
	}
	key := request + " " + l.method + " " + l.host + place
	i := slices.Index(s.asked[key], l.payload)
	if i < 0 {
		i = len(s.asked[key])
		s.asked[key] = append(s.asked[key], l.payload)
	}
	return route[min(i, len(route)-1)]
}

// recorded returns the recorded call that l is, or else l itself. One of the two can have a
// value masked that is readable in the other: the recording masks a key wherever it is, but
// here the app may use it in a call that doesn't show that it is one.
func (s *stubs) recorded(l live) live {
	whole, found := l.path+"\x00"+l.content, l
	for i := range s.all {
		st := &s.all[i]
		if st.payload == l.payload {
			return l
		}
		if found.payload != l.payload || st.method != l.method || st.host != l.host {
			continue
		}
		if other := st.path + "\x00" + st.content; fits(other, whole) || fits(whole, other) {
			found = st.live
		}
	}
	return found
}

// fits reports whether s is the same as masked, with something else in the place of each mask.
func fits(masked, s string) bool {
	parts := strings.Split(masked, redact.Mask)
	s, ok := strings.CutPrefix(s, parts[0])
	for i, part := range parts[1:] {
		if s == "" {
			return false
		}
		if s = s[1:]; i == len(parts)-2 {
			return ok && strings.HasSuffix(s, part)
		}
		var found bool
		_, s, found = strings.Cut(s, part)
		ok = ok && found
	}
	return ok && s == ""
}

// has reports whether calls like this one were recorded.
func (s *stubs) has(l live) bool {
	return slices.ContainsFunc(s.all, func(st stub) bool {
		return st.method == l.method && st.host == l.host && samePlace(st.path, l.path)
	})
}

// used notes that the app got an answer, so a repeat of the call gets the next one. A
// call that was refused doesn't count.
func (s *stubs) used(request string, l live) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answered[request+l.payload]++
}
