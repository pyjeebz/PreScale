package store

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	Trigger         Exchange   `json:"trigger"`
	Calls           []Call     `json:"calls"`
	Redactions      int        `json:"redactions"`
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
}

// Exchange is a request and its response.
type Exchange struct {
	Request    Request  `json:"request"`
	Response   Response `json:"response"`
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

// scrubbed returns a copy of f with every secret masked.
func (f Flow) scrubbed(r *redact.Redactor) Flow {
	var n, total int
	f.Target.Command, total = r.Args(f.Target.Command)
	f.Trigger, n = f.Trigger.scrubbed(r)
	total += n

	calls := make([]Call, len(f.Calls))
	for i, c := range f.Calls {
		c.Exchange, n = c.Exchange.scrubbed(r)
		total += n
		calls[i] = c
	}
	f.Calls = calls
	f.Redactions += total
	return f
}

func (e Exchange) scrubbed(r *redact.Redactor) (Exchange, int) {
	var n [5]int
	e.Request.URL, n[0] = r.Text(e.Request.URL)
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
	check := func(where string, h http.Header) error {
		// A compressed body can't be searched for secrets, so refuse to save it.
		if enc := strings.ToLower(h.Get("Content-Encoding")); enc != "" && enc != "identity" {
			return fmt.Errorf("%s has a %s-encoded body; decode it before saving so secrets can be masked", where, enc)
		}
		return nil
	}
	errs := []error{
		check("inbound request", f.Trigger.Request.Header),
		check("inbound response", f.Trigger.Response.Header),
	}
	for _, c := range f.Calls {
		where := fmt.Sprintf("call %d", c.Seq)
		errs = append(errs, check(where+" request", c.Request.Header), check(where+" response", c.Response.Header))
	}
	return errors.Join(errs...)
}
