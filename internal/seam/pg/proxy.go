// Package pgseam sits between an app and its Postgres database.
//
// Unlike calls to outside services, statements really run, in the user's own local test
// database. What the proxy controls is when. It holds each statement at a gate until the
// schedule lets it through, so statements reach the database in a repeatable order. It
// also learns what became of each one: rows changed, committed, or rolled back.
//
// Everything it doesn't need to understand passes through unchanged.
package pgseam

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/pyjeebz/prescale/internal/scheduler"
)

// Seam and Host are what calls to the database are known by.
const (
	Seam = "pg"
	Host = "postgres"
)

// Gate decides when a statement may go. It is a *scheduler.Scheduler in a replay.
type Gate interface {
	Do(ctx context.Context, c scheduler.Call) scheduler.Answer
	Release(host, conn string)
	// Opening is told when a connection starts to log in and when it is done.
	Opening(started bool)
}

// Run says what to do with statements. Without one, they all go straight through.
type Run struct {
	Gate Gate
	// Owner names the request whose IDs appear in any of the texts, or 0. It may be nil.
	Owner func(texts ...string) int
	// Sure reports whether the texts prove that it is that request. It may be nil.
	Sure func(owner int, texts ...string) bool
	// Restore changes a request's own IDs back to the recorded ones. It may be nil.
	Restore func(text string, request int) string
	// Recorded returns how long a statement took when it was recorded, and how often the
	// request ran it, by shape. It may be nil.
	Recorded func(shape string) (ms int64, times int)
	// Done is told about each statement that got past the gate, once the database has
	// answered. It may be nil.
	Done func(*Statement)
}

// Proxy listens for the app's connections, on one port for each database server.
type Proxy struct {
	servers   []*Address
	listeners []net.Listener

	mu    sync.Mutex
	run   *Run
	conns map[*conn]bool
	keys  map[string]*conn // by the secret that cancels a statement
	count int
	over  bool
	work  sync.WaitGroup
}

// Listen starts a proxy for some servers. It uses port for the first one if that is free.
func Listen(servers []*Address, port int) (*Proxy, error) {
	p := &Proxy{servers: servers, conns: map[*conn]bool{}, keys: map[string]*conn{}}
	for _, s := range servers {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			ln, err = net.Listen("tcp", "127.0.0.1:0")
		}
		if err != nil {
			return nil, errors.Join(err, p.Close())
		}
		port = 0
		p.listeners = append(p.listeners, ln)
		p.work.Go(func() { p.accept(ln, s) })
	}
	return p, nil
}

// Ports are the ports the proxy listens on.
func (p *Proxy) Ports() []int {
	var out []int
	for _, l := range p.listeners {
		out = append(out, l.Addr().(*net.TCPAddr).Port)
	}
	return out
}

// Env returns the settings that send the app's database connections to the proxy.
func (p *Proxy) Env() []string {
	var out []string
	for i, port := range p.Ports() {
		out = append(out, p.servers[i].Env(port)...)
	}
	return out
}

// Use changes what happens to statements from now on.
func (p *Proxy) Use(r *Run) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.run = r
}

func (p *Proxy) current() *Run {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.run
}

// Close stops the proxy and drops every connection.
func (p *Proxy) Close() error {
	p.mu.Lock()
	p.over = true
	var errs []error
	for _, l := range p.listeners {
		errs = append(errs, l.Close())
	}
	for c := range p.conns {
		c.close()
	}
	p.mu.Unlock()
	p.work.Wait()
	return errors.Join(errs...)
}

func (p *Proxy) accept(ln net.Listener, s *Address) {
	for {
		client, err := ln.Accept()
		if err != nil {
			return
		}
		c := &conn{p: p, client: client, status: 'I', failedBatch: -1, prepared: map[string]parsed{}, portals: map[string]*portal{}, opened: func() {}}
		p.mu.Lock()
		if p.over {
			p.mu.Unlock()
			client.Close()
			return
		}
		p.count++
		c.id = fmt.Sprintf("conn_%d", p.count)
		p.conns[c] = true
		p.work.Go(func() {
			defer p.forget(c)
			p.open(c, s)
		})
		p.mu.Unlock()
	}
}

func (p *Proxy) forget(c *conn) {
	c.close()
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.conns, c)
	if p.keys[c.key] == c {
		delete(p.keys, c.key)
	}
}

// What a connection can start with instead of a protocol version.
const (
	sslRequest    = 80877103
	gssRequest    = 80877104
	cancelRequest = 80877102
)

// open handles the start of a connection, up to the point where the app logs in.
func (p *Proxy) open(c *conn, s *Address) {
	in := bufio.NewReader(c.client)
	for {
		head, err := in.Peek(8)
		if err != nil {
			return
		}
		size, code := binary.BigEndian.Uint32(head), binary.BigEndian.Uint32(head[4:])
		if size < 8 || size > 10_000 {
			return // not Postgres, or TLS from the first byte, which we said no to
		}
		message := make([]byte, size)
		if _, err := io.ReadFull(in, message); err != nil {
			return
		}
		switch code {
		case sslRequest, gssRequest:
			// Both ends are on this machine, and we have to read what is said.
			if _, err := c.client.Write([]byte{'N'}); err != nil {
				return
			}
			continue
		case cancelRequest:
			p.cancel(s, message)
			return
		}
		if run := p.current(); run != nil && run.Gate != nil {
			run.Gate.Opening(true)
			c.opened = sync.OnceFunc(func() { run.Gate.Opening(false) })
			defer c.opened()
		}
		server, err := s.dial()
		if err != nil {
			_, _ = c.client.Write(errorMessage("FATAL", "08006", fmt.Sprintf("prescale can't reach the database at %s: %v", s.Addr, err)))
			return
		}
		if !c.attach(server) {
			server.Close()
			return
		}
		if _, err := server.Write(message); err != nil {
			return
		}
		c.serve(in)
		return
	}
}

func (a *Address) dial() (net.Conn, error) {
	conn, err := net.DialTimeout(a.Network, a.Addr, 10*time.Second)
	if err != nil || !a.TLS {
		return conn, err
	}
	ask := binary.BigEndian.AppendUint32([]byte{0, 0, 0, 8}, sslRequest)
	reply := []byte{0}
	if _, err := conn.Write(ask); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	if _, err := io.ReadFull(conn, reply); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	if reply[0] != 'S' {
		return conn, nil
	}
	// Only databases on this machine or a private network get here. Their certificates
	// are nearly always home-made.
	return tls.Client(conn, &tls.Config{InsecureSkipVerify: true}), nil //nolint:gosec // see above
}

// cancel passes on a request to stop a statement. One that is still at the gate never
// reached the database, so stop it here.
func (p *Proxy) cancel(s *Address, message []byte) {
	p.mu.Lock()
	c := p.keys[string(message[8:])]
	p.mu.Unlock()
	if c != nil && c.cancelWaiting() {
		return
	}
	server, err := s.dial()
	if err != nil {
		return
	}
	defer server.Close()
	if _, err := server.Write(message); err == nil {
		_, _ = io.Copy(io.Discard, server) // the server closes it once it is done
	}
}

func errorMessage(severity, code, text string) []byte {
	body := "S" + severity + "\x00V" + severity + "\x00C" + code + "\x00M" + text + "\x00\x00"
	return message('E', []byte(body))
}

func message(kind byte, body []byte) []byte {
	out := binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(body)+4)) //nolint:gosec // our own short messages
	return append(out, body...)
}
