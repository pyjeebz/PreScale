package store

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pyjeebz/prescale/internal/redact"
)

// Flow is one recorded happy path: what came in, and the calls the app made
// because of it, in order.
type Flow struct {
	SchemaVersion   string     `json:"schema_version"`
	PrescaleVersion string     `json:"prescale_version"`
	Name            string     `json:"name"`
	RecordedAt      time.Time  `json:"recorded_at"`
	Target          FlowTarget `json:"target"`
	// Startup holds calls the app made before the request arrived, such as fetching
	// settings. The app needs the same answers to start again.
	Startup []Call   `json:"startup,omitempty"`
	Trigger Exchange `json:"trigger"`
	Calls   []Call   `json:"calls"`
	// Parallel is true when the app made a call while another was in progress.
	Parallel   bool `json:"parallel"`
	Redactions int  `json:"redactions"`
}

// FlowTarget says how the app was started. The environment is never saved.
type FlowTarget struct {
	Command []string `json:"command"`
	Port    int      `json:"port"`
}

// Call is one outbound call the app made.
type Call struct {
	Seq      int    `json:"seq"`
	Seam     string `json:"seam"`
	OffsetMS int64  `json:"offset_ms"`
	Exchange
	// Statement is set for a call to a database, which has no request and response.
	Statement *Statement `json:"statement,omitempty"`
}

// Name says what was called, such as "POST https://api.test/v1/charges" or "INSERT orders".
func (c Call) Name() string {
	if c.Statement != nil {
		return c.Statement.Operation
	}
	return c.Request.Method + " " + c.Request.URL
}

// Statement is a recorded SQL statement. Its values are never saved.
type Statement struct {
	Operation string `json:"operation"` // such as "INSERT orders"
	SQL       string `json:"sql"`
	Shape     string `json:"shape"`
}

// Exchange is a request and its response.
type Exchange struct {
	Request    Request  `json:"request,omitzero"`
	Response   Response `json:"response,omitzero"`
	DurationMS int64    `json:"duration_ms"`
}

// Request is a recorded HTTP request.
type Request struct {
	Method string      `json:"method"`
	URL    string      `json:"url"`
	Header http.Header `json:"header,omitempty"`
	Body   Body        `json:"body,omitempty"`
}

// Response is a recorded HTTP response.
type Response struct {
	Status int         `json:"status"`
	Header http.Header `json:"header,omitempty"`
	Body   Body        `json:"body,omitempty"`
}

// Body is saved as plain text when it can be, so people and agents can read it,
// and as {"base64": "..."} when it is binary.
type Body []byte

type binaryBody struct {
	Base64 string `json:"base64"`
}

// MarshalJSON implements json.Marshaler.
func (b Body) MarshalJSON() ([]byte, error) {
	if !utf8.Valid(b) {
		return json.Marshal(binaryBody{base64.StdEncoding.EncodeToString(b)})
	}
	return json.Marshal(string(b))
}

// UnmarshalJSON implements json.Unmarshaler.
func (b *Body) UnmarshalJSON(data []byte) error {
	if bytes.HasPrefix(data, []byte("{")) {
		var bin binaryBody
		if err := json.Unmarshal(data, &bin); err != nil {
			return err
		}
		decoded, err := base64.StdEncoding.DecodeString(bin.Base64)
		*b = decoded
		return err
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	*b = Body(s)
	return nil
}

// scrubbed returns a copy of f with every secret masked. What is masked in one place is then
// masked everywhere: a token from an answer can be in the address of the next call.
func (f Flow) scrubbed(r *redact.Redactor) Flow {
	r = r.Learn(func(r *redact.Redactor) { f = f.scrubbedOnce(r) })
	if name := r.Name(f.Name); name != f.Name {
		if f.Name = name; CheckName(name) != nil {
			f.Name = "flow" // nothing else was in it
		}
	}
	return f.scrubbedOnce(r)
}

func (f Flow) scrubbedOnce(r *redact.Redactor) Flow {
	var n, total int
	f.Target.Command, total = r.Args(f.Target.Command)
	f.Trigger, n = f.Trigger.scrubbed(r)
	total += n

	scrub := func(in []Call) []Call {
		out := make([]Call, len(in))
		for i, c := range in {
			c.Exchange, n = c.Exchange.scrubbed(r)
			total += n
			if c.Statement != nil {
				st := *c.Statement
				st.SQL, n = r.Text(st.SQL)
				total += n
				c.Statement = &st
			}
			out[i] = c
		}
		return out
	}
	f.Calls = scrub(f.Calls)
	if len(f.Startup) > 0 {
		f.Startup = scrub(f.Startup)
	}
	f.Redactions += total
	return f
}

func (e Exchange) scrubbed(r *redact.Redactor) (Exchange, int) {
	var n [5]int
	e.Request.URL, n[0] = r.URL(e.Request.URL)
	e.Request.Body, n[1] = r.Body(e.Request.Header.Get("Content-Type"), e.Request.Body)
	e.Response.Body, n[2] = r.Body(e.Response.Header.Get("Content-Type"), e.Response.Body)
	e.Request.Header, n[3] = r.Header(e.Request.Header)
	e.Response.Header, n[4] = r.Header(e.Response.Header)
	return e, n[0] + n[1] + n[2] + n[3] + n[4]
}

func (f *Flow) validate() error {
	if err := CheckName(f.Name); err != nil {
		return err
	}
	if f.Trigger.Request.Method == "" || f.Trigger.Request.URL == "" {
		return errors.New("flow has no inbound request")
	}
	// A compressed body can't be searched for secrets, so it is never saved. A call can be
	// recognized without its body, and nobody reads the app's own reply again. But a replay
	// can't do without the request, or without the answer to a call.
	check := func(what string, h http.Header, body Body, needed bool) error {
		if enc := Compression(h); enc != "" && (needed || len(body) > 0) {
			return fmt.Errorf("%s is compressed with %s, so it can't be searched for secrets", what, enc)
		}
		return nil
	}
	errs := []error{
		check("the app's reply", f.Trigger.Response.Header, f.Trigger.Response.Body, false),
	}
	if err := check("the request", f.Trigger.Request.Header, f.Trigger.Request.Body, true); err != nil {
		errs = append(errs, fmt.Errorf("%w; send it without compression, or with gzip", err))
	}
	for _, c := range slices.Concat(f.Startup, f.Calls) {
		errs = append(errs,
			check(fmt.Sprintf("the body of call %d", c.Seq), c.Request.Header, c.Request.Body, false),
			check(fmt.Sprintf("the answer to call %d", c.Seq), c.Response.Header, c.Response.Body, true))
	}
	return errors.Join(errs...)
}

// Compression says how a body is compressed, or "" if it isn't. In a recording, that means
// the body was left out.
func Compression(h http.Header) string {
	enc := strings.ToLower(h.Get("Content-Encoding"))
	if enc == "identity" || enc == "aws-chunked" { // the second only adds signatures
		return ""
	}
	return enc
}
