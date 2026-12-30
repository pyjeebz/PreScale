package redact

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func learned(r *Redactor, texts ...string) *Redactor {
	return r.Learn(func(r *Redactor) {
		for _, s := range texts {
			r.Body("", []byte(s))
		}
	})
}

func TestLearnedValuesAreMaskedEverywhere(t *testing.T) {
	const token, odd = "c3f9a81be2d4", "a1/b2+c3d4=="
	r := learned(New(), `{"checkout_token":"`+token+`","password":"`+odd+`"}`)
	for _, tt := range []struct{ kind, in, want string }{
		{"application/json", `{"id":"` + token + `","` + token + `":1,"s":"{\"x\":\"a-` + token + `\"}","o":"a1\/b2\u002bc3d4=="}`, `{"id":"[REDACTED]","[REDACTED]":1,"s":"{\"x\":\"a-[REDACTED]\"}","o":"[REDACTED]"}`},
		{"application/x-www-form-urlencoded", "id=" + token + "&o=a1%2Fb2%2Bc3d4%3D%3D&x[" + token + "]=1&y=2", "id=%5BREDACTED%5D&o=%5BREDACTED%5D&x[[REDACTED]]=1&y=2"},
		{"application/x-www-form-urlencoded", token, "[REDACTED]"},
		{"text/event-stream", "id: " + token + "\ndata: {\"id\":\"" + token + "\"}\n\n", "id: [REDACTED]\ndata: {\"id\":\"[REDACTED]\"}\n\n"},
		{"text/xml", "<Id>" + token + "</Id>", "<Id>[REDACTED]</Id>"},
		{"multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data; name=\"f\"; filename=\"" + token + ".pdf\"\r\n\r\nx\r\n--b--", "--b\r\nContent-Disposition: form-data; name=\"f\"; filename=\"[REDACTED].pdf\"\r\n\r\nx\r\n--b--"},
		{"application/x-protobuf", "\x0a\x0c" + token + "\x01", "\x0a\x0c[REDACTED]**\x01"},
	} {
		got, n := r.Body(tt.kind, []byte(tt.in))
		if string(got) != tt.want || n == 0 {
			t.Errorf("%s:\n got %s (%d)\nwant %s", tt.kind, got, n, tt.want)
		}
		if again, n := r.Body(tt.kind, got); string(again) != string(got) || n != 0 {
			t.Errorf("a second pass changed\n%s\nto\n%s", got, again)
		}
	}
	for in, want := range map[string]string{
		"https://pay.test/checkouts/" + token + "/complete?next=" + token + "&" + token + "=1":            "https://pay.test/checkouts/[REDACTED]/complete?next=[REDACTED]&[REDACTED]=1",
		"https://pay.test/f/a1%2Fb2%2Bc3d4%3D%3D/x?u=https%3A%2F%2Fh%2Fa%3Fb%3D1%26c%3D" + token + "%26d": "https://pay.test/f/[REDACTED]/x?u=https%3A%2F%2Fh%2Fa%3Fb%3D1%26c%3D[REDACTED]%26d",
		"/checkouts/" + token: "/checkouts/[REDACTED]",
		// A replay has to know which service was called.
		"https://" + token + ".pay.test/x": "https://" + token + ".pay.test/x",
	} {
		if got, _ := r.URL(in); got != want {
			t.Errorf("URL:\n got %s\nwant %s", got, want)
		}
	}
	if h, _ := r.Header(http.Header{"Location": {"https://pay.test/c/" + token}}); h.Get("Location") != "https://pay.test/c/[REDACTED]" {
		t.Errorf("Header: %v", h)
	}
	if args, _ := r.Args([]string{"app", "--id", token, "ID=" + token}); !slices.Equal(args, []string{"app", "--id", Mask, "ID=" + Mask}) {
		t.Errorf("Args: %q", args)
	}
}

// A value that means something else in another place must not be blanked there.
func TestWhatIsLearned(t *testing.T) {
	for _, body := range []string{
		`{"token":"KEEP"}`, `{"password":"a1b2c3d"}`, `{"pass":"true","token":"undefined","secret":"production"}`, `{"token":"WrappedEther"}`, `{"token":"CUSTOMER_SUPPORT"}`,
		`{"password":123456789012}`, `{"otp":"12345678"}`, `{"token":"2026-12-30T09:18:12.123Z"}`, `{"token":"+1 (555) 123-4567"}`, `{"password":["This field is required."]}`,
		`{"credentials":{"region":"us-east-1","algorithm":"AWS4-HMAC-SHA256","url":"https://api9.shop.test","name":"visa-1234","at":"20261230T091812Z"}}`,
	} {
		r := learned(New(), body)
		if len(r.known) != 0 {
			t.Errorf("%s: %q would be masked everywhere", body, r.known)
		}
	}
	for body, want := range map[string]string{
		`{"token":"c3f9a81be2d4"}`: "c3f9a81be2d4", `{"password":"hunter2-made-up"}`: "hunter2-made-up", `{"token":"tok_123456789"}`: "tok_123456789", `{"secret":"wJalrXUtnFeMI"}`: "wJalrXUtnFeMI",
		`{"authorization":{"code":"AUTH_8dfhjjdt","type":"visa"}}`: "AUTH_8dfhjjdt", `{"pan":"4242424242424242"}`: "4242424242424242",
		"Authorization: Bearer tok_123456789\n": "tok_123456789", `{"cookie":"theme=dark; sid=c3f9a81be2d4; Path=/"}`: "c3f9a81be2d4",
		`{"note":"` + stripeKey + `"}`: stripeKey, "postgres://app:p%2B1a2b3c4d@db/x": "p+1a2b3c4d", `{"token":"https://h1.test/i/9f8e7d6c5b"}`: "i/9f8e7d6c5b",
	} {
		if r := learned(New(), body); !slices.Contains(r.known, want) {
			t.Errorf("%s: only %q would be masked everywhere", body, r.known)
		}
	}
}

