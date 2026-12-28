package redact

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf8"
)

// Body masks secrets in an HTTP body and returns how many it masked. A body with
// nothing to mask comes back byte for byte. Binary bodies are left alone.
func (r *Redactor) Body(contentType string, body []byte) ([]byte, int) {
	if len(body) == 0 || !utf8.Valid(body) {
		return body, 0
	}
	if out, n, ok := r.json(body); ok {
		return out, n
	}
	if strings.HasPrefix(strings.ToLower(contentType), "application/x-www-form-urlencoded") {
		return r.form(body)
	}
	return r.lines(body)
}

// lines handles server-sent events, newline-delimited JSON and plain text.
func (r *Redactor) lines(body []byte) ([]byte, int) {
	text, total := string(body), 0

	// Private keys span lines, so look at the whole text for them first.
	text = secretShapes[0].ReplaceAllStringFunc(text, func(string) string { total++; return Mask })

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
		n := 0
		if looksLikeJSON(content) {
			if out, c, ok := r.json([]byte(content)); ok {
				content, n = string(out), c
			} else {
				content, n = r.Text(content)
			}
		} else {
			content, n = r.Text(content)
		}
		if n > 0 {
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
		if r.sensitive(key) {
			if value != Mask {
				masked, n = Mask, 1
			}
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
	w := &jsonWriter{r: r, dec: dec}
	if err := w.value(); err != nil {
		return nil, 0, false
	}
	if w.masked == 0 {
		return body, 0, true
	}
	return w.out.Bytes(), w.masked, true
}

type jsonWriter struct {
	r      *Redactor
	dec    *json.Decoder
	out    bytes.Buffer
	masked int
}

func (w *jsonWriter) value() error {
	tok, err := w.dec.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '{' {
			return w.object()
		}
		return w.array()
	case string:
		s, n := w.r.stringValue(t)
		w.masked += n
		return w.write(s)
	default: // json.Number, bool or nil
		return w.write(t)
	}
}

func (w *jsonWriter) object() error {
	w.out.WriteByte('{')
	for first := true; w.dec.More(); first = false {
		if !first {
			w.out.WriteByte(',')
		}
		tok, err := w.dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		if err := w.write(key); err != nil {
			return err
		}
		w.out.WriteByte(':')
		if w.r.sensitive(key) {
			err = w.secret()
		} else {
			err = w.value()
		}
		if err != nil {
			return err
		}
	}
	_, err := w.dec.Token() // closing brace
	w.out.WriteByte('}')
	return err
}

func (w *jsonWriter) array() error {
	w.out.WriteByte('[')
	for first := true; w.dec.More(); first = false {
		if !first {
			w.out.WriteByte(',')
		}
		if err := w.value(); err != nil {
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
	w.masked++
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
