package pgseam

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

// Statement is one SQL statement and what became of it. It is what the gate gets as a
// call's Detail.
type Statement struct {
	Operation string // such as "INSERT orders"
	SQL       string // with every value blanked, so it is safe to save
	Shape     string // a hash that stays the same when IDs, dates and numbers change
	Conn      string
	Holds     bool // the connection is still in a transaction afterwards
	Own       bool // one of the request's own IDs is in it

	verb      string
	savepoint string
	done      func(*Statement)

	// What became of it is only known after the gate has let it go.
	mu    sync.Mutex
	state state
	code  string // SQLSTATE, if it failed
	rows  int64
	began time.Time
	took  time.Duration
}

type state int

const (
	unknown    state = iota // not answered yet, or its transaction is still open
	committed               // it is there for good
	rolledBack              // it failed, or was undone
)

// NoEffect reports whether the statement changed nothing in the end: it failed, matched
// no rows, or was never committed.
func (s *Statement) NoEffect() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state != committed || s.rows == 0
}

// Took is how long the database needed.
func (s *Statement) Took() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.took
}

func (s *Statement) complete(tag string) {
	rows := int64(1) // for statements that don't count any, such as CALL
	if f := strings.Fields(tag); len(f) > 1 {
		if n, err := strconv.ParseInt(f[len(f)-1], 10, 64); err == nil {
			rows = n
		}
	}
	s.answered(func() { s.rows = rows })
}

func (s *Statement) fail(code string) {
	s.answered(func() { s.state, s.code = rolledBack, code })
}

// Code is the database's error code if the statement failed, and otherwise empty.
func (s *Statement) Code() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.code
}

// answered notes that the database, or we in its place, gave an answer.
func (s *Statement) answered(change func()) {
	s.mu.Lock()
	change()
	if !s.began.IsZero() {
		s.took = time.Since(s.began)
	}
	done := s.done
	s.done = nil
	s.mu.Unlock()
	if done != nil {
		done(s)
	}
}

func (s *Statement) settle(kept bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == unknown {
		s.state = rolledBack
		if kept {
			s.state = committed
		}
	}
}
