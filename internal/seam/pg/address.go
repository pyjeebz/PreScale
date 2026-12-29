package pgseam

import (
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Address is a Postgres server that the app's environment points to.
type Address struct {
	Network string // "tcp" or "unix"
	Addr    string
	TLS     bool // the app was told to insist on it

	settings []setting
}

// Host is the server's name or address, or empty for a Unix socket.
func (a *Address) Host() string {
	host, _, err := net.SplitHostPort(a.Addr)
	if a.Network != "tcp" || err != nil {
		return ""
	}
	return host
}

// Names are the environment variables that point to the server.
func (a *Address) Names() []string {
	var out []string
	for _, s := range a.settings {
		out = append(out, s.name)
	}
	return out
}

// setting is an environment variable that names the server, and how to point it
// somewhere else.
type setting struct {
	name    string
	rewrite func(port int) string
}

// Env returns the variables that send the app to 127.0.0.1:port instead. Users,
// passwords, databases and options stay as they are.
func (a *Address) Env(port int) []string {
	var out []string
	for _, s := range a.settings {
		out = append(out, s.name+"="+s.rewrite(port))
	}
	return out
}

// schemes are the ways to start a Postgres URL. SQLAlchemy adds a driver, as in
// "postgresql+asyncpg", and Java puts "jdbc:" in front.
var schemes = regexp.MustCompile(`^(?:jdbc:)?(?:postgres|postgresql|postgis)(?:\+[a-z0-9_]+)?://`)

// Find returns the Postgres servers named in an environment, in the order they appear.
func Find(env []string) []*Address {
	var found []*Address
	add := func(network, addr string, tls bool, s setting) {
		i := slices.IndexFunc(found, func(a *Address) bool { return a.Network == network && a.Addr == addr })
		if i < 0 {
			found = append(found, &Address{Network: network, Addr: addr})
			i = len(found) - 1
		}
		found[i].TLS = found[i].TLS || tls
		found[i].settings = append(found[i].settings, s)
	}
	seen := map[string]string{}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		seen[name] = value // the last one counts
	}
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		value, ok := seen[name]
		if !ok {
			continue
		}
		delete(seen, name)
		if name == "PGHOST" {
			seen["PGHOST"] = value // needed below
			continue
		}
		if u, ok := readURL(value); ok {
			add(u.network, u.addr, u.tls, setting{name, u.rewrite})
		} else if d, ok := readDSN(value); ok {
			add(d.network, d.addr, d.tls, setting{name, d.rewrite})
		}
	}
	if host := seen["PGHOST"]; host != "" {
		port := "5432"
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, "PGPORT="); ok && v != "" {
				port = v
			}
		}
		network, addr := locate(host, port)
		add(network, addr, false, setting{"PGHOST", func(int) string { return "127.0.0.1" }})
		add(network, addr, false, setting{"PGPORT", strconv.Itoa})
		add(network, addr, false, setting{"PGSSLMODE", func(int) string { return "disable" }})
	}
	return found
}

// locate turns a host and port into something to dial. A host that is a path is the
// folder of a Unix socket.
func locate(host, port string) (network, addr string) {
	if strings.HasPrefix(host, "/") {
		return "unix", filepath.Join(host, ".s.PGSQL."+port)
	}
	return "tcp", net.JoinHostPort(strings.Trim(host, "[]"), port)
}

type address struct {
	network, addr string
	tls           bool
	rewrite       func(port int) string
}

func insists(mode string) bool {
	return mode == "require" || mode == "verify-ca" || mode == "verify-full" || mode == "true"
}

// readURL reads the parts we need by hand, because real passwords often hold characters
// that a strict URL parser refuses.
func readURL(value string) (address, bool) {
	scheme := schemes.FindString(value)
	if scheme == "" {
		return address{}, false
	}
	rest := value[len(scheme):]
	end := strings.IndexAny(rest, "/?#")
	if at := strings.LastIndex(rest, "@"); at > end && end >= 0 && !strings.ContainsAny(rest[:end], "@") {
		end = at + 1 // a slash in the password
		if n := strings.IndexAny(rest[end:], "/?#"); n >= 0 {
			end += n
		} else {
			end = len(rest)
		}
	}
	if end < 0 {
		end = len(rest)
	}
	authority, tail := rest[:end], rest[end:]
	user := authority[:strings.LastIndex(authority, "@")+1]
	host, port := splitHost(authority[len(user):])
	path, query, _ := strings.Cut(tail, "?")
	tls := false
	var keep []string
	for _, kv := range strings.Split(query, "&") {
		name, v, _ := strings.Cut(kv, "=")
		switch strings.ToLower(name) {
		case "":
		case "sslmode", "ssl":
			tls = tls || insists(v)
			if name == "sslmode" {
				keep = append(keep, "sslmode=disable")
			}
		case "channel_binding", "sslrootcert", "sslcert", "sslkey", "sslnegotiation":
			// These only make sense with TLS.
		case "host":
			host = strings.ReplaceAll(strings.ReplaceAll(v, "%2F", "/"), "%2f", "/")
		case "port":
			port = v
		default:
			keep = append(keep, kv)
		}
	}
	if strings.Contains(host, ",") {
		return address{}, false // several servers, to try in turn
	}
	network, addr := locate(orLocalhost(host), port)
	return address{network, addr, tls, func(p int) string {
		out := scheme + user + "127.0.0.1:" + strconv.Itoa(p) + path
		if len(keep) > 0 {
			out += "?" + strings.Join(keep, "&")
		}
		return out
	}}, true
}

func orLocalhost(host string) string {
	if host == "" {
		return "localhost"
	}
	return host
}

func splitHost(s string) (host, port string) {
	if h, p, err := net.SplitHostPort(s); err == nil && !strings.Contains(s, ",") {
		if p == "" {
			p = "5432"
		}
		return h, p
	}
	return s, "5432"
}

// dsnPart matches one part of "host=localhost user=app password='a b'".
var dsnPart = regexp.MustCompile(`([a-z_]+)\s*=\s*('(?:[^'\\]|\\.)*'|[^\s']*)`)

func readDSN(value string) (address, bool) {
	parts := dsnPart.FindAllStringSubmatch(value, -1)
	names := map[string]string{}
	for _, p := range parts {
		names[p[1]] = strings.Trim(p[2], "'")
	}
	host, ok := names["host"]
	if _, database := names["dbname"]; !ok || !database || strings.Contains(host, ",") {
		return address{}, false
	}
	port := names["port"]
	if port == "" {
		port = "5432"
	}
	network, addr := locate(host, port)
	return address{network, addr, insists(names["sslmode"]), func(p int) string {
		out := []string{"host=127.0.0.1", "port=" + strconv.Itoa(p), "sslmode=disable"}
		for _, part := range parts {
			if !slices.Contains([]string{"host", "port", "hostaddr", "sslmode", "channel_binding", "sslrootcert", "sslcert", "sslkey", "sslnegotiation"}, part[1]) {
				out = append(out, part[1]+"="+part[2])
			}
		}
		return strings.Join(out, " ")
	}}, true
}
