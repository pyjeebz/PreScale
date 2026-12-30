// Package config reads the optional prescale.yaml file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	// SchemaVersion is the only prescale.yaml version this build reads.
	SchemaVersion = "1"
	// DefaultPath is where the file lives unless --config says otherwise.
	DefaultPath = "prescale.yaml"
	// LoadThreshold is the fault profile that injects nothing. Failures come only
	// from going over the ceilings in Limits, so they are caused by load.
	LoadThreshold = "load-threshold"
	// MaxMultiplier is the largest --at value.
	MaxMultiplier = 1000
)

// Config is prescale.yaml with defaults filled in.
type Config struct {
	SchemaVersion string             `yaml:"schema_version"`
	Flow          string             `yaml:"flow"`
	Target        Target             `yaml:"target"`
	Seams         Seams              `yaml:"seams"`
	Amplify       Amplify            `yaml:"amplify"`
	Limits        Limits             `yaml:"limits"`
	Faults        map[string][]Fault `yaml:"faults"`
	Invariants    Invariants         `yaml:"invariants"`
	Redact        Redact             `yaml:"redact"`
}

// Target is the app under test. v0.1 supports HTTP servers only.
type Target struct {
	StartCmd    string `yaml:"start_cmd"`
	BaseURL     string `yaml:"base_url"`
	Healthcheck string `yaml:"healthcheck"`
	ResetCmd    string `yaml:"reset_cmd"`
	// ReplayHeaders are added to every replayed request, for routes that need a login.
	// Values such as "Bearer ${TEST_TOKEN}" are filled in from the environment and are
	// never saved.
	ReplayHeaders map[string]string `yaml:"replay_headers"`
}

// Seams configures the boundaries PreScale sits on.
type Seams struct {
	HTTPProxyPort    int      `yaml:"http_proxy_port"`
	LLMUpstreamMatch []string `yaml:"llm_upstream_match"`
	Postgres         Postgres `yaml:"postgres"`
}

// Postgres configures the Postgres seam.
type Postgres struct {
	ListenPort  int `yaml:"listen_port"`
	MaxPoolSize int `yaml:"max_pool_size"`
}

// Amplify sets defaults for the amplify command.
type Amplify struct {
	DefaultMultiplier int    `yaml:"default_multiplier"`
	SeedBudget        int    `yaml:"seed_budget"`
	FaultProfile      string `yaml:"fault_profile"`
	// Vary names the request fields that must differ between copies, so that they are
	// different customers and not one customer 100 times. Nil means the usual names,
	// such as cart_id. An empty list makes every copy identical.
	Vary []string `yaml:"vary"`
}

// Limits are the ceilings a simulated upstream enforces. They are real limits, not
// odds: call number max_in_flight+1 always gets a 429, and call number
// max_in_flight never does. Zero turns a limit off. The JSON names are for run files.
type Limits struct {
	MaxInFlight  int `yaml:"max_in_flight" json:"max_in_flight"`
	RPM          int `yaml:"rpm" json:"rpm"`
	RetryAfterMS int `yaml:"retry_after_ms" json:"retry_after_ms"`
	SlowAbove    int `yaml:"slow_above" json:"slow_above"`
	SlowStepMS   int `yaml:"slow_step_ms" json:"slow_step_ms"`
	// DBPool is how many database transactions may be open at once; the next one waits.
	// It comes from seams.postgres.max_pool_size.
	DBPool int `yaml:"-" json:"db_pool"`
}

// Fault is one deterministic fault in a named profile. It fires on the given call
// to a matching seam, never by chance.
type Fault struct {
	Type    string `yaml:"type" json:"type"`
	Match   string `yaml:"match" json:"match"`
	Call    int    `yaml:"call" json:"call"`
	DelayMS int    `yaml:"delay_ms" json:"delay_ms"`
}

// FaultTypes lists the valid Fault.Type values.
var FaultTypes = []string{
	"timeout", "status_429", "status_500", "latency", "disconnect", "duplicate_webhook", "db_pause",
}

