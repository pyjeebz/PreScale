package redact

import (
	"regexp"
	"strings"
)

// fields masks values by the name in front of them, in the ways that programs write them:
//
//	password=x  "password": "x"  'password': 'x'  password: 'x'  'password' => 'x'
//
// It also knows a name and a value that are fields of their own, as in
// {name: 'password', value: 'x'}. In loose text it adds password: x and
// ['password', 'x'].
func (p *pass) fields(s string) string {
	marks := "=:"
	if p.loose {
		marks = "=:,"
	}
	var out strings.Builder
	done := 0            // how much of s is in out
	called, end := "", 0 // the last "name" field, and where it ended
	for i := 0; i < len(s); i++ {
		next := strings.IndexAny(s[i:], marks)
		if next < 0 {
			break
		}
		i += next
		name, quoted := nameBefore(s[done:i], s[i])
		if name == "" || s[i] == ',' && !quoted {
			continue
		}
		role := roleOf(name)
		if role == valueField && called != "" && i >= end && i-end < maxName && !strings.ContainsAny(s[end:i], "<>{}") {
			name = called
		}
		near := s
		if p.r.secrecy(name, p.loose) == open {
			if role == noField {
				continue
			}
			near = s[:min(len(s), i+1000)] // only a short value matters, and looking far takes long
		}
		from, to := p.valueAfter(near, i, name, quoted)
		if from == to || to == len(near) && len(near) < len(s) {
			continue
		}
		v := s[from:to]
		if role == nameField {
			called, end = v, to
			continue
		}
		if !p.secret(name, v) || lookInside(p.r.secrecy(name, p.loose), v) {
			continue
		}
		out.WriteString(s[done:from])
		out.WriteString(p.hide(v))
		done, i = to, to-1
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// lookInside says whether to leave a value in brackets for what it holds: "auth: {...}"
// has names of its own, and "tokens: {input: 5}" is a count.
func lookInside(s secrecy, v string) bool {
	if s == secret || strings.HasPrefix(v, Mask) {
		return false
	}
	return v[0] == '{' && s == words || (v[0] == '{' || v[0] == '[') && !strings.ContainsAny(v, "\"'`")
}

// maxName is the longest name that is looked at.
const maxName = 100

// nameBefore returns the name at the end of s, and whether it is in quotes. mark is what
// follows it.
func nameBefore(s string, mark byte) (name string, quoted bool) {
	s = strings.TrimRight(s[max(0, len(s)-maxName):], " \t")
	if n := len(s); n > 1 && s[n-1] == ']' && isQuote(s[n-2]) { // PHP's ["password"] =>
		s = s[:n-1]
	}
	if s == "" {
		return "", false
	}
	if q := s[len(s)-1]; isQuote(q) {
		s = strings.TrimRight(s[:len(s)-1], `\`)
		from := strings.LastIndexByte(s, q)
		if from < 0 || strings.Contains(s[from:], "\n") {
			return "", false
		}
		return s[from+1:], true
	}
	i := len(s)
	for i > 0 && (isAlphanumeric(s[i-1]) || strings.IndexByte("-_.%[]", s[i-1]) >= 0) {
		i--
	}
	name = s[i:]
	if name != "" && i > 0 {
		switch {
		case s[i-1] == '/' && mark == ':':
			return "", false // "http://auth:8080" and "src/token:12"
		case s[i-1] == '\\' && strings.IndexByte("nrt", name[0]) >= 0:
			name = name[1:] // the end of a \n
		}
	}
	if strings.Contains(name, "%") {
		name = unescape(name)
	}
	return name, false
}

// wrapped is what can stand in front of a quote: Python's b'x' and SecretStr('x').
var wrapped = regexp.MustCompile("^(?:[A-Za-z_.]{1,30}\\(|[bBrRuU]{1,2})[\"'`]")

// continued is between the lines of one long text: 'x' + 'y' in Node, 'x' 'y' in Python.
var continued = regexp.MustCompile("^[\"'`][ \t]*\\+?\\s*\\n\\s*[\"'`]")

// noText is a number or nothing at all, with more fields after it.
var noText = regexp.MustCompile(`^([0-9.]+|true|false|null|undefined|nil|None)(?:[,}\])]|$)`)

// valueAfter finds the value of a field. The mark that ends its name is at s[i]. The
// result is empty if there is no value, or if this may well be an ordinary sentence.
func (p *pass) valueAfter(s string, i int, name string, quoted bool) (from, to int) {
	mark, apart := s[i], isSpace(s[i-1]) // there is a name, so i > 0
	for i++; i < len(s) && (s[i] == '=' || s[i] == '>' && s[i-1] == '='); i++ {
		// "=>", ":=" and "=="
	}
	arrow := s[i-1] == '>'
	from = i
	for from < len(s) && isSpace(s[from]) {
		from++
	}
	if from == len(s) {
		return 0, 0
	}
	newline := strings.Contains(s[i:from], "\n")
	rest := s[from:]

	// In quotes
	start := len(wrapped.FindString(rest))
	if start == 0 {
		start = len(rest) - len(strings.TrimLeft(rest, `\`)) + 1
	}
	if start <= len(rest) && isQuote(rest[start-1]) {
		escapes := 0
		for start-2-escapes >= 0 && rest[start-2-escapes] == '\\' {
			escapes++
		}
		end := start
		for next := start; next > 0; {
			if n := closeQuote(rest[next:], rest[next-1], escapes); n >= 0 {
				end = next + n
			} else {
				end = next + endOfLine(rest[next:]) // it was cut off
			}
			if next = 0; p.loose {
				if more := len(continued.FindString(rest[end:])); more > 0 {
					next = end + more
				}
			}
		}
		return from + start, from + end
	}
	if mark == ',' || newline && !(p.loose && arrow) {
		return 0, 0
	}

	quoted = quoted && (mark == ':' || arrow) // "password" = $1 is SQL
	masked := strings.HasPrefix(rest, Mask)
	switch {
	case !masked && strings.ContainsAny(rest[:1], "[{(") && (p.loose || quoted):
		if n := closeBracket(rest); n > len("[]") {
			return from, from + n
		}
		return from, from + endOfLine(rest)
	case mark == '=' && !apart && from == i:
		n := strings.IndexAny(rest, " \t\r\n&\"'`<>")
		if n < 0 {
			n = len(rest)
		}
		return from, from + len(strings.TrimRight(rest[:n], `\`))
	case p.loose || mark == ':' && !apart && from > i && (strings.Contains(name, "-") || strings.EqualFold(name, "authorization")): // a header
		if m := noText.FindStringSubmatch(rest); m != nil {
			return from, from + len(m[1])
		}
		return from, from + endOfLine(rest)
	case quoted:
		n := strings.IndexAny(rest, " \t\r\n,}]")
		if masked {
			n = len(Mask)
		}
		if n < 0 {
			n = len(rest)
		}
		return from, from + n
	}
	return 0, 0
}

func isQuote(b byte) bool { return b == '"' || b == '\'' || b == '`' }
func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\r' || b == '\n' }

// closeQuote returns where the text in quotes ends, or -1. escapes is the number of
// backslashes before its first quote: one if the text is itself part of a text in quotes.
func closeQuote(s string, quote byte, escapes int) int {
	backslashes := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			backslashes++
			continue
		case quote:
			if backslashes%(2*escapes+2) == escapes {
				return i - escapes
			}
		case '\n':
			if quote == '\'' { // more likely an apostrophe
				return -1
			}
		}
		backslashes = 0
	}
	return -1
}

// closeBracket returns the length of what is between the bracket that s starts with and
// the one that closes it, with both, or -1.
func closeBracket(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch b := s[i]; {
		case strings.IndexByte("[{(", b) >= 0:
			depth++
		case strings.IndexByte("]})", b) >= 0:
			if depth--; depth == 0 {
				return i + 1
			}
		case isQuote(b):
			if n := closeQuote(s[i+1:], b, 0); n >= 0 {
				i += n + 1
			}
		}
	}
	return -1
}

// endOfLine also stops at a line break that is written as \n.
func endOfLine(s string) int {
	n := len(s)
	for _, end := range []string{"\n", "\r", `\n`, `\r`} {
		if i := strings.Index(s[:n], end); i >= 0 {
			n = i
		}
	}
	return n
}

// elements masks the text of XML elements such as <Password>x</Password>.
func (p *pass) elements(s string) string {
	const cdata, cdataEnd = "<![CDATA[", "]]>"
	var out strings.Builder
	done := 0
	for at := 0; ; {
		i := strings.Index(s[at:], "</")
		if i < 0 {
			break
		}
		end := at + i
		at = end + len("</")
		n := strings.IndexByte(s[at:min(len(s), at+maxName)], '>')
		if n < 0 {
			continue
		}
		name, before := strings.TrimSpace(s[at:at+n]), s[done:end]
		name = name[strings.LastIndexByte(name, ':')+1:] // "ns:Password"
		if p.r.secrecy(name, p.loose) == open && roleOf(name) != numberField {
			continue
		}
		// The text starts after the tag before it, which is the one that opens the element.
		from, to := strings.LastIndexByte(before, '<'), len(before)
		if text, ok := strings.CutSuffix(before, cdataEnd); ok {
			from, to = strings.LastIndex(text, cdata), len(text)
		}
		if from < 0 {
			continue
		}
		if strings.HasPrefix(before[from:], cdata) {
			from += len(cdata)
		} else if n := strings.IndexByte(before[from:], '>'); n >= 0 {
			from += n + 1
		} else {
			continue
		}
		if from > to {
			continue
		}
		if text := strings.TrimSpace(before[from:to]); text == "" || !p.secret(name, text) {
			continue
		}
		out.WriteString(before[:from])
		out.WriteString(p.hide(before[from:to]))
		done += to
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// passwords masks the password in an address such as postgres://user:password@host.
func (p *pass) passwords(s string) string {
	var out strings.Builder
	done := 0
	for at := 0; ; {
		i := strings.Index(s[at:], "://")
		if i < 0 {
			break
		}
		at += i + len("://")
		rest := s[at:min(len(s), at+1000)] // enough for any password, and quick in a long list
		if n := strings.IndexAny(rest, " \t\r\n\"`<>"); n >= 0 {
			rest = rest[:n]
		}
		from := strings.IndexAny(rest, ":/@?#") + 1
		if from == 0 || rest[from-1] != ':' {
			continue
		}
		n := strings.IndexByte(rest[from:], '@')
		if n < 0 {
			continue
		}
		// Passwords can have a slash in them, but digits and then a slash are a port.
		if port := strings.TrimLeft(rest[from:from+n], "0123456789"); port != "" && strings.IndexByte("/?#", port[0]) >= 0 {
			continue
		}
		to := from + n
		for { // the last @ before the path is the one that counts
			n := strings.IndexAny(rest[to+1:], "@/?#")
			if n < 0 || rest[to+1+n] != '@' {
				break
			}
			to += 1 + n
		}
		out.WriteString(s[done : at+from])
		out.WriteString(p.hide(rest[from:to]))
		done = at + to
		at = done
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}
