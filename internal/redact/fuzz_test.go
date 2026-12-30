package redact

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Whatever a body or an app's output looks like, masking must not crash, and doing it twice
// must change nothing more, or a replay couldn't find the recorded call.
func FuzzMasking(f *testing.F) {
	for _, s := range []string{
		`{"password":"x","a":[{"name":"token","value":"y"}]}`, "password=x&card[number]=4242424242424242", "password: 'x'\n'token' => \"y\"",
		"<Password><![CDATA[x]]></Password>", "postgres://u:p/w@h/db?sslkey=1", "https://h/a?key=abcdefghijklmnopqrst1&next=https%3A%2F%2Fh%3Ftoken%3Dz",
		"--b\r\nContent-Disposition: form-data; name=\"pass\"\r\n\r\nx\r\n--b--", "Authorization: Basic dTpwYXNz", "{ 'x-api-key': 'k', auth: { token: \"t\\\"\" } }", "\x00\x05token\x01secret=\xff",
		`{"value":"x","key":"token","token":{"a":[{"b":"0a1b2c3d4e"}],"n":1},"next":"/x/0a1b2c3d4e?made-up-0a1b2c3d"}`, "a=made-up-0a1b2c3d&token=0a1b%2F2c3d&0a1b/2c3d",
		"<a:Number>4242424242424242</a:Number> 4242424242424242",
		"{\"password\"::x\",\"a\":[{\"name\":\xff\x7f\xff\xefen\",\x1a\x1a\x1alue\"\"\"y\"}]}",
	} {
		f.Add(s, "multipart/form-data; boundary=b")
		f.Add(s, "")
	}
	r := New("email")
	f.Fuzz(func(t *testing.T, s, kind string) {
		defer func(began time.Time) {
			if took := time.Since(began); took > 2*time.Second {
				t.Errorf("%d bytes took %v", len(s), took)
			}
		}(time.Now())
		r.Output(s)
		once, _ := r.Body(kind, []byte(s))
		if twice, _ := r.Body(kind, once); string(twice) != string(once) {
			t.Errorf("body as %q:\n%q\nbecame %q\nthen   %q", kind, s, once, twice)
		}
		address := "/" + strings.ReplaceAll(s, "#", "")
		a, _ := r.URL(address)
		if b, _ := r.URL(a); a != b {
			t.Errorf("address %q\nbecame %q\nthen   %q", address, a, b)
		}

		// A recording also masks what was masked elsewhere. The same call, live, has to look
		// like the recorded one.
		h := http.Header{"Content-Type": {kind}, "X-Api-Key": {"made-up-0a1b2c3d"}}
		known := r.Learn(func(r *Redactor) { r.Header(h); r.URL(address); r.Body(kind, []byte(s)) })
		saved, _ := known.Body(kind, once)
		if again, _ := known.Body(kind, saved); string(again) != string(saved) {
			t.Errorf("body as %q:\n%q\nwas saved as %q\nand then as   %q", kind, s, saved, again)
		}
		savedAddress, _ := known.URL(a)
		a1, b1 := r.Call(address, h, []byte(s))
		if a2, b2 := r.Call(savedAddress, http.Header{"Content-Type": {kind}}, saved); a1 != a2 || b1 != b2 {
			t.Errorf("a call to %q as %q with %q\nlooks like %q %q\nrecorded:  %q %q", address, kind, s, a1, b1, a2, b2)
		}
	})
}