// Invariants are the rules a run must keep. The JSON names are for run files.
type Invariants struct {
	MaxRetryAmplification     int  `yaml:"max_retry_amplification" json:"max_retry_amplification"`
	AllowDuplicateSideEffects bool `yaml:"allow_duplicate_side_effects" json:"allow_duplicate_side_effects"`
	// IgnoreDuplicates lists calls that may repeat, such as "POST /v1/logs". A request may
	// also leave them out.
	IgnoreDuplicates          []string `yaml:"ignore_duplicates" json:"ignore_duplicates,omitempty"`
	MaxPoolWaitMS             int      `yaml:"max_pool_wait_ms" json:"max_pool_wait_ms"`
	MaxAgentRepeatedToolCalls int      `yaml:"max_agent_repeated_tool_calls" json:"max_agent_repeated_tool_calls"`
}

// Changes lists the rules that are different in now, such as "max_retry_amplification was
// 3 and is now 50".
func (i Invariants) Changes(now Invariants) []string {
	var out []string
	for _, r := range []struct {
		name    string
		was, is any
	}{
		{"max_retry_amplification", i.MaxRetryAmplification, now.MaxRetryAmplification},
		{"allow_duplicate_side_effects", i.AllowDuplicateSideEffects, now.AllowDuplicateSideEffects},
		{"ignore_duplicates", i.IgnoreDuplicates, now.IgnoreDuplicates},
		{"max_pool_wait_ms", i.MaxPoolWaitMS, now.MaxPoolWaitMS},
		{"max_agent_repeated_tool_calls", i.MaxAgentRepeatedToolCalls, now.MaxAgentRepeatedToolCalls},
	} {
		if was, is := fmt.Sprint(r.was), fmt.Sprint(r.is); was != is {
			out = append(out, fmt.Sprintf("%s was %s and is now %s", r.name, was, is))
		}
	}
	return out
}

// Redact adds names to mask. The built-in names are always masked too.
type Redact struct {
	Headers    []string `yaml:"headers"`
	JSONFields []string `yaml:"json_fields"`
}

// Default returns the settings used when there is no prescale.yaml.
func Default() Config {
	return Config{
		SchemaVersion: SchemaVersion,
		Target:        Target{BaseURL: "http://127.0.0.1:8080"},
		Seams: Seams{
			HTTPProxyPort:    19090,
			LLMUpstreamMatch: []string{"api.openai.com", "api.anthropic.com"},
			Postgres:         Postgres{ListenPort: 15432, MaxPoolSize: 10},
		},
		Amplify:    Amplify{DefaultMultiplier: 100, SeedBudget: 1, FaultProfile: LoadThreshold},
		Limits:     Limits{MaxInFlight: 10, RetryAfterMS: 1000, SlowAbove: 8, SlowStepMS: 20},
		Invariants: Invariants{MaxRetryAmplification: 3, MaxPoolWaitMS: 500, MaxAgentRepeatedToolCalls: 3},
	}
}