func TestLearningOrder(t *testing.T) {
	bodies := []string{`{"token":"aa11bb22"}`, `{"token":"aa11bb22cc33"}`, `{"token":"zz99aa11bb22"}`, `{"token":"22cc33dd44ee"}`}
	const in = "aa11bb22cc33 aa11bb22 zz99aa11bb22cc33dd44ee"
	want, _ := learned(New(), bodies...).Text(in)
	if !strings.HasPrefix(want, "[REDACTED] [REDACTED] ") {
		t.Errorf("a longer value was found too late: %q", want)
	}
	for range 20 {
		bodies = append(bodies[1:], bodies[0])
		slices.Reverse(bodies[1:])
		if got, _ := learned(New(), bodies...).Text(in); got != want {
			t.Fatalf("after %q:\n got %q\nwant %q", bodies, got, want)
		}
	}
}

// The app gets the mask from a recorded answer, and clients write it in different ways.
func TestCall(t *testing.T) {
	r := New()
	form := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	for _, tt := range []struct {
		why, address, body string // as they were recorded
		h                  http.Header
		live               [][2]string
	}{
		{"path", "/c/[REDACTED]/done?", "", nil, [][2]string{{"/c/%5BREDACTED%5D/done?", ""}, {"/c/%5bREDACTED%5d/done?", ""}}},
		{"query", "/c?id=[REDACTED]&n=1", "", nil, [][2]string{{"/c?id=%5BREDACTED%5D&n=1", ""}}},
		{"JSON", "/c?", `{"id":"[REDACTED]"}`, nil, [][2]string{{"/c?", `{"id":"[REDACTED]"}`}}},
		{"form", "/c?", "id=%5BREDACTED%5D", form, [][2]string{{"/c?", "id=[REDACTED]"}, {"/c?", "id=%5bREDACTED%5d"}}},
		{"the app's own key", "/v1/[REDACTED]/send?k=[REDACTED]", `{"key":"[REDACTED]","n":1}`, nil, [][2]string{{"/v1/made-up%2F0a1b2c/send?k=made-up/0a1b2c", `{"key":"made-up/0a1b2c","n":1}`}}},
		{"the same, only in JSON", "/c?", `{"key":"[REDACTED]"}`, nil, [][2]string{{"/c?", `{"key":"made-up\/0a1b2c"}`}}},
		{"an object, as older recordings have it", "/c?", `{"n":1,"srcToken":"[REDACTED]"}`, nil, [][2]string{
			{"/c?", `{"n":1,"srcToken":{"symbol":"USDC","decimals":6}}`}, {"/c?", `{"n":1,"srcToken":{"symbol":"[REDACTED]","decimals":6}}`}}},
	} {
		wantAddress, wantBody := r.Call(tt.address, tt.h, []byte(tt.body))
		for _, l := range tt.live {
			h := http.Header{"Authorization": {"Bearer made-up/0a1b2c"}, "Content-Type": tt.h["Content-Type"]}
			if address, body := r.Call(l[0], h, []byte(l[1])); address != wantAddress || body != wantBody {
				t.Errorf("%s: %q looks like %s %s, and the recorded call like %s %s", tt.why, l, address, body, wantAddress, wantBody)
			}
		}
	}
}

func TestName(t *testing.T) {
	r := learned(New(), `{"token":"tok_0a1b2c3d4e5f60718293","secret":"checkout-1a2b3c","password":"!!v1!!##"}`)
	long := "api-v1-customers-and-their-invitations-accepted-tok-0a1b2c3d4e5f60718293"
	for in, want := range map[string]string{
		"invites-tok-0a1b2c3d4e5f60718293-accept": "invites-accept", "tok_0a1b2c3d4e5f60718293": "", "checkout": "checkout", "api--x": "api--x", "api-v1-x": "api-v1-x",
		long[:64]: "api-v1-customers-and-their-invitations-accepted",
	} {
		if got := r.Name(in); got != want {
			t.Errorf("%s became %q, want %q", in, got, want)
		}
	}
}

// A shop often has the cart's ID in a cookie. It has to stay readable in the body, or all
// copies would be the same customer.
func TestIDsInCookiesAreNotLearned(t *testing.T) {
	r := New().Learn(func(r *Redactor) {
		r.Header(http.Header{"Cookie": {"cart_id=9f8e7d6c5b; sid=0a1b2c3d4e"}})
	})
	got, _ := r.Body("", []byte(`{"cart_id":"9f8e7d6c5b","from":"0a1b2c3d4e"}`))
	if want := `{"cart_id":"9f8e7d6c5b","from":"[REDACTED]"}`; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
