//go:build !windows

package runner

import (
	"context"
	"os/exec"
	"syscall"
)

// Shell returns the command that runs a line from the settings.
func Shell(line string) []string { return []string{"sh", "-c", line} }

// setVariable is what to type to set an environment variable.
func setVariable(name string) string { return "export " + name + "=..." }

func newCommand(ctx context.Context, args []string) *exec.Cmd {
	return exec.CommandContext(ctx, args[0], args[1:]...)
}

// errRefused is what connecting to a port gives when nothing takes the connection.
const errRefused = syscall.ECONNREFUSED

// group is an app and everything it started, so that stopping "npm run dev" also stops
// the server behind it.
type group struct{ id int }

// startGroup starts cmd in a group of its own.
func startGroup(cmd *exec.Cmd) (*group, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &group{cmd.Process.Pid}, nil
}

// ask lets the group end by itself. It returns false if the system has no way to ask.
func (g *group) ask() bool {
	_ = syscall.Kill(-g.id, syscall.SIGTERM) // it may have gone already
	return true
}

// kill ends whatever is left of the group.
func (g *group) kill() { _ = syscall.Kill(-g.id, syscall.SIGKILL) }
