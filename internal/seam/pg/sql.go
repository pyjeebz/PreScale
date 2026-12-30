package pgseam

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// parsed is what we need to know about one SQL statement. It isn't a full parse: it is
// right for ordinary SQL, and falls back to the first word.
type parsed struct {
	verb      string // INSERT, UPSERT, BEGIN, ROLLBACK TO...
	operation string // the verb with what it acts on, such as "INSERT orders"
	name      string // of a savepoint
	safe      string // the SQL with every value blanked and no comments
	values    []string
	quiet     bool // housekeeping, which nobody would call an outside call
}

type tokenKind int

const (
	word tokenKind = iota
	quoted
	text
	number
	param
	symbol
)

type token struct {
	kind  tokenKind
	raw   string // as written
	value string // of a quoted name or a text, without the quotes
	space bool   // something separates it from the token before
}

// is reports whether t is one of these keywords.
func (t token) is(words ...string) bool {
	return t.kind == word && slices.ContainsFunc(words, func(w string) bool { return strings.EqualFold(w, t.raw) })
}

func (t token) isSymbol(s string) bool { return t.kind == symbol && t.raw == s }

// parseSQL splits a query into its statements.
func parseSQL(sql string) []parsed {
	var out []parsed
	var current []token
	depth := 0
	flush := func() {
		if len(current) > 0 {
			out = append(out, understand(current))
		}
		current = nil
	}
	for _, t := range tokens(sql) {
		switch {
		case t.isSymbol("("):
			depth++
		case t.isSymbol(")"):
			depth--
		case t.isSymbol(";") && depth <= 0:
			flush()
			continue
		}
		current = append(current, t)
	}
	flush()
	return out
}

func isWordStart(r byte) bool { return r == '_' || r >= 0x80 || unicode.IsLetter(rune(r)) }
func isWordPart(r byte) bool  { return isWordStart(r) || r == '$' || isDigit(r) }
func isDigit(r byte) bool     { return '0' <= r && r <= '9' }

func tokens(s string) []token {
	var out []token
	space := false
	add := func(kind tokenKind, raw, value string) {
		out = append(out, token{kind, raw, value, space})
		space = false
	}
	for i := 0; i < len(s); {
		start := i
		c := s[i]
		switch {
		case strings.IndexByte(" \t\r\n\f\v", c) >= 0:
			i, space = i+1, true
		case strings.HasPrefix(s[i:], "--"):
			if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
				i += n
			} else {
				i = len(s)
			}
			space = true
		case strings.HasPrefix(s[i:], "/*"):
			i, space = endOfComment(s, i), true
		case c == '\'':
			i = endOfQuote(s, i, '\'', false)
			add(text, s[start:i], unquote(s[start:i], "'"))
		case c == '"':
			i = endOfQuote(s, i, '"', false)
			add(quoted, s[start:i], unquote(s[start:i], `"`))
		case strings.IndexByte("eEbBxXnN", c) >= 0 && i+1 < len(s) && s[i+1] == '\'':
			i = endOfQuote(s, i+1, '\'', c == 'e' || c == 'E')
			add(text, s[start:i], unquote(s[start+1:i], "'"))
		case c == '$' && i+1 < len(s) && isDigit(s[i+1]):
			for i++; i < len(s) && isDigit(s[i]); i++ {
			}
			add(param, s[start:i], "")
		case c == '$':
			if tag := dollarTag.FindString(s[i:]); tag != "" {
				body := s[i+len(tag):]
				if n := strings.Index(body, tag); n >= 0 {
					body, i = body[:n], i+n+2*len(tag)
				} else {
					i = len(s)
				}
				add(text, s[start:i], body)
				continue
			}
			i++
			add(symbol, "$", "")
		case isWordStart(c):
			for i < len(s) && isWordPart(s[i]) {
				i++
			}
			add(word, s[start:i], "")
		case isDigit(c) || c == '.' && i+1 < len(s) && isDigit(s[i+1]):
			for i < len(s) && (isWordPart(s[i]) || s[i] == '.' || (s[i] == '-' || s[i] == '+') && (s[i-1] == 'e' || s[i-1] == 'E')) {
				i++
			}
			add(number, s[start:i], "")
		default:
			i++
			add(symbol, s[start:i], "")
		}
	}
	return out
}

var dollarTag = regexp.MustCompile(`^\$([A-Za-z_\x80-\xff][A-Za-z0-9_\x80-\xff]*)?\$`)

func endOfComment(s string, i int) int {
	for depth := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "/*"):
			depth, i = depth+1, i+2
		case strings.HasPrefix(s[i:], "*/"):
			depth, i = depth-1, i+2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return i
}

