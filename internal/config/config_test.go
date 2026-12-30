package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDefaultsAreValid(t *testing.T) {
	c := Default()
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestStarterMatchesDefaults(t *testing.T) {
	got, err := Parse([]byte(Starter))
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	want.Redact = Redact{Headers: []string{}, JSONFields: []string{}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("starter file changes the defaults:\n got %+v\nwant %+v", got, want)
	}
}

func TestParseKeepsDefaultsForMissingKeys(t *testing.T) {
	c, err := Parse([]byte(`
schema_version: "1"
flow: checkout
limits: { max_in_flight: 5, slow_above: 0 }
faults:
  webhook-dup:
    - { type: duplicate_webhook }
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Flow != "checkout" || c.Limits.MaxInFlight != 5 {
		t.Errorf("file values not used: %+v", c)
	}
	if c.Limits.SlowAbove != 0 {
		t.Error("an explicit 0 was replaced by the default")
	}
	if c.Limits.RetryAfterMS != 1000 || c.Seams.Postgres.MaxPoolSize != 10 {
		t.Errorf("defaults lost: %+v", c)
	}
	if got := c.Faults["webhook-dup"]; len(got) != 1 || got[0].Type != "duplicate_webhook" {
		t.Errorf("faults = %+v", c.Faults)
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct{ name, yaml, want string }{
		{"empty file", "", "schema_version is missing"},
		{"newer schema", `schema_version: "2"`, `"2" isn't supported`},
		{"typo", "schema_version: \"1\"\ninvariant: {}", "field invariant not found"},
		{"bad URL", "schema_version: \"1\"\ntarget: { base_url: \"localhost:8080\" }", "target.base_url"},
		{"bad healthcheck", "schema_version: \"1\"\ntarget: { healthcheck: healthz }", "must start with /"},
		{"port range", "schema_version: \"1\"\nseams: { http_proxy_port: 70000 }", "seams.http_proxy_port is 70000"},
		{"multiplier too big", "schema_version: \"1\"\namplify: { default_multiplier: 5000 }", "between 1 and 1000"},
		{"reserved profile", "schema_version: \"1\"\nfaults: { load-threshold: [{ type: timeout }] }", "reserved"},
		{"empty profile", "schema_version: \"1\"\nfaults: { a: [] }", "faults.a has no faults"},
		{"unknown fault", "schema_version: \"1\"\nfaults: { a: [{ type: gremlins }] }", `"gremlins" is unknown`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestLoad(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "prescale.yaml")
	if c, err := Load(missing, true); err != nil || !reflect.DeepEqual(c, Default()) {
		t.Errorf("optional missing file: got %+v, %v", c, err)
	}
	if _, err := Load(missing, false); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("required missing file: error = %v", err)
	}
	if err := os.WriteFile(missing, []byte("nope: 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(missing, true); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("error should name the file, got %v", err)
	}
}

func TestChangedRules(t *testing.T) {
	was, now := Default().Invariants, Default().Invariants
	if got := was.Changes(now); len(got) != 0 {
		t.Errorf("nothing changed, but got %q", got)
	}
	now.MaxPoolWaitMS, now.IgnoreDuplicates = 0, []string{"POST /v1/logs"}
	want := []string{"ignore_duplicates was [] and is now [POST /v1/logs]", "max_pool_wait_ms was 500 and is now 0"}
	if got := was.Changes(now); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	// A new rule has to be in the list too.
	if fields := reflect.TypeFor[Invariants]().NumField(); fields != 5 {
		t.Errorf("there are %d rules, and Changes compares 5", fields)
	}
}
