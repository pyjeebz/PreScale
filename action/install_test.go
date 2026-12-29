//go:build !windows

package action

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// releases serves a release as GitHub does, with a prescale that only knows its version.
func releases(t *testing.T) (url string, files map[string][]byte) {
	t.Helper()
	file := fmt.Sprintf("prescale_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	files = map[string][]byte{}
	for path, version := range map[string]string{"latest/download": "0.2.0", "download/v0.1.0": "0.1.0"} {
		archive := tarball(t, "#!/bin/sh\necho prescale "+version+"\n")
		files["/"+path+"/"+file] = archive
		files["/"+path+"/checksums.txt"] = fmt.Appendf(nil, "%064x  prescale_plan9_mips.tar.gz\n%x  %s\n", 1, sha256.Sum256(archive), file)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := files[r.URL.Path]; ok {
			_, _ = w.Write(body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s.URL, files
}

func tarball(t *testing.T, program string) []byte {
	t.Helper()
	b := &strings.Builder{}
	z := gzip.NewWriter(b)
	w := tar.NewWriter(z)
	for _, f := range []struct{ name, body string }{{"LICENSE", "MIT"}, {"prescale", program}} {
		if err := w.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return []byte(b.String())
}

func TestInstall(t *testing.T) {
	for _, tt := range []struct {
		name  string
		env   map[string]string
		spoil func(path string, body []byte) []byte
		want  string // the version, or empty if nothing may be installed
		log   string
	}{
		{name: "newest", want: "0.2.0", log: "isn't on your PATH"},
		{name: "a version", env: map[string]string{"PRESCALE_VERSION": "v0.1.0"}, want: "0.1.0"},
		{name: "a version without the v", env: map[string]string{"PRESCALE_VERSION": "0.1.0"}, want: "0.1.0"},
		{name: "a version that doesn't exist", env: map[string]string{"PRESCALE_VERSION": "v9.9.9"}, log: "Is there a release called v9.9.9?"},
		{name: "a changed download", log: "the checksum of", spoil: func(path string, b []byte) []byte {
			if strings.HasSuffix(path, ".gz") {
				return append(b, 'x')
			}
			return b
		}},
		{name: "not in the list of checksums", log: "can't be checked", spoil: func(path string, b []byte) []byte {
			if strings.HasSuffix(path, ".txt") {
				return b[:64]
			}
			return b
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			url, files := releases(t)
			if tt.spoil != nil {
				for path, body := range files {
					files[path] = tt.spoil(path, body)
				}
			}
			j := newJob(t)
			j.set("PRESCALE_RELEASES_URL", url)
			for k, v := range tt.env {
				j.set(k, v)
			}
			code, out := j.run("install.sh")
			if !strings.Contains(out, tt.log) {
				t.Errorf("want %q in:\n%s", tt.log, out)
			}
			got := version(t, j.path(".local/bin/prescale"))
			if got != tt.want || (code == 0) != (tt.want != "") {
				t.Errorf("exit %d with version %q installed, want %q:\n%s", code, got, tt.want, out)
			}
			if left, _ := filepath.Glob(j.path(".local/bin/.prescale*")); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

func version(t *testing.T, program string) string {
	t.Helper()
	if _, err := os.Stat(program); err != nil {
		return ""
	}
	_, out := finish(t, exec.Command(program, "version"))
	return strings.TrimPrefix(strings.TrimSpace(out), "prescale ")
}

func TestInstallReplacesAnOlderOne(t *testing.T) {
	url, _ := releases(t)
	j := newJob(t)
	j.set("PRESCALE_RELEASES_URL", url)
	j.set("PRESCALE_INSTALL_DIR", j.path("bin"))
	j.write("bin/prescale", "#!/bin/sh\necho prescale 0.0.1\n", 0o700)
	if code, out := j.run("install.sh"); code != 0 || strings.Contains(out, "note:") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	if got := version(t, j.path("bin/prescale")); got != "0.2.0" {
		t.Errorf("version %q", got)
	}
}

func TestInstallOnOtherSystems(t *testing.T) {
	for system, want := range map[string]string{
		"MINGW64_NT-10.0 x86_64": "install.ps1 | iex",
		"FreeBSD amd64":          "no build for FreeBSD",
		"Linux riscv64":          "no build for riscv64",
	} {
		j := newJob(t)
		name, machine, _ := strings.Cut(system, " ")
		j.write("bin/uname", fmt.Sprintf("#!/bin/sh\n[ \"$1\" = -m ] && echo %s || echo %s\n", machine, name), 0o700)
		if code, out := j.run("install.sh"); code == 0 || !strings.Contains(out, want) {
			t.Errorf("%s: exit %d, want %q in:\n%s", system, code, want, out)
		}
	}
}

// "curl | sh" runs whatever arrived, even if the connection dropped half way.
func TestInstallCutOffHalfWay(t *testing.T) {
	script, err := os.ReadFile("../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	url, _ := releases(t)
	j := newJob(t)
	j.set("PRESCALE_RELEASES_URL", url)
	whole := strings.TrimSpace(string(script))
	for cut := 0; cut < len(whole); cut += 97 {
		pipe(j, whole[:cut])
	}
	pipe(j, whole[:len(whole)-1])
	if _, err := os.Stat(j.path(".local")); err == nil {
		t.Fatal("part of the script installed something")
	}
	if pipe(j, whole); version(t, j.path(".local/bin/prescale")) != "0.2.0" {
		t.Error("the whole script didn't install it")
	}
}

func pipe(j *job, script string) {
	cmd := exec.Command("sh")
	cmd.Dir, cmd.Env, cmd.Stdin = j.dir, j.env, strings.NewReader(script)
	finish(j.t, cmd)
}

// The action installs the release it was pinned to, so that a check doesn't change by
// itself when a new one comes out.
func TestActionInstallsItsOwnVersion(t *testing.T) {
	for _, tt := range []struct{ ref, input, want string }{
		{"v0.1.0", "", "0.1.0"},
		{"main", "", "0.2.0"},
		{"3d3c42e5aac5ba805825da76410c181273ba90b1", "", "0.2.0"},
		{"", "", "0.2.0"},
		{"main", "v0.1.0", "0.1.0"},
	} {
		url, _ := releases(t)
		j := newJob(t)
		j.set("PRESCALE_RELEASES_URL", url)
		j.set("ACTION_REF", tt.ref)
		j.set("PRESCALE_VERSION", tt.input)
		code, out := j.run("action/install.sh")
		if got := version(t, j.path("temp/prescale/bin/prescale")); code != 0 || got != tt.want {
			t.Errorf("at %q with version %q: exit %d, installed %q, want %q\n%s", tt.ref, tt.input, code, got, tt.want, out)
		}
	}
}