// endOfQuote returns where the quote that opens at i ends. A doubled quote is part of
// the text, and so is one after a backslash if escapes is true.
func endOfQuote(s string, i int, quote byte, escapes bool) int {
	for i++; i < len(s); i++ {
		switch {
		case escapes && s[i] == '\\':
			i++
		case s[i] != quote:
		case i+1 < len(s) && s[i+1] == quote:
			i++
		default:
			return i + 1
		}
	}
	return len(s)
}

func unquote(s, quote string) string {
	s = strings.TrimSuffix(strings.TrimPrefix(s, quote), quote)
	return strings.ReplaceAll(s, quote+quote, quote)
}

func understand(all []token) parsed {
	p := parsed{}
	var safe strings.Builder
	for i, t := range all {
		if t.space && i > 0 {
			safe.WriteByte(' ')
		}
		switch t.kind {
		case text, number:
			p.values = append(p.values, cmp.Or(t.value, t.raw))
			safe.WriteByte('?')
		default:
			safe.WriteString(t.raw)
		}
	}
	p.safe = safe.String()

	first := all[0]
	for first.isSymbol("(") && len(all) > 1 { // "(SELECT ...) UNION ..."
		all = all[1:]
		first = all[0]
	}
	if first.kind != word {
		p.verb, p.operation = "?", "?"
		return p
	}
	rest := all[1:]
	if first.is("WITH") {
		first, rest = mainStatement(all)
	}
	p.verb = strings.ToUpper(first.raw)
	target := ""
	switch p.verb {
	case "INSERT", "MERGE":
		target = nameAfter(rest, "INTO")
		// The database's answer to "WITH a AS (INSERT ...) SELECT ..." doesn't say how many rows were
		// added. With ON CONFLICT DO NOTHING in it, a repeat adds none.
		inside := all[0].is("WITH") && slices.ContainsFunc(rest, func(t token) bool { return t.is("NOTHING") }) && selects(all)
		if upserts(rest) || inside {
			p.verb = "UPSERT"
		}
	case "DELETE":
		target = nameAfter(rest, "FROM")
	case "UPDATE", "LOCK", "TRUNCATE", "COPY":
		target = nameAt(rest)
	case "CALL":
		target = nameAt(rest)
	case "SELECT", "TABLE", "VALUES":
		p.verb = "SELECT"
		target, p.quiet = selected(rest)
		if first.is("TABLE") {
			target = nameAt(rest)
		}
	case "START":
		p.verb = "BEGIN"
	case "END":
		p.verb = "COMMIT"
	case "ABORT":
		p.verb = "ROLLBACK"
	case "SAVEPOINT":
		p.name, p.quiet = nameAt(rest), true
	case "ROLLBACK":
		for i, t := range rest {
			if t.is("TO") {
				p.verb, p.quiet = "ROLLBACK TO", true
				p.name = nameAt(rest[i+1:])
			}
		}
	case "RELEASE", "SET", "RESET", "SHOW", "DISCARD", "DEALLOCATE", "PREPARE", "LISTEN", "UNLISTEN", "CLOSE", "FETCH", "MOVE", "CHECKPOINT":
		// PREPARE TRANSACTION is a kind of COMMIT.
		p.quiet = p.verb != "PREPARE" || len(rest) == 0 || !rest[0].is("TRANSACTION")
	}
	p.operation = strings.TrimSpace(p.verb + " " + target)
	return p
}

// mainStatement finds what "WITH a AS (...), b AS (...) ..." does. A change inside one of
// the parts counts more than a SELECT that reads the outcome.
func mainStatement(all []token) (first token, rest []token) {
	depth := 0
	inner := -1
	for i, t := range all {
		switch {
		case t.isSymbol("("):
			depth++
		case t.isSymbol(")"):
			depth--
		case t.is("INSERT", "UPDATE", "DELETE", "MERGE"):
			if depth == 0 {
				return t, all[i+1:]
			}
			if inner < 0 && all[i-1].isSymbol("(") {
				inner = i
			}
		case depth == 0 && t.is("SELECT", "TABLE", "VALUES"):
			if inner >= 0 {
				return all[inner], all[inner+1:]
			}
			return t, all[i+1:]
		}
	}
	return all[0], all[1:]
}

// selects reports whether the main part of a WITH statement is a SELECT.
func selects(all []token) bool {
	depth := 0
	for _, t := range all {
		switch {
		case t.isSymbol("("):
			depth++
		case t.isSymbol(")"):
			depth--
		case depth == 0 && t.is("INSERT", "UPDATE", "DELETE", "MERGE"):
			return false
		case depth == 0 && t.is("SELECT"):
			return true
		}
	}
	return false
}