// Load reads path. When optional is true and the file doesn't exist, it returns
// the defaults.
func Load(path string, optional bool) (Config, error) {
	data, err := os.ReadFile(path)
	if optional && errors.Is(err, fs.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	c, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse reads YAML over the defaults and validates the result. Unknown keys are
// errors, so a typo can't silently switch a check off.
func Parse(data []byte) (Config, error) {
	c := Default()
	c.SchemaVersion = "" // the file must state it
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, err
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c *Config) validate() error {
	switch c.SchemaVersion {
	case SchemaVersion:
	case "":
		return fmt.Errorf("schema_version is missing; add schema_version: %q", SchemaVersion)
	default:
		return fmt.Errorf("schema_version %q isn't supported; this build reads %q", c.SchemaVersion, SchemaVersion)
	}

	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if u, err := url.Parse(c.Target.BaseURL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		bad("target.base_url %q must be an http or https address", c.Target.BaseURL)
	}
	if h := c.Target.Healthcheck; h != "" && !strings.HasPrefix(h, "/") {
		bad("target.healthcheck %q must start with /", h)
	}
	for _, f := range []struct {
		name          string
		got, min, max int
	}{
		{"seams.http_proxy_port", c.Seams.HTTPProxyPort, 1, 65535},
		{"seams.postgres.listen_port", c.Seams.Postgres.ListenPort, 1, 65535},
		{"seams.postgres.max_pool_size", c.Seams.Postgres.MaxPoolSize, 1, 10000},
		{"amplify.default_multiplier", c.Amplify.DefaultMultiplier, 1, MaxMultiplier},
		{"amplify.seed_budget", c.Amplify.SeedBudget, 1, 10000},
		{"limits.max_in_flight", c.Limits.MaxInFlight, 0, 1000000},
		{"limits.rpm", c.Limits.RPM, 0, 1000000000},
		{"limits.retry_after_ms", c.Limits.RetryAfterMS, 0, 3600000},
		{"limits.slow_above", c.Limits.SlowAbove, 0, 1000000},
		{"limits.slow_step_ms", c.Limits.SlowStepMS, 0, 3600000},
		{"invariants.max_retry_amplification", c.Invariants.MaxRetryAmplification, 1, 1000000},
		{"invariants.max_pool_wait_ms", c.Invariants.MaxPoolWaitMS, 0, 3600000},
		{"invariants.max_agent_repeated_tool_calls", c.Invariants.MaxAgentRepeatedToolCalls, 1, 1000000},
	} {
		if f.got < f.min || f.got > f.max {
			bad("%s is %d; it must be between %d and %d", f.name, f.got, f.min, f.max)
		}
	}
	if c.Amplify.FaultProfile == "" {
		bad("amplify.fault_profile is empty; use %q or a profile name", LoadThreshold)
	}

	profiles := make([]string, 0, len(c.Faults))
	for name := range c.Faults {
		profiles = append(profiles, name)
	}
	slices.Sort(profiles) // report problems in the same order every time
	for _, name := range profiles {
		if name == LoadThreshold {
			bad("faults.%s: this name is reserved for runs with no injected faults", name)
		}
		if len(c.Faults[name]) == 0 {
			bad("faults.%s has no faults", name)
		}
		for i, f := range c.Faults[name] {
			if !slices.Contains(FaultTypes, f.Type) {
				bad("faults.%s[%d].type %q is unknown; use one of %s", name, i, f.Type, strings.Join(FaultTypes, ", "))
			}
			if f.Call < 0 || f.DelayMS < 0 {
				bad("faults.%s[%d]: call and delay_ms can't be negative", name, i)
			}
		}
	}
	return errors.Join(errs...)
}

// Starter is the prescale.yaml that "prescale init" writes.
const Starter = `# PreScale settings. Every key except schema_version is optional.
schema_version: "1"

target:
  base_url: "http://127.0.0.1:8080"
  # healthcheck: "/healthz"
  # reset_cmd: "./scripts/reset-test-db.sh"   # runs before a recording and each attempt
  # replay_headers:                            # for routes that need a login
  #   authorization: "Bearer ${TEST_TOKEN}"    # read from your environment, never saved

amplify:
  default_multiplier: 100       # try up to this many copies at once
  fault_profile: load-threshold # fail only by going over the limits below
  # vary: [cart_id, email]      # fields that must differ between copies

# Ceilings the simulated upstream APIs enforce.
limits:
  max_in_flight: 10    # one more simultaneous call than this gets a 429
  rpm: 0               # calls per minute; 0 means no limit
  retry_after_ms: 1000

# Named single faults, run with: prescale amplify --faults slow-orders
# faults:
#   slow-orders:
#     - { type: timeout, match: "POST /v1/orders", call: 1 }

invariants:
  max_retry_amplification: 3
  allow_duplicate_side_effects: false
  max_agent_repeated_tool_calls: 3

# Extra names to mask. Authorization, cookies, API keys, tokens and passwords are
# always masked.
redact:
  headers: []
  json_fields: []
`
