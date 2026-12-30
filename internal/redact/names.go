package redact

import (
	"regexp"
	"strings"
)

// secrecy says how much of the value under a name has to be masked.
type secrecy int

const (
	open   secrecy = iota // nothing
	secret                // all of it
	words                 // text, but not numbers: "pass" can also count tests
	list                  // the same, for each entry of a list or a map: "tokens"
	inside                // the same, at any depth: all that is in an object called "token"
)

// Names are compared after normalize, so "X-Api-Key", "api_key" and "apiKey" all
// match "apikey". Matching the end of the name keeps useful fields readable:
// "max_tokens" and "Idempotency-Key" don't match.
var (
	sensitiveSuffixes = []string{
		"authorization", "cookie", "signature", "hmacsha", "samlresponse",
		"password", "passwd", "passphrase", "passcode", "pwd",
		"token", "secret", "credential", "credentials", "codeverifier",
		"cardnumber", "cvc", "cvv",
		// Most names that end in "key" are harmless, such as sort_key and public_key.
		"apikey", "secretkey", "accesskey", "privatekey", "authkey", "encryptionkey",
		"decryptionkey", "signingkey", "masterkey", "sharedkey", "sessionkey", "serverkey",
		"subscriptionkey", "applicationkey", "functionskey", "servicerolekey", "licensekey",
		"saskey", "insertkey", "encryptioncustomerkey", "transactionkey", "securitycode",
	}
	// These only count as a word of their own: not in "compass" or "author".
	sensitiveWords = map[string]secrecy{
		"pass": words, "pw": words, "auth": words, "bearer": words, "creds": words,
		"sig": words, "hmac": words, "jwt": words, "otp": secret, "ssn": secret,
	}
	// Other names that end in "tokens" are counts.
	tokenLists = map[string]bool{"tokens": true, "accesstokens": true, "refreshtokens": true, "authtokens": true, "apitokens": true}

	// Page cursors are called tokens but aren't secret, and apps need them back.
	cursorSuffixes = []string{"pagetoken", "nexttoken", "continuationtoken"}

	// Words that can follow the real name, as in "password_confirmation" and "SECRET_KEY_BASE".
	afterwords = []string{"confirmation", "confirm", "repeat", "again", "old", "new", "hash", "proof", "value", "string", "binary", "base"}

	// An environment variable that ends in _KEY is a secret, unless it has one of these words.
	harmlessKeys = map[string]bool{
		"public": true, "publishable": true, "anon": true, "site": true, "sort": true, "partition": true,
		"primary": true, "foreign": true, "cache": true, "idempotency": true, "tls": true, "ssl": true,
	}
)

var normalizer = strings.NewReplacer("-", "", "_", "", ".", "", " ", "", "[", "", "]", "")

func normalize(name string) string {
	return normalizer.Replace(strings.ToLower(name))
}

func (r *Redactor) secrecy(name string, loose bool) secrecy {
	n := normalize(name)
	if r.extra[n] {
		return secret
	}
	if endsIn(n, cursorSuffixes) {
		return open
	}
	base := strings.TrimRight(n, "0123456789")
	for _, word := range afterwords {
		if rest, ok := strings.CutSuffix(base, word); ok {
			base = rest
			break
		}
	}
	one, plural := strings.CutSuffix(base, "s")
	switch {
	case endsIn(base, sensitiveSuffixes):
		return secret
	case tokenLists[base], plural && !strings.HasSuffix(one, "token") && endsIn(one, sensitiveSuffixes):
		return list
	}
	if s := sensitiveWords[strings.ToLower(lastWord(name))]; s != open {
		return s
	}
	if strings.HasSuffix(base, "key") && (loose || strings.ToUpper(name) == name) && secretKey(name) {
		return secret
	}
	return open
}

func endsIn(name string, suffixes []string) bool {
	for _, s := range suffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// lastWord returns the end of a name: "PASS" for "DB_PASS", and "Pass" for "smtpPass".
func lastWord(name string) string {
	name = strings.TrimRight(name, "-_.[] ")
	i := len(name)
	for i > 0 && isAlphanumeric(name[i-1]) {
		i--
		if i > 0 && isUpper(name[i]) && isLower(name[i-1]) {
			break
		}
	}
	return name[i:]
}

// secretKey looks at the words before "key", as in SENDGRID_KEY. There has to be one.
func secretKey(name string) bool {
	name = strings.TrimRight(name, "0123456789-_.[] ")
	word, n := lastWord(name), 0
	if !strings.EqualFold(word, "key") {
		return false // such as "monkey"
	}
	for ; word != ""; word = lastWord(name) {
		if harmlessKeys[strings.ToLower(word)] {
			return false
		}
		n++
		name = name[:strings.LastIndex(name, word)]
	}
	return n > 1
}

func isUpper(b byte) bool { return 'A' <= b && b <= 'Z' }
func isLower(b byte) bool { return 'a' <= b && b <= 'z' }
func isDigit(b byte) bool { return '0' <= b && b <= '9' }

func isAlphanumeric(b byte) bool { return isUpper(b) || isLower(b) || isDigit(b) }

func isNumber(s string) bool { return s != "" && strings.Trim(s, "0123456789.,") == "" }

// general reports whether a value is secret although its name says little.
func general(name, v string) bool {
	switch roleOf(name) {
	case codeField:
		// An OAuth code or the key of an Azure function. Most codes are something short, such
		// as "US" or "card_declined".
		return len(v) >= 20 && strings.ContainsAny(v, "0123456789") && !strings.ContainsFunc(v, func(c rune) bool {
			return c >= 0x80 || !isAlphanumeric(byte(c)) && !strings.ContainsRune("-._~+/=%", c)
		})
	case numberField: // of a payment card
		return cardNumber.MatchString(v)
	}
	return false
}

// cardNumber leaves phone numbers, which are shorter, and numbers that begin with a date.
var cardNumber = regexp.MustCompile(`^(?:[3-6][0-9]|2[2-7])(?:[ -]?[0-9]){12,17}$`)

// role is what a field with a general name is for.
type role int

const (
	noField    role = iota
	nameField       // it says what another field is about
	valueField      // it holds what that one is about
	codeField
	numberField
)

func roleOf(name string) role {
	name = strings.TrimSuffix(name[strings.LastIndexAny(name, "[.")+1:], "]") // "number" of "card[number]"
	if len(name) > len("cc_number") {
		return noField
	}
	switch strings.ToLower(name) {
	case "name", "key", "header":
		return nameField
	case "value":
		return valueField
	case "code":
		return codeField
	case "number", "pan", "cc", "ccnumber", "cc_number", "ccnum", "cc_num", "cardnum", "card_num", "cardno", "card_no":
		return numberField
	}
	return noField
}
