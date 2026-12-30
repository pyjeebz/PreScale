package redact

import (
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
	})
}
