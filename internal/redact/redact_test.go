package redact

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// Built at run time so secret scanners don't flag this file.
var (
	stripeKey = "sk" + "_live_" + strings.Repeat("a1B2", 6)
	jwt       = "eyJ" + strings.Repeat("a", 12) + "." + strings.Repeat("b", 12) + "." + strings.Repeat("c", 12)
	awsKey    = "AKIA" + strings.Repeat("Q", 16)
)

func TestHeader(t *testing.T) {
	r := New("X-Tenant-Pin")
	in := http.Header{
		"Authorization":        {"Bearer abc"},
		"X-Api-Key":            {"k1"},
		"Stripe-Signature":     {"t=1,v1=abc"},
		"X-Hub-Signature-256":  {"sha256=abc"},
		"Cookie":               {"session=1"},
		"Set-Cookie":           {"a=1", "b=2"},
		"X-Tenant-Pin":         {"1234"},
		"Referer":              {"https://a.test/?token=abc&page=2"},
		"Idempotency-Key":      {"order-1"},
		"X-Ratelimit-Tokens":   {"5000"},
		"Retry-After":          {"2"},
		"Content-Type":         {"application/json"},
		"X-Goog-Api-Key-Empty": {""},
	}
	got, n := r.Header(in)
	want := http.Header{
		"Authorization":        {Mask},
		"X-Api-Key":            {Mask},
		"Stripe-Signature":     {Mask},
		"X-Hub-Signature-256":  {Mask},
		"Cookie":               {Mask},
		"Set-Cookie":           {Mask, Mask},
		"X-Tenant-Pin":         {Mask},
		"Referer":              {"https://a.test/?token=" + Mask + "&page=2"},
		"Idempotency-Key":      {"order-1"},
		"X-Ratelimit-Tokens":   {"5000"},
		"Retry-After":          {"2"},
		"Content-Type":         {"application/json"},
		"X-Goog-Api-Key-Empty": {""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Header:\n got %v\nwant %v", got, want)
	}
	if n != 9 {
		t.Errorf("masked %d values, want 9", n)
	}
	if in.Get("Authorization") != "Bearer abc" {
		t.Error("Header changed its input")
	}
}

func TestBody(t *testing.T) {
	const jsonType, formType = "application/json", "application/x-www-form-urlencoded"
	tests := []struct {
		name, contentType, in, want string
		n                           int
	}{
		{
			"named fields at any depth", jsonType,
			`{"user":{"password":"p","apiKey":"k","name":"Ada"},"list":[{"client_secret":"s"}]}`,
			`{"user":{"password":"[REDACTED]","apiKey":"[REDACTED]","name":"Ada"},"list":[{"client_secret":"[REDACTED]"}]}`, 3,
		},
		{
			"objects and lists under a secret name stay what they are", jsonType,
			`{"token":{"id":1,"name":"n","more":[{"a":"b","ok":true}],"pin_token":2},"secret":[1,2],"password":123}`,
			`{"token":{"id":1,"name":"[REDACTED]","more":[{"a":"[REDACTED]","ok":true}],"pin_token":"[REDACTED]"},"secret":["[REDACTED]","[REDACTED]"],"password":"[REDACTED]"}`, 6,
		},
		{
			"an object under a harmless name", jsonType,
			`{"card":{"brand":"visa","number":"1","cvc":"2"},"password":{"min_length":8,"required":true}}`,
			`{"card":{"brand":"visa","number":"[REDACTED]","cvc":"[REDACTED]"},"password":{"min_length":8,"required":true}}`, 2,
		},
		{
			"a value before its name", jsonType,
			`{"env":[{"value":"v","type":"x","key":"DB_PASSWORD"},{"value":"v","key":"REGION"},{"value":{"a":["v"]},"b":{"name":"n"},"name":"token"}]}`,
			`{"env":[{"value":"[REDACTED]","type":"x","key":"DB_PASSWORD"},{"value":"v","key":"REGION"},{"value":{"a":["[REDACTED]"]},"b":{"name":"n"},"name":"token"}]}`, 2,
		},
		{
			"empty values stay", jsonType,
			`{"token":null,"password":"","secret":false,"cookie":{},"signature":[]}`, `{"token":null,"password":"","secret":false,"cookie":{},"signature":[]}`, 0,
		},
		{
			"key order and exact numbers survive", jsonType,
			`{"z":12345678901234567890,"a":1.10,"token":"x","html":"<b>&"}`,
			`{"z":12345678901234567890,"a":1.10,"token":"[REDACTED]","html":"<b>&"}`, 1,
		},
		{
			"token counts and page cursors stay", jsonType,
			`{ "max_tokens": 10, "usage": {"input_tokens": 5}, "nextPageToken": "c2" }`,
			`{ "max_tokens": 10, "usage": {"input_tokens": 5}, "nextPageToken": "c2" }`, 0,
		},
		{
			"JSON inside a string, as in tool-call arguments", jsonType,
			`{"arguments":"{\"password\":\"p\",\"city\":\"Lagos\"}"}`,
			`{"arguments":"{\"password\":\"[REDACTED]\",\"city\":\"Lagos\"}"}`, 1,
		},
		{
			"secret-looking values under any name", jsonType,
			`{"note":"use ` + stripeKey + ` or ` + jwt + `","id":"` + awsKey + `"}`,
			`{"note":"use [REDACTED] or [REDACTED]","id":"[REDACTED]"}`, 3,
		},
		{
			"form fields", formType,
			"amount=100&card%5Bnumber%5D=4242&user%5Bpassword%5D=p&note=a+b",
			"amount=100&card%5Bnumber%5D=%5BREDACTED%5D&user%5Bpassword%5D=%5BREDACTED%5D&note=a+b", 2,
		},
		{
			"server-sent events", "text/event-stream",
			"event: x\r\ndata: {\"token\":\"t\",\"n\":1}\r\n\r\ndata: [DONE]\n\n",
			"event: x\r\ndata: {\"token\":\"[REDACTED]\",\"n\":1}\r\n\r\ndata: [DONE]\n\n", 1,
		},
		{
			"cut-off JSON", jsonType,
			`{"api_key": "k", "name": "Ad`, `{"api_key": "[REDACTED]", "name": "Ad`, 1,
		},
		{
			"private key across lines", "text/plain",
			"key:\n-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----\nend",
			"key:\n[REDACTED]\nend", 1,
		},
		{"binary is untouched", "image/png", "\xff\xfe\x00token=abc", "\xff\xfe\x00token=abc", 0},
		{"ordinary prose", "text/plain", "The bearer of this note has a basic secret.", "The bearer of this note has a basic secret.", 0},
	}
	r := New()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, n := r.Body(tt.contentType, []byte(tt.in))
			if string(got) != tt.want || n != tt.n {
				t.Errorf("Body:\n got %s (%d)\nwant %s (%d)", got, n, tt.want, tt.n)
			}
			// Redacting twice must change nothing more.
			again, n := r.Body(tt.contentType, got)
			if string(again) != string(got) || n != 0 {
				t.Errorf("second pass changed the body to %s (%d)", again, n)
			}
		})
	}
}

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.test/v1?key=1&api_key=abc":        "https://api.test/v1?key=1&api_key=" + Mask,
		"postgres://app:hunter2@localhost:5432/db":     "postgres://app:" + Mask + "@localhost:5432/db",
		"Bearer abcdefghijklmnopqrstuvwxyz":            "Bearer " + Mask,
		"http://127.0.0.1:8080/checkout?cart=c1&qty=2": "http://127.0.0.1:8080/checkout?cart=c1&qty=2",
	} {
		if got, _ := New().Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestArgs(t *testing.T) {
	in := []string{"./app", "--port", "8080", "--api-key", "abc", "--token=xyz", "DB_PASSWORD=p", "--secret", "--verbose"}
	want := []string{"./app", "--port", "8080", "--api-key", Mask, "--token=" + Mask, "DB_PASSWORD=" + Mask, "--secret", "--verbose"}
	got, n := New().Args(in)
	if !reflect.DeepEqual(got, want) || n != 3 {
		t.Errorf("Args = %q (%d), want %q (3)", got, n, want)
	}
}

func TestDecoy(t *testing.T) {
	if got, ok := Decoy(stripeKey); !ok || got != "sk"+"_live_"+strings.Repeat("0", 24) {
		t.Errorf("Decoy(Stripe key) = %q, %v", got, ok)
	}
	for _, keep := range []string{jwt, "hunter2", "http://127.0.0.1:8080", "whsec" + "_" + strings.Repeat("a", 24), "sk"} {
		if got, ok := Decoy(keep); ok || got != keep {
			t.Errorf("Decoy(%q) = %q, %v; an app may need this one", keep, got, ok)
		}
	}
}

func FuzzBody(f *testing.F) {
	f.Add("application/json", `{"password":"p","a":[1,{"b":"c"}]}`)
	f.Add("text/event-stream", "data: {\"token\":\"t\"}\n\n")
	f.Add("application/x-www-form-urlencoded", "token=a&b=%zz")
	f.Add("multipart/form-data; boundary=x", "--x\r\nContent-Disposition: form-data; name=\"pass\"\r\n\r\np\r\n--x--")
	f.Add("text/xml", "<a><Password>p</Password><![CDATA[x]]></a>")
	f.Add("text/plain", "{ 'password': 'p', url: \"postgres://u:p@h/x?token=t\", tokens: [1, 'a'], \"b\": \"\\\"sig\\\":\\\"x\\\"\"")
	f.Add("", "caf\xe9 pass=x \x00")
	f.Add("application/yaml", "name=\"a,value=b, token: {'x': [1]}\nkey: password\nvalue: x")
	r := New()
	f.Fuzz(func(t *testing.T, contentType, body string) {
		once, n := r.Body(contentType, []byte(body))
		if n == 0 && string(once) != body {
			t.Fatalf("reported no change but turned %q into %q", body, once)
		}
		// A replay compares a call that was masked once with one that was masked twice.
		if twice, _ := r.Body(contentType, once); string(twice) != string(once) {
			t.Fatalf("a second pass turned %q into %q (it began as %q)", once, twice, body)
		}
	})
}
