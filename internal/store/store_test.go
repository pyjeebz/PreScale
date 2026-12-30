package store

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/redact"
)

func sampleFlow() Flow {
	return Flow{
		PrescaleVersion: "test",
		Name:            "checkout",
		RecordedAt:      time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC),
		Target:          FlowTarget{Command: []string{"./app", "--api-key", "SECRET1"}, Port: 8080},
		Trigger: Exchange{
			Request: Request{
				Method: "POST", URL: "http://127.0.0.1:8080/checkout?token=SECRET2",
				Header: http.Header{"Authorization": {"Bearer SECRET3"}, "Content-Type": {"application/json"}},
				Body:   Body(`{"cart_id":"c1","password":"SECRET4"}`),
			},
			Response: Response{Status: 200, Header: http.Header{"Set-Cookie": {"s=SECRET5"}}, Body: Body(`{"ok":true}`)},
		},
		Startup: []Call{{Seq: 1, Seam: "http", Exchange: Exchange{Request: Request{Method: "GET", URL: "https://api.test/config?api_key=SECRET9"}}}},
		Calls: []Call{{
			Seq: 1, Seam: "http", OffsetMS: 3,
			Exchange: Exchange{
				Request:    Request{Method: "POST", URL: "https://api.test/v1/charges", Header: http.Header{"X-Api-Key": {"SECRET6"}, "Idempotency-Key": {"k1"}}, Body: Body("amount=1&client_secret=SECRET7")},
				Response:   Response{Status: 200, Body: Body("\xff\x00\xfe")},
				DurationMS: 12,
			},
		}},
	}
}

func sampleRun() Run {
	return Run{
		PrescaleVersion: "test", FlowName: "checkout", Seed: 4819, Status: StatusFail,
		Config: RunConfig{
			Multiplier: 100, BreakingConcurrency: 11, FaultProfile: "load-threshold",
			Rules: config.Default().Invariants, FlowRecordedAt: time.Date(2026, 9, 21, 12, 0, 0, 0, time.UTC),
		},
		Outcome: Outcome{MinFailingConcurrency: 11, Trigger: "load", SeamReached: true, LimitTripped: true, PeakInFlight: 11},
		Violations: []Violation{{
			ID: "viol_01", Type: "retry_amplification", Severity: "error", Seam: "http", Operation: "POST /v1/charges",
			LogicalRequestID: "req_11", EventIDs: []string{"evt_1"}, Message: "12 calls for 1 request", RecoveryHint: "Wait for Retry-After.",
		}},
		Events: []Event{{ID: "evt_1", Seq: 1, Seam: "http", Direction: "outbound", Operation: "POST /v1/charges?token=SECRET8", Status: "429"}},
	}
}

func TestFlowRoundTripAndMasking(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), ".prescale"), nil)
	in := sampleFlow()
	path, saved, err := s.SaveFlow(in)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") {
		t.Errorf("a secret reached disk:\n%s", raw)
	}
	if saved.Redactions != 8 {
		t.Errorf("Redactions = %d, want 8", saved.Redactions)
	}
	if !reflect.DeepEqual(in, sampleFlow()) {
		t.Error("SaveFlow changed the caller's flow")
	}
	got, err := s.LoadFlow("checkout")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, saved) {
		t.Errorf("loaded flow differs:\n got %+v\nwant %+v", got, saved)
	}
	if got.Calls[0].Request.Header.Get("Idempotency-Key") != "k1" {
		t.Error("Idempotency-Key was lost; the duplicate detector needs it")
	}
	// Windows has no such modes. There, a file is as private as its folder.
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, %v; want 0600", info.Mode().Perm(), err)
	}
}

func TestExtraNamesAreMasked(t *testing.T) {
	s := Open(t.TempDir(), redact.New("cart_id"))
	_, saved, err := s.SaveFlow(sampleFlow())
	if err != nil {
		t.Fatal(err)
	}
	if body := string(saved.Trigger.Request.Body); strings.Contains(body, "c1") {
		t.Errorf("configured field not masked: %s", body)
	}
}

func TestSaveFlowRefuses(t *testing.T) {
	s := Open(t.TempDir(), nil)
	for name, change := range map[string]func(*Flow){
		"path in name":    func(f *Flow) { f.Name = "../evil" },
		"empty name":      func(f *Flow) { f.Name = "" },
		"no trigger":      func(f *Flow) { f.Trigger = Exchange{} },
		"compressed body": func(f *Flow) { f.Calls[0].Response.Header = http.Header{"Content-Encoding": {"gzip"}} },
	} {
		f := sampleFlow()
		change(&f)
		if _, _, err := s.SaveFlow(f); err == nil {
			t.Errorf("%s: SaveFlow accepted it", name)
		}
	}
	if names, err := s.Flows(); err != nil || len(names) != 0 {
		t.Errorf("refused flows left files: %v, %v", names, err)
	}
}

