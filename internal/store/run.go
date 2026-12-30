package store

import (
	"errors"
	"fmt"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/redact"
)

// Status is the result of a run.
type Status string

// Run results. They map to exit codes 0, 1 and 4.
const (
	StatusPass         Status = "pass"
	StatusFail         Status = "fail"
	StatusInconclusive Status = "inconclusive"
)

// Reasons for a result that isn't simply a pass or a failure.
const (
	ReasonLimitNotReached   = "limit_not_reached"   // a real pass: no ceiling was hit
	ReasonSeamUnmatched     = "seam_unmatched"      // the app made other calls than those recorded, or fewer
	ReasonEarlyError        = "early_error"         // the app replied with an error before any call
	ReasonReplyChanged      = "reply_changed"       // with nothing going wrong, the app replied differently
	ReasonEndless           = "endless"             // the app never stopped making calls, and broke no rule
	ReasonMixedUp           = "mixed_up"            // answers went to the wrong copies of the request
	ReasonFaultNotTriggered = "fault_not_triggered" // the fault's call was never made
	ReasonMachineTooSlow    = "machine_too_slow"    // the app's timeouts fired because of the machine
)

// MaxSeed is the largest seed. Bigger integers lose precision in JavaScript, and
// agents often read these files with it.
const MaxSeed = 1<<53 - 1

// Run is .prescale/<seed>.json: everything needed to understand a failure.
type Run struct {
	SchemaVersion   string      `json:"schema_version"`
	PrescaleVersion string      `json:"prescale_version"`
	FlowName        string      `json:"flow_name"`
	Seed            int64       `json:"seed"`
	Status          Status      `json:"status"`
	Config          RunConfig   `json:"config"`
	Outcome         Outcome     `json:"outcome"`
	DurationMS      int64       `json:"duration_ms"`
	Summary         Summary     `json:"summary"`
	Violations      []Violation `json:"violations"`
	Events          []Event     `json:"events"`
}

// RunConfig is what the run was asked to do. BreakingConcurrency is the smallest
// number of simultaneous copies that fails, or 0 if none did.
//
// Limits, Faults and IdenticalCopies are kept so that a replay does the same thing
// even after prescale.yaml has changed.
type RunConfig struct {
	Multiplier          int            `json:"multiplier"`
	BreakingConcurrency int            `json:"breaking_concurrency"`
	FaultProfile        string         `json:"fault_profile"`
	Limits              config.Limits  `json:"limits"`
	Faults              []config.Fault `json:"faults"`
	IdenticalCopies     bool           `json:"identical_copies"`

	// Rules and FlowRecordedAt aren't used again by a replay, which goes by the rules and
	// the recording there are now. They are kept so that it can say what has changed since.
	// Files from before there were such fields don't have them.
	Rules          config.Invariants `json:"rules,omitzero"`
	FlowRecordedAt time.Time         `json:"flow_recorded_at,omitzero"`
}

// Outcome says what caused the result, so that a lucky pass can't look like a fix.
type Outcome struct {
	// MinFailingConcurrency always equals RunConfig.BreakingConcurrency.
	MinFailingConcurrency int `json:"min_failing_concurrency"`
	// Trigger is "load" when having several copies caused the failure, "fault(<type>)"
	// when an injected fault did, or "none" when it happens all by itself.
	Trigger string `json:"trigger"`
	// Reason explains a pass or an inconclusive run. See the Reason constants.
	Reason string `json:"reason"`
	// Detail names what was missing in an inconclusive run, such as the call that was
	// never made and by how many requests.
	Detail       string `json:"detail"`
	SeamReached  bool   `json:"seam_reached"`
	LimitTripped bool   `json:"limit_tripped"`
	PeakInFlight int    `json:"peak_in_flight"`
}

// Summary holds the run's totals.
type Summary struct {
	TotalLogicalRequests int     `json:"total_logical_requests"`
	TotalSeamCalls       int     `json:"total_seam_calls"`
	MaxRetryFactor       float64 `json:"max_retry_factor"`
	DuplicateSideEffects int     `json:"duplicate_side_effects"`
	PoolStarvationEvents int     `json:"pool_starvation_events"`
}

