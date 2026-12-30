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

// A token from one answer is in the address of the next call, and may have been anywhere.
func TestMaskedValuesAreMaskedEverywhere(t *testing.T) {
	const token, invite = "c3f9a81be2d4", "9f8e7d6c5b4a39281706aabb"
	in := sampleFlow()
	in.Name = "invites-" + invite + "-accept"
	in.Target.Command = []string{"./app", "--checkout", token}
	in.Trigger.Request.URL = "http://127.0.0.1:8080/invites/" + invite + "/accept"
	in.Trigger.Request.Body = Body(`{"token":"` + invite + `","password":"checkout","pass":"true","otp":"1800","page":"checkout"}`)
	in.Trigger.Response.Body = Body(`{"next":"/c/` + token + `"}`)
	in.Startup[0].Request.URL = "https://api.test/invites?last=" + invite
	call := in.Calls[0]
	call.Request.URL, call.Request.Header = "https://api.test/checkouts/"+token+"/complete?for="+invite, http.Header{"Idempotency-Key": {"pay-" + token}}
	call.Request.Body = Body(`{"ref":"` + token + `","amount":1800,"paid":true}`)
	answer := in.Calls[0] // the name comes last
	answer.Response = Response{Status: 200, Header: http.Header{"Location": {"/checkouts/" + token}}, Body: Body(`{"value":"` + token + `","name":"checkout_token"}`)}
	query := Call{Seq: 3, Seam: "pg", Statement: &Statement{Operation: "SELECT checkouts", SQL: "SELECT 1 -- " + token}}
	in.Calls = []Call{call, answer, query}

	s := Open(t.TempDir(), nil)
	path, saved, err := s.SaveFlow(in)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if text := path + string(raw); strings.Contains(text, token) || strings.Contains(text, invite) {
		t.Errorf("a token reached disk in %s:\n%s", path, raw)
	}
	for _, tt := range [][2]string{
		{saved.Name, "invites-accept"},
		{saved.Trigger.Request.URL, "http://127.0.0.1:8080/invites/[REDACTED]/accept"},
		// Short values and ordinary words stay where they mean something else.
		{string(saved.Trigger.Request.Body), `{"token":"[REDACTED]","password":"[REDACTED]","pass":"[REDACTED]","otp":"[REDACTED]","page":"checkout"}`},
		{saved.Calls[0].Request.URL, "https://api.test/checkouts/[REDACTED]/complete?for=[REDACTED]"},
		{string(saved.Calls[0].Request.Body), `{"ref":"[REDACTED]","amount":1800,"paid":true}`},
		{saved.Calls[0].Request.Header.Get("Idempotency-Key"), "pay-[REDACTED]"},
		{saved.Calls[2].Name(), "SELECT checkouts"},
	} {
		if tt[0] != tt[1] {
			t.Errorf("saved %s\nwant  %s", tt[0], tt[1])
		}
	}
	got, err := s.LoadFlow(saved.Name)
	if err != nil || !reflect.DeepEqual(got, saved) {
		t.Errorf("loaded %+v (%v)\nwant   %+v", got, err, saved)
	}
	if _, again, err := s.SaveFlow(saved); err != nil || !reflect.DeepEqual(again, saved) {
		t.Errorf("saving it again gave %+v (%v)\nwant %+v", again, err, saved)
	}

	in.Name = invite
	if _, saved, err = s.SaveFlow(in); err != nil || saved.Name != "flow" {
		t.Errorf("a flow with nothing but a token as its name is called %q (%v)", saved.Name, err)
	}
}
