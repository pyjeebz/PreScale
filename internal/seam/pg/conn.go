package pgseam

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pyjeebz/prescale/internal/scheduler"
)

// conn is one connection of the app, with its own connection to the database.
//
// Three goroutines work on it. One reads what the app sends, so that we notice at once
// when the app goes away. One takes those messages through the gate and on to the
// database. One brings the answers back and keeps track of what they mean. No lock is
// ever held while waiting for the database or for the gate.
type conn struct {
	p      *Proxy
	id     string
	client net.Conn
	opened func() // called once the app is logged in, or has given up

	// Only the goroutine that sends to the database uses these.
	out      *bufio.Writer
	prepared map[string]parsed
	portals  map[string]*portal
	inTx     bool // whether the connection is in a transaction once all sent so far has run
	gated    bool // some statement went through a gate
	undo     bool // a COMMIT was made to fail, so the transaction has to end; see undoAfter

	mu      sync.Mutex
	server  net.Conn
	closed  bool
	key     string             // cancels a statement on this connection
	waiting context.CancelFunc // set while a statement is at the gate
	cancels bool               // the app asked to cancel that statement
	owner   int                // the request that the open transaction belongs to

	// Messages are answered in order, so the first pending unit is the one the database
	// is talking about. A batch is everything up to a Sync, or one simple query. After an
	// error, the database skips the rest of the batch.
	pending     []*unit
	batch       int
	failedBatch int
	batchFailed bool
	status      byte // I: no transaction, T: in one, E: in one that failed

	// done holds the statements whose transaction hasn't ended yet.
	done       []*Statement
	savepoints []savepoint
}

// unit is a message to the database that gets an answer of its own.
type unit struct {
	kind       byte // Q: simple query, E: execute, S: sync, F: function call
	statements []*Statement
	next       int // the statement in a simple query that is answered next
	batch      int
	disguise   []byte // our own error, to send in place of the database's
	hidden     bool   // our own message, which the app doesn't know about
	copyIn     bool   // the database is taking COPY data from the app
	copyEnded  bool
}

type portal struct {
	parsed
	params []string
	ran    bool
}

type savepoint struct {
	name string
	at   int // how many statements were done before it
}

func (c *conn) attach(server net.Conn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.server = server
	return !c.closed
}

func (c *conn) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.client.Close()
	if c.server != nil {
		c.server.Close()
	}
}

func (c *conn) serve(in *bufio.Reader) {
	ctx, gone := context.WithCancel(context.Background())
	defer gone()
	messages := make(chan []byte, 64)
	var work sync.WaitGroup
	work.Go(func() {
		defer close(messages)
		defer gone()
		for {
			m, err := readMessage(in)
			if err != nil {
				return
			}
			select {
			case messages <- m:
			case <-ctx.Done():
				return
			}
		}
	})
	work.Go(func() {
		defer c.close()
		c.fromServer()
	})

	c.out = bufio.NewWriter(c.server)
	for m := range messages {
		if err := c.fromClient(ctx, m); err != nil {
			break
		}
		if len(messages) == 0 && c.out.Flush() != nil {
			break
		}
	}
	_ = c.out.Flush() // such as a last goodbye
	c.close()
	gone()
	work.Wait()
	c.finish()
}

// finish settles what the end of the connection decides: whatever wasn't committed is
// rolled back.
func (c *conn) finish() {
	c.mu.Lock()
	var failed []*Statement
	for _, u := range c.pending {
		failed = append(failed, u.statements[min(u.next, len(u.statements)):]...)
	}
	c.settle(false)
	c.mu.Unlock()
	c.fail(failed, notRun)
	if run := c.p.current(); run != nil && c.gated {
		run.Gate.Release(Host, c.id)
	}
}

func readMessage(r *bufio.Reader) ([]byte, error) {
	head := make([]byte, 5)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, err
	}
	size := int64(binary.BigEndian.Uint32(head[1:])) - 4
	if size < 0 || size > 1<<30 {
		return nil, errors.New("not a Postgres message")
	}
	var b bytes.Buffer
	b.Write(head)
	if size < 1<<20 { // don't trust a larger number before the data is here
		b.Grow(int(size))
	}
	if _, err := io.CopyN(&b, r, size); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

