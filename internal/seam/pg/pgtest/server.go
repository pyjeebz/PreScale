package pgtest

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Server is a pretend Postgres. It has tables of single text values, transactions with
// savepoints, and "SELECT pg_sleep()", which takes until it is canceled. In a table whose
// name ends in "_once", a value can only be there once.
type Server struct {
	ln net.Listener

	mu       sync.Mutex
	rows     map[string][]string
	log      []string
	sleepers map[string]chan struct{}
	conns    int
}

// Start starts a server.
func Start() (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	s := &Server{ln: ln, rows: map[string][]string{}, sleepers: map[string]chan struct{}{}}
	if err == nil {
		go s.accept()
	}
	return s, err
}

// URL is the server's address.
func (s *Server) URL() string { return "postgres://app@" + s.ln.Addr().String() + "/shop" }

// Close stops taking connections.
func (s *Server) Close() error { return s.ln.Close() }

// Rows returns what is in a table.
func (s *Server) Rows(table string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rows[table])
}

// Log returns every statement that got here, in order.
func (s *Server) Log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}

func (s *Server) accept() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.serve(conn)
	}
}

type session struct {
	*Server
	key    string
	status byte
	undo   []insert // of the open transaction
	saved  map[string]int
	failed bool // skipping to the next Sync
}

type insert struct{ table, value string }

func (s *Server) serve(conn net.Conn) {
	defer conn.Close()
	in := bufio.NewReader(conn)
	head := make([]byte, 8)
	if _, err := io.ReadFull(in, head); err != nil {
		return
	}
	rest := make([]byte, binary.BigEndian.Uint32(head)-8)
	if _, err := io.ReadFull(in, rest); err != nil {
		return
	}
	s.mu.Lock()
	if binary.BigEndian.Uint32(head[4:]) == 80877102 {
		if wake := s.sleepers[string(rest)]; wake != nil {
			close(wake)
			delete(s.sleepers, string(rest))
		}
		s.mu.Unlock()
		return
	}
	s.conns++
	c := &session{Server: s, key: fmt.Sprintf("%08d", s.conns), status: 'I'}
	s.mu.Unlock()
	defer c.rollback(0)
	out := slices.Concat(Message('R', []byte{0, 0, 0, 0}), Message('K', []byte(c.key)), c.ready())
	var sql string
	var params []string
	for {
		if _, err := conn.Write(out); err != nil {
			return
		}
		kind, body, err := Read(in)
		if err != nil || kind == 'X' {
			return
		}
		out = nil
		switch {
		case kind == 'Q':
			for _, one := range strings.Split(strings.Trim(string(body), "\x00; "), ";") {
				answer, ok := c.run(strings.TrimSpace(one), nil)
				if out = append(out, answer...); !ok {
					break
				}
			}
			out = append(out, c.ready()...)
		case kind == 'S':
			c.failed = false
			out = c.ready()
		case c.failed:
		case kind == 'P':
			sql = strings.Split(string(body), "\x00")[1]
			out = Message('1', nil)
		case kind == 'B':
			params = nil
			for b := body[4:]; len(b) > 6; {
				if params == nil {
					b = b[2:]
				}
				n := binary.BigEndian.Uint32(b)
				params, b = append(params, string(b[4:4+n])), b[4+n:]
			}
			out = Message('2', nil)
		case kind == 'E':
			if string(body[:1]) != "\x00" {
				out, c.failed = c.error("34000", "no such portal"), true
				break
			}
			var ok bool
			out, ok = c.run(sql, params)
			c.failed = !ok
		}
	}
}

func (c *session) ready() []byte { return Message('Z', []byte{c.status}) }

func (c *session) error(code, text string) []byte {
	if c.status == 'T' {
		c.status = 'E'
	}
	return Message('E', []byte("SERROR\x00C"+code+"\x00M"+text+"\x00\x00"))
}

func (c *session) rollback(to int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, u := range slices.Backward(c.undo[to:]) {
		i := slices.Index(c.rows[u.table], u.value)
		c.rows[u.table] = slices.Delete(c.rows[u.table], i, i+1)
	}
	c.undo = c.undo[:to]
}

var insertSQL = regexp.MustCompile(`^INSERT INTO (\w+) VALUES \((?:'([^']*)'|\$1)\)( ON CONFLICT DO NOTHING)?$`)

func (c *session) run(sql string, params []string) (answer []byte, ok bool) {
	tag := func(s string) ([]byte, bool) { return Message('C', []byte(s+"\x00")), true }
	c.mu.Lock()
	c.log = append(c.log, sql)
	c.mu.Unlock()
	word := strings.Fields(sql + " ?")
	if c.status == 'E' && word[0] != "ROLLBACK" && word[0] != "COMMIT" {
		return c.error("25P02", "current transaction is aborted"), false
	}
	switch {
	case word[0] == "BEGIN":
		c.status, c.saved = 'T', map[string]int{}
		return tag("BEGIN")
	case word[0] == "COMMIT" && c.status != 'E':
		c.status, c.undo = 'I', nil
		return tag("COMMIT")
	case word[0] == "SAVEPOINT":
		c.saved[word[1]] = len(c.undo)
		return tag("SAVEPOINT")
	case word[0] == "ROLLBACK" && word[1] == "TO":
		c.rollback(c.saved[word[2]])
		c.status = 'T'
		return tag("ROLLBACK")
	case word[0] == "ROLLBACK" || word[0] == "COMMIT":
		c.rollback(0)
		c.status = 'I'
		return tag("ROLLBACK")
	case strings.HasPrefix(sql, "SELECT pg_sleep"):
		wake := make(chan struct{})
		c.mu.Lock()
		c.sleepers[c.key] = wake
		c.mu.Unlock()
		select {
		case <-wake:
		case <-time.After(20 * time.Second):
		}
		return c.error("57014", "canceling statement due to user request"), false
	case word[0] == "SELECT":
		return tag("SELECT 1")
	}
	m := insertSQL.FindStringSubmatch(sql)
	if m == nil {
		return c.error("42601", "syntax error"), false
	}
	table, value := m[1], m[2]
	if len(params) > 0 {
		value = params[0]
	}
	c.mu.Lock()
	taken := strings.HasSuffix(table, "_once") && slices.Contains(c.rows[table], value)
	if !taken {
		c.rows[table] = append(c.rows[table], value)
		if c.status == 'T' {
			c.undo = append(c.undo, insert{table, value})
		}
	}
	c.mu.Unlock()
	switch {
	case taken && m[3] != "":
		return tag("INSERT 0 0")
	case taken:
		return c.error("23505", "duplicate key"), false
	}
	return tag("INSERT 0 1")
}
