package redact

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Body masks secrets in an HTTP body and returns how many it masked. A body with
// nothing to mask comes back byte for byte. Images, sound and video are left alone.
func (r *Redactor) Body(contentType string, body []byte) ([]byte, int) {
	return settle(body, func(body []byte) ([]byte, int) { return r.body(contentType, body) })
}

func (r *Redactor) body(contentType string, body []byte) ([]byte, int) {
	contentType = strings.TrimSpace(contentType)
	kind, _, _ := strings.Cut(strings.ToLower(contentType), "/")
	switch {
	case kind == "multipart":
		if out, n, ok := r.multipart(contentType, body); ok {
			return out, n
		}
		return r.body("", body)
	case slices.ContainsFunc(body, isControl):
		if kind == "image" || kind == "audio" || kind == "video" || kind == "font" {
			return body, 0
		}
		return r.binary(body)
	case !utf8.Valid(body):
		// Some older encoding. Treat each byte as a character, and turn it back after.
		out, n := r.body(contentType, latin1(body))
		if n == 0 {
			return body, 0
		}
		return bytesOf(out), n
	}
	if out, n, ok := r.json(body); ok {
		return out, n
	}
	contentType = strings.ToLower(contentType)
	switch {
	case strings.HasPrefix(contentType, "application/x-www-form-urlencoded"):
		return r.form(body)
	case strings.Contains(contentType, "yaml"), kind == "message", strings.HasPrefix(contentType, "application/http"):
		if out, n := r.Output(string(body)); n > 0 {
			return []byte(out), n
		}
		return body, 0
	}
	return r.lines(body)
}

// isControl reports whether b is a character that no text has.
func isControl(b byte) bool {
	return b < ' ' && b != '\t' && b != '\n' && b != '\f' && b != '\r' && b != '\x1b'
}

// binary masks secrets in the texts inside a binary format, such as protobuf.
func (r *Redactor) binary(body []byte) ([]byte, int) {
	p := &pass{r: r, exact: true}
	out := slices.Clone(body)
	for from := 0; from < len(out); from++ {
		to := from
		for to < len(out) && !isControl(out[to]) && out[to] < 0x80 {
			to++
		}
		copy(out[from:to], p.text(string(out[from:to])))
		from = to
	}
	if p.n == 0 {
		return body, 0
	}
	return out, p.n
}

func latin1(body []byte) []byte {
	out := make([]rune, len(body))
	for i, b := range body {
		out[i] = rune(b)
	}
	return []byte(string(out))
}

// bytesOf undoes latin1. Other characters can only come from a \u in JSON.
func bytesOf(text []byte) []byte {
	out := make([]byte, 0, len(text))
	for _, c := range string(text) {
		switch {
		case c < 0x100:
			out = append(out, byte(c))
		case c < 0x10000:
			out = fmt.Appendf(out, `\u%04x`, c)
		default:
			high, low := utf16.EncodeRune(c)
			out = fmt.Appendf(out, `\u%04x\u%04x`, high, low)
		}
	}
	return out
}

var (
	boundaryParam = regexp.MustCompile(`(?i)\bboundary=(?:"([^"]+)"|([^\s;]+))`)
	partName      = regexp.MustCompile(`(?i)\bname=(?:"([^"]*)"|([^\s;]+))`)
	partType      = regexp.MustCompile(`(?im)^content-type:[ \t]*([^\r\n]*)`)
	blankLine     = regexp.MustCompile(`\r?\n\r?\n`)
)

// multipart masks the fields of a form and looks into its files. Everything else stays as
// it is, so that an app can still read the form. ok is false if body isn't really a form.
func (r *Redactor) multipart(contentType string, body []byte) (out []byte, total int, ok bool) {
	m := boundaryParam.FindStringSubmatch(contentType)
	if m == nil {
		return nil, 0, false
	}
	boundary := []byte("--" + m[1] + m[2])
	parts := bytes.Split(body, boundary)
	if len(parts) < 2 {
		return nil, 0, false
	}
	for i, part := range parts {
		blank := blankLine.FindIndex(part)
		if blank == nil {
			continue
		}
		head, content := part[:blank[1]], part[blank[1]:]
		content = bytes.TrimSuffix(bytes.TrimSuffix(content, []byte("\n")), []byte("\r"))
		ending := part[len(head)+len(content):]
		name, kind := "", ""
		if m := partName.FindSubmatch(head); m != nil {
			name = string(m[1]) + string(m[2])
		}
		if m := partType.FindSubmatch(head); m != nil {
			kind = string(m[1])
		}
		var n int
		if p := (&pass{r: r}); p.secret(name, string(content)) {
			content, n = []byte(p.hide(string(content))), p.n
		} else {
			content, n = r.body(kind, content)
		}
		if n > 0 {
			parts[i] = slices.Concat(head, content, ending)
			total += n
		}
	}
	if total == 0 {
		return body, 0, true
	}
	return bytes.Join(parts, boundary), total, true
}