// upserts reports whether an INSERT changes the existing row on a conflict. Repeating
// one of those doesn't add anything.
func upserts(rest []token) bool {
	for i := range rest {
		if rest[i].is("DO") && i+1 < len(rest) && rest[i+1].is("UPDATE") {
			return true
		}
	}
	return false
}

func nameAfter(all []token, keyword string) string {
	for i, t := range all {
		if t.is(keyword) {
			return nameAt(all[i+1:])
		}
	}
	return ""
}

// nameAt reads a name such as public."Order" and leaves out the public schema.
func nameAt(all []token) string {
	for len(all) > 0 && all[0].is("ONLY", "TABLE", "TO", "SAVEPOINT") {
		all = all[1:]
	}
	var parts []string
	for i, t := range all {
		switch {
		case i%2 == 1 && !t.isSymbol("."), i%2 == 0 && t.kind != word && t.kind != quoted:
			return strings.Join(parts, ".")
		case t.kind == quoted:
			parts = append(parts, t.value)
		case t.kind == word:
			parts = append(parts, strings.ToLower(t.raw))
		}
		if i == 1 && len(parts) == 1 && parts[0] == "public" {
			parts = nil
		}
	}
	return strings.Join(parts, ".")
}

// askingAboutPostgres are functions that pools and drivers use to check a connection.
var askingAboutPostgres = []string{
	"version", "current_schema", "current_schemas", "current_database", "current_setting", "set_config", "now",
	"pg_backend_pid", "pg_advisory_unlock_all", "pg_is_in_recovery", "txid_current", "inet_server_addr",
}

// selected names what a SELECT reads, and says whether it is housekeeping: a check that
// the connection works, or a look at Postgres's own tables.
func selected(rest []token) (target string, quiet bool) {
	from := func(depthLimit int) string {
		depth := 0
		for i, t := range rest {
			switch {
			case t.isSymbol("("):
				depth++
			case t.isSymbol(")"):
				depth--
			case t.is("FROM") && depth <= depthLimit:
				if name := nameAt(rest[i+1:]); name != "" {
					return name
				}
			}
		}
		return ""
	}
	target = from(0)
	if target == "" {
		target = from(1 << 20)
	}
	if target != "" {
		schema, table, found := strings.Cut(target, ".")
		if !found {
			table = schema
		}
		return target, schema == "pg_catalog" || schema == "information_schema" || strings.HasPrefix(table, "pg_")
	}
	for i := range rest {
		if i+1 < len(rest) && rest[i+1].isSymbol("(") && rest[i].kind != symbol {
			// The last part of a name such as pg_catalog.version.
			name := strings.ToLower(cmp.Or(rest[i].value, rest[i].raw))
			return name, slices.Contains(askingAboutPostgres, name)
		}
	}
	return "", true // "SELECT 1"
}

// changing matches the parts of a value that may differ on every try: IDs, dates and
// numbers.
var changing = regexp.MustCompile(`[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|\b[0-9a-f]*[0-9][0-9a-f]{7,}\b|[0-9]+`)

// Many apps make their own row IDs, such as "V1StGXR8_Z5jdHi6B-myT". Those have digits or
// both kinds of letters in one long word.
var longWord = regexp.MustCompile(`[A-Za-z0-9_-]{12,}`)

func blankValue(value string) string {
	value = longWord.ReplaceAllStringFunc(value, func(w string) string {
		if looksRandom(w) {
			return "#"
		}
		return w
	})
	return changing.ReplaceAllString(value, "#")
}

func looksRandom(w string) bool {
	digits := strings.ContainsAny(w, "0123456789")
	upper, lower := strings.ToLower(w) != w, strings.ToUpper(w) != w
	separators := strings.Count(w, "-") + strings.Count(w, "_")
	return (digits && lower || digits && upper || upper && lower && len(w) >= 16) && separators <= 2
}

// list matches the places for several values in a row, so that "IN ($1, $2)" and
// "IN ($1, $2, $3)" are alike.
var list = regexp.MustCompile(`(\?|\$\d+)(\s*,\s*(\?|\$\d+))+`)

// shapeOf hashes a statement with the changing parts of its values blanked out.
func shapeOf(p parsed, params []string) string {
	parts := []string{list.ReplaceAllString(p.safe, "?")}
	for _, v := range slices.Concat(p.values, params) {
		if b := blankValue(v); b != parts[len(parts)-1] {
			parts = append(parts, b)
		}
	}
	return hash(parts...)
}

func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "sha256:" + hex.EncodeToString(sum[:])
}
