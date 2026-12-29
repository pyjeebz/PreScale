package httpseam

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// nodeApp makes calls in the ways that skip Node's own proxy support. The names don't
// exist, so a call that isn't caught fails.
const nodeApp = `
const http = require('http'), https = require('https'), net = require('net');
const call = (lib, url, options) => new Promise((done) => lib.get(url, options, (r) => {
  let s = ''; r.on('data', (d) => s += d).on('end', () => done(s));
}).on('error', (e) => done('error: ' + e.message)));
(async () => {
  const keep = new http.Agent({ keepAlive: true }), secure = new https.Agent({ keepAlive: true });
  console.log('own agent', await call(http, 'http://one.test/a', { agent: keep }));
  console.log('used again', await call(http, 'http://one.test:8000/b', { agent: keep }));
  console.log('no agent', await call(http, 'http://two.test/c', { agent: false }));
  console.log('secure', await call(https, 'https://three.test/d', { agent: secure }));
  console.log('secure port', await call(https, 'https://three.test:8443/e', { agent: secure }));
  console.log('secure address', await call(https, 'https://192.0.2.7/f', { agent: secure }));
  console.log('fetch', await fetch('https://four.test/g').then((r) => r.text(), (e) => 'error: ' + e.cause));
  console.log('fetch plain', await fetch('http://five.test/h').then((r) => r.text(), (e) => 'error: ' + e.cause));
  const db = net.connect({ host: '127.0.0.1', port: +process.env.DB_PORT });
  db.on('data', (d) => { console.log('database', String(d)); db.end(); keep.destroy(); secure.destroy(); });
})();
`

func TestNodeClientsAreCaught(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs Node")
	}
	db, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	go func() {
		for {
			conn, err := db.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, "hello from the database")
			conn.Close()
		}
	}()
	_, dbPort, _ := net.SplitHostPort(db.Addr().String())

	want := strings.Join([]string{
		"own agent http://one.test/a", "used again http://one.test:8000/b", "no agent http://two.test/c",
		"secure https://three.test/d", "secure port https://three.test:8443/e", "secure address https://192.0.2.7/f",
		"fetch https://four.test/g", "fetch plain http://five.test/h", "database hello from the database", "",
	}, "\n")
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.URL.String()) })

	t.Setenv("NODE_OPTIONS", "--no-warnings --max-old-space-size=200") // the app's own must survive
	for _, own := range []string{"1", "0"} {
		dir := filepath.Join(t.TempDir(), "with a space")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		env, err := listen(t, newCA(t), nil, echo).Env(dir)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(node, "-e", "if (!process.env.NODE_OPTIONS.endsWith('=200')) throw 'lost'; "+nodeApp)
		cmd.Env = append(append(os.Environ(), env...), "NODE_USE_ENV_PROXY="+own, "DB_PORT="+dbPort)
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != want {
			t.Errorf("with NODE_USE_ENV_PROXY=%s: %v\n%s\nwant:\n%s", own, err, out, want)
		}
	}
}