// lines handles server-sent events, newline-delimited JSON and plain text.
func (r *Redactor) lines(body []byte) ([]byte, int) {
	// Private keys and XML span lines, so look at the whole text for them first.
	p := &pass{r: r}
	text := p.shape(privateKey, string(body))
	if strings.Contains(text, "</") {
		text = p.elements(text)
	}

	total := p.n
	parts := strings.SplitAfter(text, "\n")
	for i, line := range parts {
		content := strings.TrimRight(line, "\r\n")
		ending := line[len(content):]
		prefix := ""
		if rest, ok := strings.CutPrefix(content, "data:"); ok {
			trimmed := strings.TrimLeft(rest, " ")
			prefix = content[:len(content)-len(trimmed)]
			content = trimmed
		}
		if content, n := r.stringValue(content); n > 0 {
			parts[i] = prefix + content + ending
			total += n
		}
	}
	if total == 0 {
		return body, 0
	}
	return []byte(strings.Join(parts, "")), total
}

func (r *Redactor) form(body []byte) ([]byte, int) {
	pairs, total := strings.Split(string(body), "&"), 0
	for i, p := range pairs {
		rawKey, rawValue, ok := strings.Cut(p, "=")
		if !ok || rawValue == "" {
			continue
		}
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			key = rawKey
		}
		value, err := url.QueryUnescape(rawValue)
		if err != nil {
			value = rawValue
		}
		masked, n := value, 0
		if p := (&pass{r: r}); p.secret(key, value) {
			masked, n = p.hide(value), p.n
		} else {
			masked, n = r.stringValue(value)
		}
		if n > 0 {
			pairs[i] = rawKey + "=" + url.QueryEscape(masked)
			total += n
		}
	}
	if total == 0 {
		return body, 0
	}
	return []byte(strings.Join(pairs, "&")), total
}

func looksLikeJSON(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")
}

// stringValue masks a string that may itself hold JSON, as LLM tool-call
// arguments do.
func (r *Redactor) stringValue(s string) (string, int) {
	if looksLikeJSON(s) {
		if out, n, ok := r.json([]byte(s)); ok {
			return string(out), n
		}
	}
	return r.Text(s)
}

// json rewrites a document token by token, so key order, repeated keys and exact
// numbers survive. ok is false when body isn't one valid JSON document.
func (r *Redactor) json(body []byte) (out []byte, n int, ok bool) {
	if !json.Valid(body) {
		return nil, 0, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	w := &jsonWriter{pass: pass{r: r}, dec: dec}
	if err := w.value("", open); err != nil {
		return nil, 0, false
	}
	if w.n == 0 {
		return body, 0, true
	}
	return w.out.Bytes(), w.n, true
}

type jsonWriter struct {
	pass
	dec  *json.Decoder
	out  bytes.Buffer
	last string // the last text that was read
}

// value copies the next value, which is stored under name. s says what to mask in it.
func (w *jsonWriter) value(name string, s secrecy) error {
	tok, err := w.dec.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '{' {
			return w.object(name, s == list)
		}
		return w.array(name, s)
	case string:
		w.last = t
		if s != open || general(name, t) {
			return w.write(w.hide(t))
		}
		text, n := w.r.stringValue(t)
		w.n += n
		return w.write(text)
	default: // json.Number, bool or nil
		return w.write(t)
	}
}

// object copies an object, which is stored under parent. all masks every text in it, as
// in {"secrets": {"stripe": "x"}}.
func (w *jsonWriter) object(parent string, all bool) error {
	w.out.WriteByte('{')
	called := "" // for {"name": "password", "value": "x"}
	for first := true; w.dec.More(); first = false {
		if !first {
			w.out.WriteByte(',')
		}
		tok, err := w.dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		if err := w.write(w.shapes(key)); err != nil {
			return err
		}
		w.out.WriteByte(':')
		s := w.r.secrecy(key, false)
		role := roleOf(key)
		if s == open && role != noField {
			// "number" says little, but "card.number" does.
			s = w.r.secrecy(parent+"."+key, false)
			if s == open && role == valueField {
				s = w.r.secrecy(called, false)
			}
		}
		if s == open && all {
			s = list
		}
		w.last = ""
		if s == secret {
			err = w.secret()
		} else {
			err = w.value(key, s)
		}
		if err != nil {
			return err
		}
		if role == nameField {
			called = w.last
		}
	}
	_, err := w.dec.Token() // closing brace
	w.out.WriteByte('}')
	return err
}

func (w *jsonWriter) array(name string, s secrecy) error {
	w.out.WriteByte('[')
	if s == list {
		s = words // a list of objects has names of its own
	}
	for first := true; w.dec.More(); first = false {
		if !first {
			w.out.WriteByte(',')
		}
		if err := w.value(name, s); err != nil {
			return err
		}
	}
	_, err := w.dec.Token() // closing bracket
	w.out.WriteByte(']')
	return err
}

// secret masks the next value whole, whatever its type. Empty values and booleans
// reveal nothing and stay, so an app still sees "no token".
func (w *jsonWriter) secret() error {
	var raw json.RawMessage
	if err := w.dec.Decode(&raw); err != nil {
		return err
	}
	switch string(raw) {
	case "null", "true", "false", `""`, "{}", "[]", `"` + Mask + `"`:
		w.out.Write(raw)
		return nil
	}
	w.n++
	return w.write(Mask)
}

func (w *jsonWriter) write(v any) error {
	enc := json.NewEncoder(&w.out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	w.out.Truncate(w.out.Len() - 1) // Encode adds a newline
	return nil
}
