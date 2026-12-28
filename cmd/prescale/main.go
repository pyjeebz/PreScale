// Command prescale finds what breaks when an app goes from one request to many.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// version is set at release time with -ldflags "-X main.version=...".
var version = "0.1.0-dev"

// Exit codes are a public contract. Scripts and coding agents act on them.
const (
	exitPass         = 0 // every invariant held
	exitFail         = 1 // an invariant broke; the seed is saved
	exitUsage        = 2 // bad flags, missing flow or bad prescale.yaml
	exitEnv          = 3 // the app crashed or its port can't be reached
	exitInconclusive = 4 // the fault never happened, so nothing was proved
)

const usage = `PreScale finds what breaks when an app goes from one request to many.

Usage:
  prescale record [--port N] [--flow name] -- <command>   record one working request
  prescale amplify [--at 100x] [--faults name] [--seed N] replay many copies and look for failures
  prescale replay --seed N                                replay one saved failure
  prescale mcp                                            serve the same tools to coding agents
  prescale init                                           write a starter prescale.yaml
  prescale version                                        print the version

Every command except mcp takes --json. Run "prescale <command> -h" for its flags.

Exit codes:
  0  pass           every rule held
  1  fail           a rule broke, and the seed is saved
  2  usage          bad flags, missing flow or bad prescale.yaml
  3  environment    the app crashed or can't be reached
  4  inconclusive   the fault never happened, so don't treat it as fixed
`

// cliError is an error with an exit code and, when there is one, a next step.
type cliError struct {
	code int
	msg  string
	hint string
}

func (e *cliError) Error() string { return e.msg }

func usageErr(hint, format string, args ...any) error {
	return &cliError{code: exitUsage, msg: fmt.Sprintf(format, args...), hint: hint}
}

// app carries what every command needs, so tests can run commands in-process.
type app struct {
	dir            string // project folder
	stdout, stderr io.Writer
	json           bool
}

func main() {
	a := &app{dir: ".", stdout: os.Stdout, stderr: os.Stderr}
	os.Exit(a.run(os.Args[1:]))
}

var commands = map[string]func(*app, []string) error{
	"record":  (*app).record,
	"amplify": (*app).amplify,
	"replay":  (*app).replay,
	"mcp":     (*app).mcp,
	"init":    (*app).init,
	"version": (*app).version,
}

func (a *app) run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		fmt.Fprint(a.stdout, usage)
		return exitPass
	case "--version", "-version":
		args = []string{"version"}
	}

	// Look for --json by hand, so that even a flag error is reported as JSON.
	ours, _, _ := splitCommand(args)
	a.json = slices.ContainsFunc(ours, func(s string) bool { return s == "--json" || s == "-json" })

	cmd, ok := commands[args[0]]
	if !ok {
		return a.report(usageErr(`run "prescale help" to see the commands`, "unknown command %q", args[0]))
	}
	return a.report(cmd(a, args[1:]))
}

// report prints err, if any, and returns the exit code for it.
func (a *app) report(err error) int {
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return exitPass
	}
	ce := &cliError{code: exitEnv, msg: err.Error()}
	errors.As(err, &ce)
	if a.json {
		a.printJSON(struct {
			SchemaVersion string `json:"schema_version"`
			Status        string `json:"status"`
			ExitCode      int    `json:"exit_code"`
			Error         string `json:"error"`
			Hint          string `json:"hint,omitempty"`
		}{"1", "error", ce.code, ce.msg, ce.hint})
		return ce.code
	}
	fmt.Fprintf(a.stderr, "prescale: %s\n", ce.msg)
	if ce.hint != "" {
		fmt.Fprintf(a.stderr, "  try: %s\n", ce.hint)
	}
	return ce.code
}

func (a *app) printJSON(v any) {
	enc := json.NewEncoder(a.stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	// The only failure left here is a closed stdout, and there is nowhere to say so.
	_ = enc.Encode(v)
}

// splitCommand separates PreScale's own arguments from the app's command, which
// starts after "--".
func splitCommand(args []string) (ours, command []string, found bool) {
	if i := slices.Index(args, "--"); i >= 0 {
		return args[:i], args[i+1:], true
	}
	return args, nil, false
}

// parse reads flags. Leftover words are an error, because a mistyped flag value
// would otherwise be ignored.
func (a *app) parse(fs *flag.FlagSet, args []string) error {
	fs.BoolVar(&a.json, "json", a.json, "print machine-readable JSON")
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(a.stdout, "Flags for prescale %s:\n", fs.Name())
		fs.SetOutput(a.stdout)
		fs.PrintDefaults()
		return err
	}
	help := fmt.Sprintf("prescale %s -h", fs.Name())
	if err != nil {
		return usageErr(help, "%s: %v", fs.Name(), err)
	}
	if fs.NArg() > 0 {
		return usageErr(help, "%s: unexpected argument %q", fs.Name(), strings.Join(fs.Args(), " "))
	}
	return nil
}
