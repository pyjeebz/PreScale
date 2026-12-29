// Package pgtest has a small Postgres client and a pretend server, so that tests don't
// need a driver or a database. Both know only what the tests use.
package pgtest

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
)

// Client is one connection.
type Client struct {
	conn net.Conn
	in   *bufio.Reader
	key  []byte
	addr string
}

// Dial connects to a postgres:// URL. The server has to let users in without a password.
func Dial(address string) (*Client, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, in: bufio.NewReader(conn), addr: u.Host}
	start := "\x00\x03\x00\x00user\x00" + u.User.Username() + "\x00database\x00" + strings.Trim(u.Path, "/") + "\x00\x00"
	if _, err := conn.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(start)+4)), start...)); err != nil {
		return nil, err
	}
	if _, err := c.answers(); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return c, nil
}

// Close says goodbye.
func (c *Client) Close() error {
	_, _ = c.conn.Write(Message('X', nil))
	return c.conn.Close()
}

// Drop closes the connection without a word, as a crash would.
func (c *Client) Drop() { _ = c.conn.Close() }

// Query runs statements in one simple query. It returns the tag of each one that worked,
// joined by commas, and the code of an error.
func (c *Client) Query(sql string) (tags string, err error) {
	if _, err := c.conn.Write(Message('Q', []byte(sql+"\x00"))); err != nil {
		return "", err
	}
	return c.answers()
}

// Exec runs one statement with parameters, the way most drivers do.
func (c *Client) Exec(sql string, params ...string) (tag string, err error) {
	return c.Batch(Statement{sql, params})
}

// Statement is one statement of a Batch.
type Statement struct {
	SQL    string
	Params []string
}

// Batch sends several statements before reading any answer.
func (c *Client) Batch(all ...Statement) (tags string, err error) {
	var out []byte
	for _, s := range all {
		out = append(out, Message('P', []byte("\x00"+s.SQL+"\x00\x00\x00"))...)
		bind := []byte{0, 0, 0, 0}
		bind = binary.BigEndian.AppendUint16(bind, uint16(len(s.Params)))
		for _, p := range s.Params {
			bind = append(binary.BigEndian.AppendUint32(bind, uint32(len(p))), p...)
		}
		out = append(out, Message('B', append(bind, 0, 0))...)
		out = append(out, Message('E', []byte{0, 0, 0, 0, 0})...)
	}
	if _, err := c.conn.Write(append(out, Message('S', nil)...)); err != nil {
		return "", err
	}
	return c.answers()
}

// Cancel asks the server to stop what this connection is doing.
func (c *Client) Cancel() error {
	conn, err := net.Dial("tcp", c.addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	m := binary.BigEndian.AppendUint32(nil, uint32(len(c.key)+8))
	_, err = conn.Write(append(binary.BigEndian.AppendUint32(m, 80877102), c.key...))
	_, _ = io.Copy(io.Discard, conn)
	return err
}

// answers reads until the server is ready for more.
func (c *Client) answers() (string, error) {
	var tags []string
	var failed error
	for {
		kind, body, err := Read(c.in)
		if err != nil {
			return strings.Join(tags, ","), errors.Join(failed, err)
		}
		switch kind {
		case 'C':
			tags = append(tags, strings.TrimSuffix(string(body), "\x00"))
		case 'E':
			fields := map[byte]string{}
			for _, f := range strings.Split(string(body), "\x00") {
				if f != "" {
					fields[f[0]] = f[1:]
				}
			}
			failed = fmt.Errorf("%s %s", fields['C'], fields['M'])
			if fields['S'] == "FATAL" {
				return "", failed
			}
		case 'K':
			c.key = body
		case 'R':
			if binary.BigEndian.Uint32(body) != 0 {
				return "", errors.New("the server wants a password")
			}
		case 'Z':
			return strings.Join(tags, ","), failed
		}
	}
}

// Message puts a message together.
func Message(kind byte, body []byte) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(body)+4)), body...)
}

// Read reads one message.
func Read(r io.Reader) (kind byte, body []byte, err error) {
	head := make([]byte, 5)
	if _, err := io.ReadFull(r, head); err != nil {
		return 0, nil, err
	}
	body = make([]byte, binary.BigEndian.Uint32(head[1:])-4)
	_, err = io.ReadFull(r, body)
	return head[0], body, err
}
