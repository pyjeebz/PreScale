package store

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/pyjeebz/prescale/internal/redact"
)

func TestCompressedBodies(t *testing.T) {
	s := Open(t.TempDir(), nil)
	brotli := func(h *http.Header, b *Body, body string) {
		*h, *b = http.Header{"Content-Encoding": {"br"}}, Body(body)
	}
	for _, tt := range []struct {
		name   string
		change func(*Flow)
		want   string // in the error
	}{
		{"a call without its body", func(f *Flow) { brotli(&f.Calls[0].Request.Header, &f.Calls[0].Request.Body, "") }, ""},
		{"a call with it", func(f *Flow) { brotli(&f.Calls[0].Request.Header, &f.Calls[0].Request.Body, "x") }, "the body of call 1 is compressed with br"},
		{"an answer", func(f *Flow) { brotli(&f.Calls[0].Response.Header, &f.Calls[0].Response.Body, "") }, "the answer to call 1 is"},
		{"the request", func(f *Flow) { brotli(&f.Trigger.Request.Header, &f.Trigger.Request.Body, "") }, "send it without compression, or with gzip"},
		{"the reply without its body", func(f *Flow) { brotli(&f.Trigger.Response.Header, &f.Trigger.Response.Body, "") }, ""},
	} {
		f := sampleFlow()
		tt.change(&f)
		_, _, err := s.SaveFlow(f)
		if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
}

// Newer versions know more secrets. The app's calls are masked in the new way, so the
// addresses in an old recording have to be too, or no fault would find its call.
func TestLoadFlowMasksAddresses(t *testing.T) {
	s := Open(t.TempDir(), nil)
	path, saved, err := s.SaveFlow(sampleFlow())
	if err != nil {
		t.Fatal(err)
	}
	const address = "https://hooks.test/services/T00000000/B00000000/"
	saved.Calls[0].Request.URL = address + "SECRET"
	saved.Trigger.Request.Body = Body(`{"pass":"the app needs this"}`)
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadFlow(saved.Name)
	if err != nil {
		t.Fatal(err)
	}
	if u := got.Calls[0].Request.URL; u != address+redact.Mask {
		t.Errorf("the address is %s", u)
	}
	if !reflect.DeepEqual(got.Trigger, saved.Trigger) {
		t.Errorf("the request changed to %+v", got.Trigger)
	}
}