var errDropped = errors.New("the schedule drops this connection")

// fromClient passes one message on, once the gate lets it.
func (c *conn) fromClient(ctx context.Context, m []byte) error {
	r := reader(m[5:])
	open := c.transaction()
	switch m[0] {
	case 'Q':
		u := &unit{kind: 'Q'}
		for _, p := range parseSQL(r.text()) {
			st := c.statement(p, nil)
			u.statements = append(u.statements, st)
			if u.disguise != nil {
				continue
			}
			var err error
			if u.disguise, err = c.pass(ctx, st, p, nil); err != nil {
				c.fail(u.statements, notRun)
				return err
			}
		}
		if u.disguise != nil {
			// None of it runs, so whatever was open still is.
			c.inTx, c.undo = open, c.undo && open
			m = message('Q', []byte("prescale stopped this statement\x00"))
		}
		c.push(u)
	case 'P':
		name := r.text()
		c.prepared[name] = parsed{verb: "", quiet: true}
		if all := parseSQL(r.text()); len(all) > 0 {
			c.prepared[name] = all[0]
		}
	case 'B':
		name := r.text()
		c.portals[name] = &portal{parsed: c.prepared[r.text()], params: r.params()}
	case 'E':
		u := &unit{kind: 'E'}
		// Asking for more rows of the same portal isn't a new statement.
		if p := c.portals[r.text()]; p != nil && !p.ran && p.verb != "" {
			p.ran = true
			st := c.statement(p.parsed, p.params)
			u.statements = []*Statement{st}
			var err error
			if u.disguise, err = c.pass(ctx, st, p.parsed, p.params); err != nil {
				c.fail(u.statements, notRun)
				return err
			}
			if u.disguise != nil {
				m = message('E', []byte("prescale stopped this statement\x00\x00\x00\x00\x00"))
			}
		}
		c.push(u)
	case 'S', 'F':
		c.push(&unit{kind: m[0]})
	case 'c', 'f':
		c.copyEnded()
	}
	_, err := c.out.Write(m)
	if err == nil && c.undo && (m[0] == 'Q' || m[0] == 'S') {
		err = c.undoAfter()
	}
	return err
}

// undoAfter ends a transaction whose COMMIT was made to fail. A real failed COMMIT ends
// the transaction too, but the error we provoked leaves it open. So this sends a ROLLBACK
// of our own, and the app is only told that the database is ready once that is done.
func (c *conn) undoAfter() error {
	c.undo, c.inTx = false, false
	c.push(&unit{kind: 'Q', hidden: true})
	_, err := c.out.Write(message('Q', []byte("ROLLBACK\x00")))
	return err
}

// transaction reports whether one is open once everything sent so far has run.
func (c *conn) transaction() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) == 0 {
		c.inTx = c.status != 'I' // what the database says beats our own count
	}
	return c.inTx
}

// statement notes a statement that is about to be sent.
func (c *conn) statement(p parsed, params []string) *Statement {
	st := &Statement{Operation: p.operation, SQL: p.safe, Shape: shapeOf(p, params), Conn: c.id, verb: p.verb, savepoint: p.name, Holds: c.inTx}
	switch p.verb {
	case "BEGIN":
		st.Holds = true
	case "COMMIT", "ROLLBACK":
		st.Holds = false
	case "PREPARE":
		st.Holds = st.Holds && p.quiet // PREPARE TRANSACTION ends it
	}
	return st
}

