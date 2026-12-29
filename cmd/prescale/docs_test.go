package main

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/pyjeebz/prescale/internal/config"
)

// docs returns the text of every page for people and agents, by file name.
func docs(t *testing.T) map[string]string {
	t.Helper()
	pages := map[string]string{}
	for _, pattern := range []string{"README.md", "docs/*.mdx", "docs/*.txt", "docs/*/*.mdx", "examples/*/*.md"} {
		files, err := filepath.Glob(filepath.Join("../..", pattern))
		if err != nil || len(files) == 0 {
			t.Fatalf("no pages match %s: %v", pattern, err)
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			pages[filepath.ToSlash(strings.TrimPrefix(f, filepath.Join("..", "..")+string(filepath.Separator)))] = strings.ReplaceAll(string(data), "\r\n", "\n")
		}
	}
	return pages
}

var (
	settingsBlock = regexp.MustCompile("(?ms)^( *)```yaml[^\n]*\n( *schema_version:.*?)^ *```")
	commandLine   = regexp.MustCompile("(?m)(?:^|[`$] ?|\\| )(?:\\./)?prescale ([a-z]+)([^\n`|]*)")
	longFlag      = regexp.MustCompile(`(?:^|[\s\[])--([a-z]+)`)
)

func TestDocsShowSettingsThatLoad(t *testing.T) {
	n := 0
	for name, text := range docs(t) {
		for _, m := range settingsBlock.FindAllStringSubmatch(text, -1) {
			n++
			block := regexp.MustCompile("(?m)^"+m[1]).ReplaceAllString(m[2], "")
			path := filepath.Join(t.TempDir(), "prescale.yaml")
			if err := os.WriteFile(path, []byte(block), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := config.Load(path, false); err != nil {
				t.Errorf("%s: %v in:\n%s", name, err, block)
			}
		}
	}
	if n < 8 {
		t.Errorf("found only %d examples; has their format changed?", n)
	}
}

func TestDocsUseRealCommands(t *testing.T) {
	flags := map[string]string{}
	for name := range commands {
		_, help, _ := runIn(t.TempDir(), name, "-h")
		flags[name] = help
	}
	n := 0
	for name, text := range docs(t) {
		for _, m := range commandLine.FindAllStringSubmatch(text, -1) {
			help, ok := flags[m[1]]
			if !ok {
				t.Errorf("%s: there is no command %q", name, m[0])
				continue
			}
			ours, _, _ := strings.Cut(m[2], " -- ")
			for _, f := range longFlag.FindAllStringSubmatch(ours, -1) {
				n++
				if !regexp.MustCompile(`(?m)^\s+-` + f[1] + `(\s|$)`).MatchString(help) {
					t.Errorf("%s: prescale %s has no flag --%s", name, m[1], f[1])
				}
			}
		}
	}
	if n < 30 {
		t.Errorf("found only %d flags; has the format of the pages changed?", n)
	}
}

func TestDocsLeaveNothingOut(t *testing.T) {
	pages := docs(t)
	settings, results := pages["docs/reference/settings.mdx"], pages["docs/reference/results.mdx"]
	for _, key := range keys(reflect.TypeFor[config.Config](), "yaml") {
		if !strings.Contains(settings, key+":") {
			t.Errorf("the settings page doesn't mention %s", key)
		}
	}
	for _, field := range keys(reflect.TypeFor[resultJSON](), "json") {
		if !regexp.MustCompile("[`.]" + field + "[`.]").MatchString(results) {
			t.Errorf("the results page doesn't mention %s", field)
		}
	}
}

// keys returns the names of a struct's fields in a file. It doesn't go into the parts of
// a result that the settings page describes.
func keys(t reflect.Type, tag string) (names []string) {
	for t.Kind() == reflect.Slice || t.Kind() == reflect.Map || t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || tag == "json" && t.PkgPath() == reflect.TypeFor[config.Config]().PkgPath() {
		return nil
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if name, _, _ := strings.Cut(f.Tag.Get(tag), ","); name != "" && name != "-" {
			names = append(names, name)
		}
		names = append(names, keys(f.Type, tag)...)
	}
	return names
}
