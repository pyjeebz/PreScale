// Package action tests the Windows installer here, against a pretend GitHub.
package action

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const file = "prescale_windows_" + runtime.GOARCH + ".zip"

var programs = map[string][]byte{} // by version

func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "prescale-install")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		for _, v := range []string{"0.1.0", "0.2.0"} {
			exe := filepath.Join(dir, v+".exe")
			if out, err := exec.Command("go", "build", "-ldflags", "-X main.version="+v, "-o", exe, "../cmd/prescale").CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "building prescale: %v\n%s", err, out)
				return 1
			}
			if programs[v], err = os.ReadFile(exe); err != nil {
				panic(err)
			}
		}
		return m.Run()
	}())
}

// releases serves the installer, and releases as GitHub does.
func releases(t *testing.T) (url string, files map[string][]byte) {
	t.Helper()
	script, err := os.ReadFile("../install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	files = map[string][]byte{"/install.ps1": script}
	for path, version := range map[string]string{"latest/download": "0.2.0", "download/v0.1.0": "0.1.0"} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for name, body := range map[string][]byte{"LICENSE": []byte("MIT"), "prescale.exe": programs[version]} {
			w, err := z.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(body); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		files["/"+path+"/"+file] = b.Bytes()
		files["/"+path+"/checksums.txt"] = fmt.Appendf(nil, "%064x  prescale_linux_amd64.tar.gz\n%x  %s\n", 1, sha256.Sum256(b.Bytes()), file)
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

// user is somebody with a folder and a PATH of their own.
type user struct {
	t        *testing.T
	shell    string
	url, dir string
	key      string // in the registry, instead of the real one
	extra    []string
}

func newUser(t *testing.T, shell, url string) *user {
	u := &user{t: t, shell: shell, url: url, dir: filepath.Join(t.TempDir(), "with a space"), key: fmt.Sprintf(`Software\PreScaleTest%d-%s`, os.Getpid(), strings.NewReplacer("/", "-", " ", "-").Replace(t.Name()))}
	t.Cleanup(func() { u.run(`Remove-Item -Recurse -ErrorAction SilentlyContinue "HKCU:\$env:PRESCALE_TEST_KEY"`) })
	return u
}

func (u *user) run(command string) (code int, out string) {
	u.t.Helper()
	cmd := exec.Command(u.shell, "-NoProfile", "-NonInteractive", "-Command", command)
	cmd.Env = append(append(os.Environ(), "PRESCALE_RELEASES_URL="+u.url, "PRESCALE_INSTALL_DIR="+u.dir, "PRESCALE_TEST_KEY="+u.key, "PRESCALE_VERSION=", "PRESCALE_NO_PATH="), u.extra...)
	b, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		u.t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), string(b)
}

// install does what the README says, and then something else in the same window.
func (u *user) install() string {
	u.t.Helper()
	_, out := u.run(fmt.Sprintf(`try { irm %s/install.ps1 | iex } catch { "ERROR $_" }; "the window is still open"; if (Get-Command prescale -ErrorAction SilentlyContinue) { prescale version }`, u.url))
	if !strings.Contains(out, "the window is still open") {
		u.t.Errorf("the installer closed the window:\n%s", out)
	}
	return out
}

func (u *user) version() string {
	out, err := exec.Command(filepath.Join(u.dir, "prescale.exe"), "version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out)), "prescale ")
}

// path returns the saved PATH as it is written, and what kind of value it is.
func (u *user) path() string {
	_, out := u.run(`$k = Get-Item "HKCU:\$env:PRESCALE_TEST_KEY"; $k.GetValueKind('Path').ToString() + ' ' + $k.GetValue('Path', '', 'DoNotExpandEnvironmentNames')`)
	return strings.TrimSpace(out)
}

// eachShell runs a test in the PowerShell that comes with Windows, and in the new one.
func eachShell(t *testing.T, test func(t *testing.T, shell string)) {
	for _, shell := range []string{"powershell", "pwsh"} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skip("not on this machine")
			}
			test(t, shell)
		})
	}
}

