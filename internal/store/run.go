package store

import (
	"errors"
	"fmt"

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
type RunConfig struct {
	Multiplier          int    `json:"multiplier"`
	BreakingConcurrency int    `json:"breaking_concurrency"`
	FaultProfile        string `json:"fault_profile"`
}

// Outcome says what caused the result, so that a lucky pass can't look like a fix.
type Outcome struct {
	// MinFailingConcurrency always equals RunConfig.BreakingConcurrency.
	MinFailingConcurrency int `json:"min_failing_concurrency"`
	// Trigger is "load" when going over a limit caused the failure, or
	// "fault(<type>)" when an injected fault did.
	Trigger string `json:"trigger"`
	// Reason explains a pass or an inconclusive run: "limit_not_reached",
	// "seam_unmatched" or "early_error".
	Reason       string `json:"reason"`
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
	return r
}
