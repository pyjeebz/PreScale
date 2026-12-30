// Package httpseam sits between an app and the HTTP services it calls. While
// recording it passes traffic through and keeps a copy. While replaying it answers
// from the copy, so nothing leaves the machine.
package httpseam

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pyjeebz/prescale/internal/store"
)

// maxBody is the largest request or response the seam will hold.
const maxBody = 10 << 20

// Proxy is one local listener that serves both sides of the app. A request for a
// path ("POST /checkout") is meant for the app. A request for a full address
// ("POST http://api.test/v1/charges") comes from the app, because its HTTP client was
// told to use this proxy.
type Proxy struct {
	inbound  http.Handler
	outbound http.Handler
	ca       *CA
	ln       net.Listener
	direct   net.Listener
	srv      *http.Server
	ctx      context.Context // ends with the proxy, for tunnels, which srv doesn't track
	stop     context.CancelFunc
}

// Listen starts a proxy on addr, which should be a loopback address. A nil inbound
// refuses requests for the app.
func Listen(addr string, ca *CA, inbound, outbound http.Handler) (*Proxy, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	direct, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, errors.Join(err, ln.Close())
	}
	ctx, stop := context.WithCancel(context.Background())
	p := &Proxy{inbound: inbound, outbound: outbound, ca: ca, ln: ln, direct: direct, ctx: ctx, stop: stop}
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}
	go p.srv.Serve(ln) //nolint:errcheck // always returns ErrServerClosed after Close
	go p.serveDirect()
	return p, nil
}

// URL is the proxy's address, such as "http://127.0.0.1:19090".
func (p *Proxy) URL() string { return "http://" + p.ln.Addr().String() }

// Ports are the ports the proxy listens on.
func (p *Proxy) Ports() []int {
	return []int{p.ln.Addr().(*net.TCPAddr).Port, p.direct.Addr().(*net.TCPAddr).Port}
}

// Close stops the proxy at once.
func (p *Proxy) Close() error {
	p.stop()
	return errors.Join(p.direct.Close(), p.srv.Close())
}

// serveDirect takes connections from clients that believe they reached the service
// itself. See node.cjs.
func (p *Proxy) serveDirect() {
	for {
		conn, err := p.direct.Accept()
		if err != nil {
			return
		}
		go p.unwrap(conn, bufio.NewReader(conn), "")
	}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodConnect:
		p.tunnel(w, r)
	case r.URL.IsAbs():
		p.outbound.ServeHTTP(w, r)
	case p.inbound != nil:
		p.inbound.ServeHTTP(w, r)
	default:
		http.Error(w, "prescale: this port only takes calls made by the app", http.StatusNotFound)
	}
}

// tunnel handles CONNECT, which clients use for HTTPS, and some for plain HTTP too.
// It ends the encryption here with a certificate from our own CA, so the calls inside
// can be seen.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "prescale: can't open a tunnel", http.StatusInternalServerError)
		return
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	// Don't use r.Context() from here on, or read through buf for longer than needed. The
	// server that handles the calls inside interrupts its reads between two calls. The
	// outer server would take that for the client leaving, and cancel r.Context().
	early, err := buf.Peek(buf.Reader.Buffered())
	if err != nil {
		conn.Close()
		return
	}
	in := bufio.NewReader(io.MultiReader(bytes.NewReader(early), conn))
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		conn.Close()
		return
	}
	p.unwrap(conn, in, target)
}

// unwrap serves the calls on a connection meant for target ("host:port"). Without a
// target, each call's Host header says where it was going.
func (p *Proxy) unwrap(conn net.Conn, in *bufio.Reader, target string) {
	defer conn.Close()
	closeOnStop := context.AfterFunc(p.ctx, func() { conn.Close() }) //nolint:errcheck // closing anyway
	defer closeOnStop()
	first, err := in.Peek(1)
	if err != nil {
		return
	}
	inner := net.Conn(&bufferedConn{conn, in})
	scheme := "http"
	if first[0] == 22 { // a TLS handshake
		scheme = "https"
		inner = tls.Server(inner, p.ca.config(cmp.Or(target, "127.0.0.1")))
	}
	usual := map[string]string{"http": ":80", "https": ":443"}[scheme]

	l := newOneConn(inner)
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          quiet,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.URL.Scheme, r.URL.Host = scheme, strings.TrimSuffix(cmp.Or(target, r.Host), usual)
			p.outbound.ServeHTTP(w, r)
		}),
	}
	_ = srv.Serve(l) // ends when the connection does
}

// bufferedConn reads what was already buffered before reading the connection.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// oneConn is a listener that hands out one connection and closes along with it.
type oneConn struct {
	conn net.Conn
	give chan net.Conn
	done chan struct{}
	once sync.Once
}

func newOneConn(c net.Conn) *oneConn {
	l := &oneConn{give: make(chan net.Conn, 1), done: make(chan struct{})}
	l.conn = &notifyConn{c, l}
	l.give <- l.conn
	return l
}

func (l *oneConn) Accept() (net.Conn, error) {
	select {
	case c := <-l.give:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *oneConn) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *oneConn) Addr() net.Addr { return l.conn.LocalAddr() }

type notifyConn struct {
	net.Conn
	l *oneConn
}

func (c *notifyConn) Close() error { return errors.Join(c.l.Close(), c.Conn.Close()) }

var errTooBig = errors.New("body is larger than 10 MB")

func readBody(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(r, maxBody+1))
	if err == nil && len(b) > maxBody {
		err = errTooBig
	}
	return b, err
}

// unpacked returns a body as it was before it was compressed, so that it can be read and
// searched for secrets. ok is false, and there is no body, if it can't be unpacked.
func unpacked(h http.Header, body []byte) (plain []byte, ok bool) {
	how := store.Compression(h)
	if how == "" || len(body) == 0 {
		return body, true
	}
	if how != "gzip" && how != "x-gzip" {
		return nil, false
	}
	z, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, false
	}
	if plain, err = readBody(z); err != nil {
		return nil, false
	}
	return plain, true
}

// hopHeaders belong to one connection, not to the message.
var hopHeaders = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

func cleanHeader(h http.Header, also ...string) http.Header {
	h = h.Clone()
	for _, name := range append(also, hopHeaders...) {
		h.Del(name)
	}
	if len(h) == 0 {
		return nil
	}
	return h
}
