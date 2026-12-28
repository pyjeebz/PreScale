// Package redact removes secrets from recorded traffic before it reaches disk.
//
// It works in two ways. Values stored under a sensitive name ("authorization",
// "api_key") are always masked. Values that look like a secret (a JWT, a Stripe
// key) are masked wherever they appear.
//
// Known limit: a secret split across several streamed chunks can't be spotted by
// its shape, because no single chunk holds all of it.
package redact

import (
	"net/http"
	"regexp"
	"strings"
)

// Mask replaces every secret.
const Mask = "[REDACTED]"

// Names are compared after normalize, so "X-Api-Key", "api_key" and "apiKey" all
// match "apikey". Matching the end of the name keeps useful fields readable:
// "max_tokens" and "Idempotency-Key" don't match.
var (
	sensitiveSuffixes = []string{
		"authorization", "cookie", "signature", "signature256",
		"password", "passwd", "passphrase", "pwd",
		"token", "secret", "apikey", "secretkey", "accesskey", "privatekey",
		"credential", "credentials",
	}
	sensitiveNames = map[string]bool{"cardnumber": true, "cvc": true, "cvv": true}

	// Page cursors are called tokens but aren't secret, and apps need them back.
	cursorSuffixes = []string{"pagetoken", "nexttoken", "continuationtoken"}
)

var normalizer = strings.NewReplacer("-", "", "_", "", ".", "", " ", "", "[", "", "]", "")

func normalize(name string) string {
	return normalizer.Replace(strings.ToLower(name))
}

// Redactor masks secrets. It is safe for concurrent use.
type Redactor struct {
	extra map[string]bool
}

// New returns a Redactor that masks the default names plus the extra ones. The
// defaults can't be turned off.
func New(extraNames ...string) *Redactor {
	r := &Redactor{extra: make(map[string]bool, len(extraNames))}
	for _, n := range extraNames {
		if n = normalize(n); n != "" {
			r.extra[n] = true
		}
	}
	return r
}

// Sensitive reports whether values stored under name are masked.
func (r *Redactor) Sensitive(name string) bool { return r.sensitive(name) }

func (r *Redactor) sensitive(name string) bool {
	n := normalize(name)
	if r.extra[n] || sensitiveNames[n] {
		return true
	}
	for _, s := range cursorSuffixes {
		if strings.HasSuffix(n, s) {
			return false
		}
	}
	for _, s := range sensitiveSuffixes {
		if strings.HasSuffix(n, s) {
			return true
		}
	}
	return false
}

// Header returns a masked copy of h and the number of values it masked.
func (r *Redactor) Header(h http.Header) (http.Header, int) {
	if h == nil {
		return nil, 0
	}
	out, n := make(http.Header, len(h)), 0
	for name, values := range h {
		masked := make([]string, len(values))
		for i, v := range values {
			switch {
			case !r.sensitive(name):
				var c int
				masked[i], c = r.Text(v)
				n += c
			case v == "" || v == Mask:
				masked[i] = v
			default:
				masked[i] = Mask
				n++
			}
		}
		out[name] = masked
	}
	return out, n
}

// Args returns a masked copy of a command line. It handles "--api-key=x",
// "--api-key x" and "API_KEY=x".
func (r *Redactor) Args(args []string) ([]string, int) {
	out, n := make([]string, len(args)), 0
	maskNext := false
	for i, a := range args {
		if maskNext && !strings.HasPrefix(a, "-") && a != Mask {
			out[i], maskNext = Mask, false
			n++
			continue
		}
		var c int
		out[i], c = r.Text(a)
		n += c
		maskNext = strings.HasPrefix(a, "-") && !strings.Contains(a, "=") && r.sensitive(a)
	}
	return out, n
}

// secretShapes match values that are secret wherever they appear.
var secretShapes = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), // JWT
	regexp.MustCompile(`\b(?:sk|rk|whsec)[-_][A-Za-z0-9_-]{16,}`),                      // OpenAI, Anthropic, Stripe
	regexp.MustCompile(`\b(?:gh[pousr]|github_pat)_[A-Za-z0-9_]{20,}`),                 // GitHub
	regexp.MustCompile(`\bxox[abeprs]-[A-Za-z0-9-]{10,}`),                              // Slack
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),                                         // AWS
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`),                                     // Google
}

// serviceKeys are the shapes of keys for paid services. Unlike the others, an app
// never needs their real value when nothing leaves the machine.
var serviceKeys = regexp.MustCompile(`^(?:(?:sk|rk)[-_]|gh[pousr]_|github_pat_|xox[abeprs]-|AKIA|AIza)[A-Za-z0-9_-]{12,}$`)

// Decoy returns a harmless stand-in for a paid service's key: the same start and
// length, but zeros after that. ok is false when value isn't such a key.
func Decoy(value string) (decoy string, ok bool) {
	if !serviceKeys.MatchString(value) {
		return value, false
	}
	const keep = 8 // enough for prefixes such as "sk_live_"
	return value[:keep] + strings.Repeat("0", len(value)-keep), true
}

var (
	bearer      = regexp.MustCompile(`(?i)\b(bearer\s+)([A-Za-z0-9._~+/=-]{16,})`)
	urlPassword = regexp.MustCompile(`(://[^/\s:@]*:)([^/\s@]+)(@)`)
	assignment  = regexp.MustCompile(`([A-Za-z0-9_.\-\[\]]+)(=)([^&\s"'#;,]+)`)
	jsonPair    = regexp.MustCompile(`"([^"\\]+)"(\s*:\s*)"((?:[^"\\]|\\.)*)"`)
)

// Text masks secrets inside free text, URLs and command arguments.
func (r *Redactor) Text(s string) (string, int) {
	n := 0
	for _, re := range secretShapes {
		s = re.ReplaceAllStringFunc(s, func(string) string { n++; return Mask })
	}
	// Each pattern below has three groups. keep decides, from them, what to write.
	sub := func(re *regexp.Regexp, replace func(m []string) (string, bool)) {
		s = re.ReplaceAllStringFunc(s, func(match string) string {
			out, changed := replace(re.FindStringSubmatch(match))
			if !changed {
				return match
			}
			n++
			return out
		})
	}
	sub(bearer, func(m []string) (string, bool) { return m[1] + Mask, true })
	sub(urlPassword, func(m []string) (string, bool) { return m[1] + Mask + m[3], m[2] != Mask })
	sub(assignment, func(m []string) (string, bool) {
		return m[1] + m[2] + Mask, m[3] != Mask && r.sensitive(m[1])
	})
	sub(jsonPair, func(m []string) (string, bool) {
		return `"` + m[1] + `"` + m[2] + `"` + Mask + `"`, m[3] != "" && m[3] != Mask && r.sensitive(m[1])
	})
	return s, n
}