func TestRunRoundTripAndSchema(t *testing.T) {
	s := Open(t.TempDir(), nil)
	path, err := s.SaveRun(sampleRun())
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "4819.json" {
		t.Errorf("path = %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") {
		t.Errorf("a secret reached disk:\n%s", raw)
	}

	// The field names are a public contract, so spell them out.
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	requireKeys(t, "run", doc, "schema_version", "prescale_version", "flow_name", "seed", "status", "config", "outcome", "duration_ms", "summary", "violations", "events")
	requireKeys(t, "config", doc["config"], "multiplier", "breaking_concurrency", "fault_profile", "limits", "faults", "identical_copies", "rules", "flow_recorded_at")
	requireKeys(t, "outcome", doc["outcome"], "min_failing_concurrency", "trigger", "reason", "detail", "seam_reached", "limit_tripped", "peak_in_flight")
	requireKeys(t, "summary", doc["summary"], "total_logical_requests", "total_seam_calls", "max_retry_factor", "duplicate_side_effects", "pool_starvation_events")
	requireKeys(t, "violation", doc["violations"].([]any)[0], "id", "type", "severity", "seam", "operation", "logical_request_id", "event_ids", "message", "recovery_hint")
	requireKeys(t, "event", doc["events"].([]any)[0], "id", "seq", "virtual_ts_ms", "logical_request_id", "seam", "direction", "operation", "injected_fault", "duration_ms", "status", "payload_hash")

	got, err := s.LoadRun(4819)
	if err != nil || got.Outcome != sampleRun().Outcome || len(got.Violations) != 1 {
		t.Errorf("LoadRun = %+v, %v", got, err)
	}
}

func TestDetailIsMasked(t *testing.T) {
	r := Run{FlowName: "checkout", Seed: 1, Status: StatusInconclusive, Outcome: Outcome{Reason: ReasonSeamUnmatched, Detail: "The request made POST /pay?token=SECRET1, which isn't in the recording."}}
	s := Open(t.TempDir(), nil)
	if _, err := s.SaveReplay(r); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadReplay(1); err != nil || strings.Contains(got.Outcome.Detail, "SECRET") || !strings.Contains(got.Outcome.Detail, "POST /pay") {
		t.Errorf("detail %q, %v", got.Outcome.Detail, err)
	}
}

// Seeds are committed, so files from earlier versions have to keep working.
func TestRunFileWithoutTheNewFields(t *testing.T) {
	dir := t.TempDir()
	old := `{"schema_version":"1","flow_name":"checkout","seed":7,"status":"fail","config":{"multiplier":100,"breaking_concurrency":11},"outcome":{"min_failing_concurrency":11,"trigger":"load"}}`
	if err := os.WriteFile(filepath.Join(dir, "7.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(dir, nil).LoadRun(7)
	if err != nil || r.Config.BreakingConcurrency != 11 || r.Config.Rules.MaxRetryAmplification != 0 || !r.Config.FlowRecordedAt.IsZero() {
		t.Errorf("run %+v, %v", r, err)
	}
}

func requireKeys(t *testing.T, where string, v any, want ...string) {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T, want an object", where, v)
	}
	for _, k := range want {
		if _, ok := m[k]; !ok {
			t.Errorf("%s has no %q", where, k)
		}
	}
	if len(m) != len(want) {
		t.Errorf("%s has %d keys, want %d: %v", where, len(m), len(want), m)
	}
}

func TestEmptyListsAreArrays(t *testing.T) {
	s := Open(t.TempDir(), nil)
	path, err := s.SaveRun(Run{FlowName: "checkout", Seed: 1, Status: StatusPass, Outcome: Outcome{SeamReached: true}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "null") {
		t.Errorf("found null in:\n%s", raw)
	}
}

func TestSaveRunRefusesMisleadingResults(t *testing.T) {
	s := Open(t.TempDir(), nil)
	for name, change := range map[string]func(*Run){
		"fail without a hint":       func(r *Run) { r.Violations[0].RecoveryHint = "" },
		"fail without violations":   func(r *Run) { r.Violations = nil },
		"fail without a trigger":    func(r *Run) { r.Outcome.Trigger = "" },
		"fail at concurrency 0":     func(r *Run) { r.Config.BreakingConcurrency, r.Outcome.MinFailingConcurrency = 0, 0 },
		"two different thresholds":  func(r *Run) { r.Outcome.MinFailingConcurrency = 1 },
		"pass with violations":      func(r *Run) { r.Status = StatusPass },
		"pass that reached no seam": func(r *Run) { r.Status, r.Violations, r.Outcome.SeamReached = StatusPass, nil, false },
		"inconclusive, no reason":   func(r *Run) { r.Status = StatusInconclusive },
		"unknown status":            func(r *Run) { r.Status = "meh" },
		"negative seed":             func(r *Run) { r.Seed = -1 },
		"seed too big for JSON":     func(r *Run) { r.Seed = MaxSeed + 1 },
	} {
		r := sampleRun()
		change(&r)
		if _, err := s.SaveRun(r); err == nil {
			t.Errorf("%s: SaveRun accepted it", name)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, nil)
	if _, err := s.LoadRun(7); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing run: %v", err)
	}
	if _, err := s.LoadFlow("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing flow: %v", err)
	}
	if _, err := s.LoadFlow("../../etc/passwd"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("unsafe name should be refused before reading: %v", err)
	}
	for file, content := range map[string]string{"8.json": `{"schema_version":"2"}`, "9.json": `{`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.LoadRun(8); err == nil || !strings.Contains(err.Error(), `schema_version "2"`) {
		t.Errorf("newer schema: %v", err)
	}
	if _, err := s.LoadRun(9); err == nil || !strings.Contains(err.Error(), "isn't valid JSON") {
		t.Errorf("broken file: %v", err)
	}
}

func TestLists(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, nil)
	if f, err := s.Flows(); err != nil || f != nil {
		t.Errorf("empty store: %v, %v", f, err)
	}
	for _, seed := range []int64{100, 9} {
		r := sampleRun()
		r.Seed = seed
		if _, err := s.SaveRun(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"notes.json", "007.json", "12.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.SaveFlow(sampleFlow()); err != nil {
		t.Fatal(err)
	}
	if seeds, err := s.Seeds(); err != nil || !reflect.DeepEqual(seeds, []int64{9, 100}) {
		t.Errorf("Seeds = %v, %v", seeds, err)
	}
	if flows, err := s.Flows(); err != nil || !reflect.DeepEqual(flows, []string{"checkout"}) {
		t.Errorf("Flows = %v, %v", flows, err)
	}
}
