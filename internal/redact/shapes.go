package redact

import (
	"encoding/base64"
	"regexp"
	"strings"
)

// shape matches values that are secret wherever they appear. If it has a group, only that
// part is masked.
type shape struct {
	// hints are texts that every match contains one of. Looking for those first saves
	// nearly all of the time.
	hints []string
	re    *regexp.Regexp
}

var privateKey = shape{[]string{"PRIVATE KEY"}, regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)}

var secretShapes = []shape{
	privateKey,
	// JWT. The second part is empty in some encrypted ones.
	{[]string{"eyJ"}, regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.(?:[A-Za-z0-9_-]{8,})?\.[A-Za-z0-9_-]{8,}`)},
	// OpenAI, Anthropic, Stripe
	{[]string{"sk-", "sk_", "rk-", "rk_", "whsec"}, regexp.MustCompile(`\b(?:sk|rk|whsec)[-_][A-Za-z0-9_-]{16,}`)},
	// GitHub
	{[]string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, regexp.MustCompile(`\b(?:gh[pousr]|github_pat)_[A-Za-z0-9_]{20,}`)},
	// Slack
	{[]string{"xox", "xapp-"}, regexp.MustCompile(`\b(?:xox[abeprs]|xapp)-[A-Za-z0-9-]{10,}`)},
	// AWS, for good and for a while
	{[]string{"AKIA", "ASIA"}, regexp.MustCompile(`\bA[KS]IA[0-9A-Z]{16}\b`)},
	// Google
	{[]string{"AIza"}, regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`)},
	// Google, GitLab, Supabase
	{[]string{"ya29.", "AQ.", "GOCSPX-", "glpat-", "sb_secret_"}, regexp.MustCompile(`\b(?:ya29\.|AQ\.|GOCSPX-|glpat-|sb_secret_)[A-Za-z0-9_-]{20,}`)},
	// Shopify, Supabase, npm, Hugging Face, Groq
	{[]string{"shpat_", "shpca_", "shppa_", "shpss_", "sbp_", "npm_", "hf_", "gsk_"}, regexp.MustCompile(`\b(?:shp(?:at|ca|pa|ss)|sbp|npm|hf|gsk)_[A-Za-z0-9]{30,}`)},
	// SendGrid
	{[]string{"SG."}, regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`)},
	// Azure's storage
	{[]string{"AccountKey="}, regexp.MustCompile(`AccountKey=([A-Za-z0-9+/]{40,}=*)`)},
	{[]string{"earer", "EARER"}, regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9._~+/=-]{16,})`)},
	// Go's way to write the address of a MySQL database
	{[]string{"@tcp(", "@unix("}, regexp.MustCompile(`[\w.-]+:(\S+)@(?:tcp|unix)\(`)},

	// Addresses that anyone can post to. Slack, Discord, Teams, Zapier and IFTTT:
	{[]string{"/services/T", "/workflows/T", "/triggers/T", "/commands/T", "/actions/T"}, regexp.MustCompile(`/(?:services|workflows|triggers|commands|actions)/T[A-Z0-9]{6,}/[A-Za-z0-9]+/([A-Za-z0-9/]+)`)},
	{[]string{"/webhooks/", "/interactions/"}, regexp.MustCompile(`/(?:webhooks|interactions)/[0-9]{5,}/([A-Za-z0-9_-]{24,})`)},
	{[]string{"/IncomingWebhook/"}, regexp.MustCompile(`/IncomingWebhook/([A-Za-z0-9/_-]+)`)},
	{[]string{"/hooks/catch/"}, regexp.MustCompile(`/hooks/catch/[0-9]+/([A-Za-z0-9]+)`)},
	{[]string{"/with/key/"}, regexp.MustCompile(`/with/key/([A-Za-z0-9_-]+)`)},
	// Telegram's have the bot's token in them, which also turns up by itself.
	{[]string{"/bot"}, regexp.MustCompile(`/bot[0-9]{6,}(?::|%3A)([A-Za-z0-9_-]{20,})`)},
	{[]string{":AA"}, regexp.MustCompile(`\b[0-9]{8,10}:(AA[A-Za-z0-9_-]{33})\b`)},
}

func (p *pass) shapes(s string) string {
	s = p.knownValues(s)
	if len(s) < 12 {
		return s // too short for any of them
	}
	for _, sh := range secretShapes {
		s = p.shape(sh, s)
	}
	return p.basic(s)
}

func (p *pass) shape(sh shape, s string) string {
	if !containsAny(s, sh.hints) {
		return s
	}
	var out strings.Builder
	done := 0
	for _, m := range sh.re.FindAllStringSubmatchIndex(s, -1) {
		from, to := m[len(m)-2], m[len(m)-1] // the group, or else the whole match
		out.WriteString(s[done:from])
		out.WriteString(p.hide(s[from:to]))
		done = to
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

func containsAny(s string, hints []string) bool {
	for _, h := range hints {
		if strings.Contains(s, h) {
			return true
		}
	}
	return false
}

var basicAuth = regexp.MustCompile(`(?i)\bbasic\s+([A-Za-z0-9+/]{6,}=*)`)

// basic masks a name and password as HTTP sends them. "Basic instructions" stays, because
// it doesn't decode to a name, a colon and a password.
func (p *pass) basic(s string) string {
	if !strings.Contains(s, "asic ") && !strings.Contains(s, "ASIC ") {
		return s
	}
	return basicAuth.ReplaceAllStringFunc(s, func(match string) string {
		value := match[strings.LastIndexAny(match, " \t\r\n")+1:]
		plain, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
		if err != nil || !strings.Contains(string(plain), ":") {
			return match
		}
		return strings.TrimSuffix(match, value) + p.hide(value)
	})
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