// Violation is one broken invariant.
type Violation struct {
	ID               string   `json:"id"`
	Type             string   `json:"type"`
	Severity         string   `json:"severity"`
	Seam             string   `json:"seam"`
	Operation        string   `json:"operation"`
	LogicalRequestID string   `json:"logical_request_id"`
	EventIDs         []string `json:"event_ids"`
	Message          string   `json:"message"`
	RecoveryHint     string   `json:"recovery_hint"`
}

// Event is one thing that happened at a seam, in (virtual_ts_ms, seq) order.
type Event struct {
	ID               string `json:"id"`
	Seq              int    `json:"seq"`
	VirtualTSMS      int64  `json:"virtual_ts_ms"`
	LogicalRequestID string `json:"logical_request_id"`
	Seam             string `json:"seam"`
	Direction        string `json:"direction"`
	Operation        string `json:"operation"`
	InjectedFault    string `json:"injected_fault"`
	DurationMS       int64  `json:"duration_ms"`
	Status           string `json:"status"`
	// PayloadHash is taken after masking, so it can't be used to guess a secret.
	PayloadHash string `json:"payload_hash"`
	// WaitedMS is how long the request had to wait for its turn before it could make
	// this call: for a database connection, or for something the app itself limits.
	WaitedMS int64 `json:"waited_ms,omitempty"`
	// IdempotencyKey is the key the app sent, if any. Repeats with one key are safe.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// validate refuses results that would be vague or misleading to act on.
func (r *Run) validate() error {
	if err := checkSeed(r.Seed); err != nil {
		return err
	}
	if err := CheckName(r.FlowName); err != nil {
		return err
	}
	if r.Config.BreakingConcurrency != r.Outcome.MinFailingConcurrency {
		return fmt.Errorf("breaking_concurrency is %d but min_failing_concurrency is %d",
			r.Config.BreakingConcurrency, r.Outcome.MinFailingConcurrency)
	}
	switch r.Status {
	case StatusPass:
		if len(r.Violations) > 0 {
			return errors.New("a passing run can't have violations")
		}
		if !r.Outcome.SeamReached {
			return errors.New("a run that never reached the seam is inconclusive, not a pass")
		}
	case StatusInconclusive:
		if r.Outcome.Reason == "" {
			return errors.New("an inconclusive run needs a reason")
		}
	case StatusFail:
		if len(r.Violations) == 0 {
			return errors.New("a failing run needs at least one violation")
		}
		if r.Config.BreakingConcurrency < 1 {
			return errors.New("a failing run needs a breaking concurrency of at least 1")
		}
		if r.Outcome.Trigger == "" {
			return errors.New("a failing run needs a trigger")
		}
		for i, v := range r.Violations {
			if v.ID == "" || v.Type == "" || v.Seam == "" || v.Message == "" || v.RecoveryHint == "" {
				return fmt.Errorf("violation %d needs an id, type, seam, message and recovery hint", i+1)
			}
		}
	default:
		return fmt.Errorf("unknown status %q", r.Status)
	}
	return nil
}

// scrubbed returns a copy of r with secrets masked. It also turns nil lists into
// empty ones, so readers always find an array.
func (r Run) scrubbed(red *redact.Redactor) Run {
	violations := make([]Violation, len(r.Violations))
	for i, v := range r.Violations {
		v.Operation, _ = red.Text(v.Operation)
		v.Message, _ = red.Text(v.Message)
		v.EventIDs = append([]string{}, v.EventIDs...)
		violations[i] = v
	}
	events := make([]Event, len(r.Events))
	for i, e := range r.Events {
		e.Operation, _ = red.Text(e.Operation)
		events[i] = e
	}
	r.Violations, r.Events = violations, events
	r.Outcome.Detail, _ = red.Text(r.Outcome.Detail)
	r.Config.Faults = append([]config.Fault{}, r.Config.Faults...)
	return r
}