// pass takes a statement through the gate. If the schedule wants it to fail, pass returns
// the error for the app.
//
// The error isn't sent from here. The caller sends the database something that can't work
// in place of the statement, and the text of the real error is swapped on the way back.
// So the transaction really fails, just as it would in production, and the connection is
// left in a state that every driver knows how to handle.
func (c *conn) pass(ctx context.Context, st *Statement, p parsed, params []string) (failure []byte, err error) {
	run := c.p.current()
	before := c.inTx
	if run == nil || run.Gate == nil || p.quiet {
		c.inTx = st.Holds
		return nil, nil
	}
	if err := c.out.Flush(); err != nil {
		return nil, err
	}
	owner := 0
	if run.Owner != nil {
		owner = run.Owner(slices.Concat(p.values, params)...)
	}
	st.Own = owner > 0 && (run.Sure == nil || run.Sure(owner, slices.Concat(p.values, params)...))
	if owner > 0 && run.Restore != nil {
		p.values, params = slices.Clone(p.values), slices.Clone(params)
		for _, list := range [][]string{p.values, params} {
			for i := range list {
				list[i] = run.Restore(list[i], owner)
			}
		}
		st.Shape = shapeOf(p, params)
	}
	c.mu.Lock()
	if owner == 0 && before {
		owner = c.owner // one transaction is the work of one request
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.waiting, c.cancels = cancel, false
	c.mu.Unlock()

	took, usual := int64(0), 0
	if run.Recorded != nil {
		if took, usual = run.Recorded(st.Shape); usual == 0 {
			// Many apps put a new random ID in each try, and an ID can look like anything. So
			// values that weren't recorded don't make it another statement.
			st.Shape = shapeOf(parsed{safe: "new " + p.safe}, nil)
		}
	}
	c.gated = true
	st.mu.Lock()
	st.done = run.Done
	st.mu.Unlock()
	answer := run.Gate.Do(ctx, scheduler.Call{
		Seam: Seam, Host: Host, Operation: st.Operation, Payload: st.Shape, Shape: st.Shape, Request: owner, Usual: usual,
		Conn: c.id, Holds: st.Holds, Detail: st,
		Resolve: func(request int) (int64, bool) {
			c.mu.Lock()
			c.owner = request
			c.mu.Unlock()
			// The real database answers, so a statement that wasn't recorded is fine too.
			return max(1, took), true
		},
	})
	c.mu.Lock()
	c.waiting = nil
	canceled := c.cancels
	c.mu.Unlock()
	if answer.Action == scheduler.Respond || answer.Action == scheduler.Early {
		c.inTx = st.Holds
		return nil, nil
	}
	if !before {
		run.Gate.Release(Host, c.id) // the transaction never began
	}
	c.undo = before && !st.Holds
	switch {
	case canceled:
		return errorMessage("ERROR", "57014", "canceling statement due to user request"), nil
	case answer.Action == scheduler.Disconnect:
		return nil, errDropped
	case answer.Action == scheduler.Fail500:
		return errorMessage("ERROR", "40001", "could not serialize access due to concurrent update"), nil
	case answer.Action == scheduler.Reject429:
		return errorMessage("ERROR", "53300", "sorry, too many clients already"), nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	}
	return errorMessage("ERROR", "57P01", "prescale: the run is over"), nil
}

// cancelWaiting stops the statement at the gate, if there is one.
func (c *conn) cancelWaiting() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waiting == nil {
		return false
	}
	c.cancels = true
	c.waiting()
	return true
}

// push notes a message before it is sent, so that its answer can be recognised.
func (c *conn) push(u *unit) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u.batch = c.batch
	switch u.kind {
	case 'E':
		if u.batch == c.failedBatch {
			c.fail(u.statements, notRun) // the database will skip it
			return
		}
	case 'S':
		if len(c.pending) > 0 && c.pending[0].copyIn && !c.pending[0].copyEnded {
			return // the database ignores these while it takes COPY data
		}
		c.batch++
	default:
		c.batch++
	}
	for _, st := range u.statements {
		st.mu.Lock()
		st.began = time.Now()
		st.mu.Unlock()
	}
	c.pending = append(c.pending, u)
}

func (c *conn) copyEnded() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) > 0 {
		c.pending[0].copyEnded = true
	}
}

// notRun stands in for an error code when the database never got to a statement.
const notRun = "not run"

func (c *conn) fail(all []*Statement, code string) {
	for _, st := range all {
		st.fail(code)
	}
}

