//go:build !windows

package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// "prescale amplify | head" closes our output, and closing a terminal hangs up on us. Both
// end a program on the spot, unless it says otherwise, and the app would be left running.
// Windows ends the app by itself; see process_windows.go.
func TestAppStopsWithUs(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	bin := filepath.Join(t.TempDir(), "prescale")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for name, end := range map[string]func(cmd *exec.Cmd, out io.Closer){
		"closed output":   func(_ *exec.Cmd, out io.Closer) { out.Close() },
		"closed terminal": func(cmd *exec.Cmd, _ io.Closer) { _ = cmd.Process.Signal(syscall.SIGHUP) },
	} {
		// An app that keeps printing, and that is running for as long as record waits.
		chatty := fmt.Sprintf("./shop.exe -addr %s -fake-addr %s & while sleep 0.05; do echo busy; done", p.app, p.services)
		cmd := exec.Command(bin, "record", "--", "sh", "-c", chatty)
		cmd.Dir = p.dir
		progress, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(progress)
		for lines.Scan() && !strings.Contains(lines.Text(), "now send") {
			continue
		}
		end(cmd, progress)
		_ = cmd.Wait() // it ends either way
		time.Sleep(50 * time.Millisecond)
		if conn, err := net.Dial("tcp", p.app); err == nil {
			conn.Close()
			_ = exec.Command("pkill", "-f", p.app).Run()
			t.Errorf("%s: the app is still running", name)
		}
	}
}

// An app may close a connection to us before it has read all of an answer. That raises the
// same signal as a closed output, and must not end anything.
func TestClosedConnectionIsNoReasonToStop(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	bin := filepath.Join(t.TempDir(), "prescale")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "record", "--", "./shop.exe", "-addr", p.app, "-fake-addr", p.services)
	cmd.Dir = p.dir
	progress, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(progress)
	for lines.Scan() && !strings.Contains(lines.Text(), "now send") {
		continue
	}
	_ = cmd.Process.Signal(syscall.SIGPIPE)
	time.Sleep(300 * time.Millisecond)
	if conn, err := net.Dial("tcp", p.app); err != nil {
		t.Error("it stopped the app")
	} else {
		conn.Close()
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	go func() { _, _ = io.Copy(io.Discard, progress) }()
	_ = cmd.Wait()
}
