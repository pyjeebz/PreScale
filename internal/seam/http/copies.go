package httpseam

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/store"
)

// Copies makes each copy of a request a different customer. An ID in the recording,
// such as "cart_1", becomes "cart_1-0002" for the second copy, in everything the app
// receives. When a call comes back out with that ID in it, we know which copy made it,
// and the ID is changed back to find the recorded answer.
//
// The first copy keeps the recorded values. A nil Copies changes nothing.
type Copies struct {
	ids []variant
}

// variant is a value and the way its copies are written: before + number + after.
type variant struct {
	value, before, after string
	hex                  bool // the number is 12 hex digits; otherwise 4 decimal ones
	made                 bool // a service made it up in an answer; it isn't in the request
}

// UsualNames are the fields that differ between copies unless prescale.yaml says
// otherwise. They name one attempt to do something. Names such as user_id are left
// out, because those usually have to exist in the app's database.
var UsualNames = []string{
	"idempotency_key", "id", "uuid", "guid", "cart_id", "order_id", "checkout_id", "payment_id",
	"transaction_id", "request_id", "x_request_id", "event_id", "message_id", "session_id",
	"conversation_id", "thread_id", "job_id",
}

var uuid = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// NewCopies finds the values to change: those stored under one of names in the
// request, and the IDs that outside services made up in their answers.
func NewCopies(flow store.Flow, names []string) *Copies {
	var values []string
	req := flow.Trigger.Request
	wanted := func(name string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return plain(n) == plain(name) })
	}
	for name, vs := range req.Header {
		if wanted(name) {
			values = append(values, vs...)
		}
	}
	if u, err := url.Parse(req.URL); err == nil {
		values = append(values, pick(u.Query(), wanted)...)
	}
	values = append(values, stringsIn(req.Body, wanted)...)
	if form, err := url.ParseQuery(string(req.Body)); err == nil {
		values = append(values, pick(form, wanted)...)
	}
	made := map[string]bool{}
	if len(names) > 0 {
		sent := req.URL + string(req.Body)
		for _, c := range flow.Calls {
			for _, v := range stringsIn(c.Response.Body, func(n string) bool { return n == "id" }) {
				if !strings.Contains(sent, v) { // the customer's own IDs are handled above
					values = append(values, v)
					made[v] = true
				}
			}
		}
	}

	// Shortest first, so an ID inside another one is only changed once.
	slices.SortFunc(values, func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	c := &Copies{}
	for _, v := range slices.Compact(values) {
		inside := slices.ContainsFunc(c.ids, func(id variant) bool { return strings.Contains(v, id.value) })
		if va, ok := newVariant(v); ok && !inside {
			va.made = made[v]
			c.ids = append(c.ids, va)
		}
	}
	return c
}

// sent returns only the IDs that are in the request itself.
func (c *Copies) sent() *Copies {
	if c == nil {
		return nil
	}
	return &Copies{ids: slices.DeleteFunc(slices.Clone(c.ids), func(v variant) bool { return v.made })}
}

// Any reports whether copies differ at all.
func (c *Copies) Any() bool { return c != nil && len(c.ids) > 0 }

func plain(name string) string {
	return strings.NewReplacer("-", "", "_", "", ".", "").Replace(strings.ToLower(name))
}

func pick(form url.Values, wanted func(string) bool) []string {
	var out []string
	for name, vs := range form {
		if wanted(name) {
			out = append(out, vs...)
		}
	}
	return out
}

// stringsIn returns the text values stored under wanted names, at any depth.
func stringsIn(body []byte, wanted func(string) bool) []string {
	var doc any
	if json.Unmarshal(body, &doc) != nil {
		return nil
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for name, child := range v {
				if s, ok := child.(string); ok && wanted(name) {
					out = append(out, s)
				}
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(doc)
	return out
}

func newVariant(v string) (variant, bool) {
	switch {
	case v == redact.Mask || len(v) < 3:
		return variant{}, false
	case uuid.MatchString(v):
		return variant{value: v, before: v[:24], hex: true}, true
	case strings.Count(v, "@") == 1:
		name, domain, _ := strings.Cut(v, "@")
		return variant{value: v, before: name + "+", after: "@" + domain}, true
	case !strings.ContainsAny(v, "0123456789"):
		return variant{}, false // probably a word, which could appear anywhere
	}
	return variant{value: v, before: v + "-"}, true
}

func (v variant) of(request int) string {
	if v.hex {
		return fmt.Sprintf("%s%012x", v.before, request)
	}
	return fmt.Sprintf("%s%04d%s", v.before, request, v.after)
}

// Personalize rewrites recorded text for one copy of the request.
func (c *Copies) Personalize(text string, request int) string {
	return c.replace(text, request, func(v variant) (string, string) { return v.value, v.of(request) })
}

// Restore undoes Personalize in something the app sent.
func (c *Copies) Restore(text string, request int) string {
	return c.replace(text, request, func(v variant) (string, string) { return v.of(request), v.value })
}

func (c *Copies) replace(text string, request int, pair func(variant) (from, to string)) string {
	if c == nil || request < 2 || text == "" {
		return text
	}
	for _, v := range c.ids {
		from, to := pair(v)
		text = replaceWhole(text, from, to)
		if e := url.QueryEscape(from); e != from {
			text = replaceWhole(text, e, url.QueryEscape(to))
		}
	}
	return text
}

// replaceWhole replaces from where it stands alone, so "cart_1" isn't found inside
// "cart_12".
func replaceWhole(text, from, to string) string {
	var out strings.Builder
	for start := 0; ; {
		i := strings.Index(text[start:], from)
		if i < 0 {
			out.WriteString(text[start:])
			return out.String()
		}
		i += start
		end := i + len(from)
		out.WriteString(text[start:i])
		if (i > 0 && isWord(text[i-1])) || (end < len(text) && isWord(text[end])) {
			out.WriteString(from)
		} else {
			out.WriteString(to)
		}
		start = end
	}
}

func isWord(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// Owner returns the copy whose IDs appear in any of the texts, or 0.
func (c *Copies) Owner(texts ...string) int {
	if c == nil {
		return 0
	}
	first := false
	for _, v := range c.ids {
		for _, before := range slices.Compact([]string{v.before, url.QueryEscape(v.before)}) {
			for _, text := range texts {
				if n := v.numberAfter(text, before); n > 0 {
					return n
				}
				first = first || replaceWhole(text, v.value, "") != text
			}
		}
	}
	if first {
		return 1
	}
	return 0
}

// Mixed reports whether the texts have the IDs of more than one copy in them.
func (c *Copies) Mixed(texts ...string) bool {
	if c == nil {
		return false
	}
	owners := map[int]bool{}
	for _, v := range c.ids {
		for _, text := range texts {
			for n := v.numberAfter(text, v.before); n > 0; n = v.numberAfter(text, v.before) {
				owners[n] = true
				text = strings.ReplaceAll(text, v.of(n), "") // it has the recorded ID in it
			}
			if replaceWhole(text, v.value, "") != text {
				owners[1] = true
			}
		}
	}
	return len(owners) > 1
}

func (v variant) numberAfter(text, before string) int {
	width, base := 4, 10
	if v.hex {
		width, base = 12, 16
	}
	for start := 0; ; {
		i := strings.Index(text[start:], before)
		if i < 0 {
			return 0
		}
		start += i + len(before)
		if start+width > len(text) {
			return 0
		}
		n, err := strconv.ParseUint(text[start:start+width], base, 31)
		if err == nil && n > 1 && (v.hex || text[start:start+width] == fmt.Sprintf("%04d", n)) {
			return int(n)
		}
	}
}