// settle decides for every statement of a transaction. It is called with c.mu held.
func (c *conn) settle(committed bool) {
	for _, st := range c.done {
		st.settle(committed)
	}
	c.done, c.savepoints = nil, nil
}

// fromServer brings the database's answers back until the connection ends. What a
// message means is noted before the app gets it, because the app may act on it at once.
func (c *conn) fromServer() {
	in, out := bufio.NewReader(c.server), bufio.NewWriter(c.client)
	defer out.Flush() //nolint:errcheck // the app may have gone, which is fine
	for {
		head, err := in.Peek(5)
		if err != nil {
			return
		}
		size := int64(binary.BigEndian.Uint32(head[1:])) + 1
		if strings.IndexByte("CIsEZGKR", head[0]) < 0 {
			if _, err := io.CopyN(out, in, size); err != nil {
				return
			}
		} else {
			m, err := readMessage(in)
			if err != nil {
				return
			}
			if _, err := out.Write(c.note(m)); err != nil { // nothing, for an answer to our own message
				return
			}
		}
		if in.Buffered() == 0 && out.Flush() != nil {
			return
		}
	}
}

// note keeps track of what a message from the database means, and returns what to send
// to the app: the same message, unless it is about something that we did.
func (c *conn) note(m []byte) []byte {
	body := m[5:]
	if m[0] == 'R' {
		// This way of logging in proves that both ends share one TLS connection. Here the
		// database has one with us, and the app has none.
		return message('R', bytes.Replace(body, []byte("SCRAM-SHA-256-PLUS\x00"), nil, 1))
	}
	if m[0] == 'K' {
		c.p.mu.Lock()
		c.key = string(body)
		c.p.keys[c.key] = c
		c.p.mu.Unlock()
		return m
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var first *unit
	if len(c.pending) > 0 {
		first = c.pending[0]
	}
	switch m[0] {
	case 'C': // a statement is complete
		if first != nil && first.hidden {
			c.settle(false)
			return nil
		}
		r := reader(body)
		c.complete(first, r.text())
	case 'I', 's': // an empty query, or all the rows the app asked for this time
		if first != nil && first.kind == 'E' {
			c.complete(first, "")
		}
	case 'G':
		if first == nil {
			break
		}
		first.copyIn = true
		for len(c.pending) > 1 && c.pending[1].kind == 'S' {
			c.pending = slices.Delete(c.pending, 1, 2) // the database ignores these now
		}
	case 'E':
		return c.failed(first, m)
	case 'Z':
		c.opened()
		c.ready(body)
		if len(c.pending) > 0 && c.pending[0].hidden {
			return nil // not quite: our ROLLBACK comes first
		}
	}
	return m
}

func (c *conn) complete(u *unit, tag string) {
	if u == nil || u.kind != 'Q' && u.kind != 'E' {
		return
	}
	if u.kind == 'E' {
		c.pending = c.pending[1:]
	}
	if u.next >= len(u.statements) {
		return
	}
	st := u.statements[u.next]
	u.next++
	st.complete(tag)
	switch st.verb {
	case "COMMIT":
		c.settle(tag == "COMMIT") // committing a failed transaction says ROLLBACK
	case "ROLLBACK":
		c.settle(false)
	case "PREPARE":
		if tag == "PREPARE TRANSACTION" {
			c.settle(true)
		}
	case "SAVEPOINT":
		c.savepoints = append(c.savepoints, savepoint{st.savepoint, len(c.done)})
	case "ROLLBACK TO":
		for i := len(c.savepoints) - 1; i >= 0; i-- {
			if s := c.savepoints[i]; s.name == st.savepoint {
				for _, undone := range c.done[s.at:] {
					undone.settle(false)
				}
				c.done, c.savepoints = c.done[:s.at], c.savepoints[:i+1]
				break
			}
		}
	case "BEGIN":
	default:
		c.done = append(c.done, st)
	}
}

func (c *conn) failed(u *unit, m []byte) []byte {
	c.batchFailed = true
	if u == nil {
		c.failedBatch = c.batch
		return m
	}
	c.failedBatch = u.batch
	if u.disguise != nil {
		m = u.disguise
	}
	code := errorCode(m[5:])
	switch u.kind {
	case 'Q':
		rest := u.statements[min(u.next, len(u.statements)):]
		c.fail(rest[:min(1, len(rest))], code)
		c.fail(rest[min(1, len(rest)):], notRun)
		u.next = len(u.statements)
	case 'E':
		for len(c.pending) > 0 && c.pending[0].kind == 'E' && c.pending[0].batch == u.batch {
			c.fail(c.pending[0].statements, code)
			c.pending, code = c.pending[1:], notRun
		}
	}
	return m
}

// errorCode finds the code in an error's list of fields.
func errorCode(body []byte) string {
	r := reader(body)
	for len(r) > 1 {
		kind := r.take(1)[0]
		if v := r.text(); kind == 'C' {
			return v
		}
	}
	return "unknown"
}

// ready is the database saying that a batch is over, and whether a transaction is open.
func (c *conn) ready(body []byte) {
	for len(c.pending) > 0 {
		u := c.pending[0]
		c.pending = c.pending[1:]
		if u.kind != 'E' {
			break
		}
	}
	if len(body) > 0 {
		c.status = body[0]
	}
	if c.status == 'I' {
		// Statements outside a transaction are committed at the end of their batch.
		c.settle(!c.batchFailed)
	}
	c.batchFailed = false
}

// reader takes a message apart. Past the end it returns nothing, never an error: the
// database judges whether a message is right.
type reader []byte

func (r *reader) take(n int) []byte {
	n = max(0, min(n, len(*r)))
	out := (*r)[:n]
	*r = (*r)[n:]
	return out
}

func (r *reader) text() string {
	i := bytes.IndexByte(*r, 0)
	if i < 0 {
		return string(r.take(len(*r)))
	}
	s := string(r.take(i))
	r.take(1)
	return s
}

func (r *reader) number(size int) int {
	b := r.take(size)
	switch {
	case size == 2 && len(b) == 2:
		return int(binary.BigEndian.Uint16(b))
	case size == 4 && len(b) == 4:
		return int(int32(binary.BigEndian.Uint32(b))) //nolint:gosec // the protocol's own type
	}
	return 0
}

// params reads the values in a Bind message as text.
func (r *reader) params() []string {
	formats := make([]int, r.number(2))
	for i := range formats {
		formats[i] = r.number(2)
	}
	var out []string
	for i := range r.number(2) {
		size := r.number(4)
		format := 0
		switch {
		case len(formats) == 1:
			format = formats[0]
		case i < len(formats):
			format = formats[i]
		}
		if size < 0 {
			out = append(out, "NULL")
			continue
		}
		out = append(out, valueText(format, r.take(size)))
	}
	return out
}

// valueText makes a value readable. We don't know its type, so for a binary one this goes
// by how it looks. It only has to be the same each time, and to show IDs.
func valueText(format int, b []byte) string {
	switch {
	case format == 0 || readable(b):
		return string(b)
	case len(b) > 1 && b[0] == 1 && readable(b[1:]): // jsonb
		return string(b[1:])
	case len(b) == 16: // a UUID
		h := hex.EncodeToString(b)
		return fmt.Sprintf("%s-%s-%s-%s-%s", h[:8], h[8:12], h[12:16], h[16:20], h[20:])
	case len(b) == 8:
		return strconv.FormatUint(binary.BigEndian.Uint64(b), 10)
	case len(b) == 4:
		return strconv.FormatUint(uint64(binary.BigEndian.Uint32(b)), 10)
	case len(b) == 2:
		return strconv.FormatUint(uint64(binary.BigEndian.Uint16(b)), 10)
	}
	return hex.EncodeToString(b)
}

func readable(b []byte) bool {
	return utf8.Valid(b) && !bytes.ContainsFunc(b, func(r rune) bool { return !unicode.IsPrint(r) && !unicode.IsSpace(r) })
}