func TestInstall(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		for _, tt := range []struct {
			name, version string
			spoil         func(path string, body []byte) []byte
			want          string // the version, or empty if nothing may be installed
			log           string
		}{
			{name: "newest", want: "0.2.0", log: "to your PATH"},
			{name: "a version", version: "v0.1.0", want: "0.1.0"},
			{name: "a version without the v", version: "0.1.0", want: "0.1.0"},
			{name: "a version that does not exist", version: "v9.9.9", log: "Is there a release called v9.9.9?"},
			{name: "a changed download", log: "the checksum of", spoil: func(path string, b []byte) []byte {
				if strings.HasSuffix(path, ".zip") {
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
				url, files := releases(t)
				if tt.spoil != nil {
					for path, body := range files {
						files[path] = tt.spoil(path, body)
					}
				}
				u := newUser(t, shell, url)
				u.extra = []string{"PRESCALE_VERSION=" + tt.version}
				out := u.install()
				if got := u.version(); got != tt.want || !strings.Contains(out, tt.log) {
					t.Errorf("installed %q, want %q, and %q in:\n%s", got, tt.want, tt.log, out)
				}
				if tt.want != "" && !strings.Contains(out, "prescale "+tt.want) {
					t.Errorf("it can't be used in the same window:\n%s", out)
				}
				if tt.want == "" {
					if left, _ := os.ReadDir(u.dir); len(left) > 0 || !strings.Contains(out, "ERROR prescale: ") {
						t.Errorf("left %v behind, and said:\n%s", left, out)
					}
				}
			})
		}
	})
}

func TestInstallKeepsThePath(t *testing.T) {
	eachShell(t, func(t *testing.T, shell string) {
		url, _ := releases(t)
		u := newUser(t, shell, url)
		const before = `%USERPROFILE%\bin;C:\Program Files\Thing;`
		u.run(`New-Item -Force "HKCU:\$env:PRESCALE_TEST_KEY" | Out-Null; New-ItemProperty "HKCU:\$env:PRESCALE_TEST_KEY" -Name Path -PropertyType ExpandString -Value '` + before + `' | Out-Null`)
		u.install()
		want := "ExpandString " + before + u.dir
		if got := u.path(); got != want {
			t.Errorf("PATH is\n%s\nwant\n%s", got, want)
		}
		if out := u.install(); strings.Contains(out, "to your PATH") || u.path() != want {
			t.Errorf("installing twice: %s\n%s", u.path(), out)
		}
	})
}

func TestInstallCanLeaveThePathAlone(t *testing.T) {
	url, _ := releases(t)
	u := newUser(t, "powershell", url)
	u.extra = []string{"PRESCALE_NO_PATH=1"}
	if out := u.install(); !strings.Contains(out, "isn't on your PATH") || u.version() != "0.2.0" {
		t.Errorf("got:\n%s", out)
	}
	if got := u.path(); strings.Contains(got, u.dir) {
		t.Errorf("PATH was changed: %s", got)
	}
}

// A coding agent keeps "prescale mcp" running for as long as it is open.
func TestInstallWhileTheOldOneRuns(t *testing.T) {
	url, _ := releases(t)
	u := newUser(t, "powershell", url)
	u.extra = []string{"PRESCALE_VERSION=0.1.0"}
	u.install()
	mcp := exec.Command(filepath.Join(u.dir, "prescale.exe"), "mcp")
	in, err := mcp.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := mcp.Start(); err != nil {
		t.Fatal(err)
	}
	u.extra = nil
	out := u.install()
	if got := u.version(); got != "0.2.0" {
		t.Errorf("version %q:\n%s", got, out)
	}
	in.Close()
	if err := mcp.Wait(); err != nil {
		t.Errorf("the old one was disturbed: %v", err)
	}
	u.install() // clears up what the old one left
	if left, _ := filepath.Glob(filepath.Join(u.dir, "*")); len(left) != 1 {
		t.Errorf("files: %v", left)
	}
}
