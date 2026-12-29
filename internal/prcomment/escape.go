package prcomment

import (
	"regexp"
	"strings"
	"unicode"
)

// Text from a run can come from the app, from a recording or from a pull request that a
// stranger opened. It must not be able to add formatting, links or a fake result to the
// comment, or to notify people. So all of it goes through plain, code, block or
// shellWord.

// maxText is the most characters of one piece of text that are shown. GitHub refuses a
// comment over 65,536 characters, and nobody reads one that long.
const maxText = 500

// An invisible character that stops GitHub from seeing a name, an issue or a link.
const gap = "\u200b"

// GitHub looks for @names, #numbers and web addresses after it has read the Markdown,
// so escaping alone doesn't stop those. The same goes for maths between two $ signs. The
// rest are written as HTML entities, which Markdown never reads as formatting.
var inert = strings.NewReplacer(
	"@", "@"+gap, "#", "#"+gap, "://", ":"+gap+"//", "www.", "www"+gap+".",
	"&", "&#38;", "<", "&#60;", ">", "&#62;", "`", "&#96;", "*", "&#42;", "_", "&#95;",
	"[", "&#91;", "]", "&#93;", "~", "&#126;", "$", gap+"$", `\`, "&#92;", "|", "&#124;",
)

// plain returns s as ordinary words, on one line. Put it after other words: at the start
// of a line, "1." or "-" would still begin a list.
func plain(s string) string {
	return inert.Replace(issue.ReplaceAllString(oneLine(s), "$1"+gap+"-$2"))
}

// issue is the other way to write #1.
var issue = regexp.MustCompile(`(?i)\b(GH)-(\d)`)

// code returns s as code within a line.
func code(s string) string {
	s = oneLine(s)
	if s == "" {
		return "(empty)"
	}
	ticks := strings.Repeat("`", longestRun(s)+1)
	if len(ticks) > 1 {
		s = " " + s + " " // keeps a backtick at either end apart from the marks
	}
	return ticks + s + ticks
}

// block returns s as a code block, with its line breaks.
func block(language, s string) string {
	var lines []string
	for line := range strings.Lines(shorten(s, 4*maxText)) {
		lines = append(lines, strings.TrimRight(printable(line), " "))
	}
	s = strings.Trim(strings.Join(lines, "\n"), "\n")
	fence := strings.Repeat("`", max(3, longestRun(s)+1))
	return fence + language + "\n" + s + "\n" + fence + "\n"
}

func oneLine(s string) string {
	return shorten(strings.Join(strings.Fields(printable(s)), " "), maxText)
}

// printable drops invisible characters, including the ones that change the direction of
// the text, and turns every kind of space into a plain one.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, s)
}

func shorten(s string, most int) string {
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "..."
	}
	return s
}

// longestRun is the length of the longest row of backticks in s.
func longestRun(s string) int {
	longest, run := 0, 0
	for _, r := range s {
		if run++; r != '`' {
			run = 0
		}
		longest = max(longest, run)
	}
	return longest
}

var simpleWord = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// shellWord makes s safe to paste into a shell. Names of fault profiles come from
// prescale.yaml and can be anything.
func shellWord(s string) string {
	if simpleWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(oneLine(s), "'", `'\''`) + "'"
}
