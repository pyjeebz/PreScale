package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/runner"
	"github.com/pyjeebz/prescale/internal/store"
)

// exits maps a run's status to its exit code.
var exits = map[store.Status]int{
	store.StatusPass: exitPass, store.StatusFail: exitFail, store.StatusInconclusive: exitInconclusive,
}

func (a *app) record(args []string) (int, error) {
	ours, command, found := splitCommand(args)
	fl := flag.NewFlagSet("record", flag.ContinueOnError)
	configPath := configFlag(fl)
	port := fl.Int("port", 0, "`port` the app listens on (default: from target.base_url)")
	flow := fl.String("flow", "", "`name` for the recording (default: from the request path)")
	if err := a.parse(fl, ours); err != nil {
		return 0, err
	}
	if found && len(command) == 0 {
		return 0, usageErr("prescale record -- ./my-app", "record: no command to run")
	}
	r, err := a.runner(*configPath)
	if err != nil {
		return 0, err
	}
	if !found {
		if r.Config.Target.StartCmd == "" {
			return 0, usageErr("prescale record -- ./my-app", "record: no command to run")
		}
		command = []string{"sh", "-c", r.Config.Target.StartCmd}
	}
	if *port == 0 {
		if *port, err = basePort(r.Config.Target.BaseURL); err != nil {
			return 0, usageErr("prescale record --port 8080 -- ./my-app", "record: %v", err)
		}
	}
	if *port < 1 || *port > 65535 {
		return 0, usageErr("prescale record --port 8080 -- ./my-app", "record: port %d isn't between 1 and 65535", *port)
	}
	if *flow == "" {
		*flow = r.Config.Flow
	}
	if *flow != "" {
		if err := store.CheckName(*flow); err != nil {
			return 0, usageErr("", "record: %v", err)
		}
	}
	r.AppOutput = a.stderr
	got, err := r.Record(a.ctx, runner.RecordOptions{Name: *flow, Command: command, Port: *port})
	if err != nil {
		return 0, err
	}
	a.showRecording(got)
	return exitPass, nil
}

func (a *app) amplify(args []string) (int, error) {
	fl := flag.NewFlagSet("amplify", flag.ContinueOnError)
	configPath := configFlag(fl)
	flow := fl.String("flow", "", "recorded flow `name` (default: the only one, or flow in prescale.yaml)")
	at := fl.String("at", "", "try up to this many `copies` at once, such as 100x")
	faults := fl.String("faults", "", "fault `profile`: "+strings.Join(runner.Profiles(config.Config{}), ", ")+", or one from prescale.yaml (default: "+config.LoadThreshold+", which injects nothing)")
	var seed *int64
	fl.Func("seed", "`number` that fixes the schedule (default: random, and printed)", seedFlag(&seed))
	if err := a.parse(fl, args); err != nil {
		return 0, err
	}
	most := 0
	if *at != "" {
		var err error
		if most, err = parseMultiplier(*at); err != nil {
			return 0, usageErr("prescale amplify --at 100x", "amplify: %v", err)
		}
	}
	r, err := a.runner(*configPath)
	if err != nil {
		return 0, err
	}
	f, err := pickFlow(r.Store, *flow, r.Config.Flow)
	if err != nil {
		return 0, err
	}
	res, err := r.Amplify(a.ctx, runner.AmplifyOptions{Flow: f, Most: most, Faults: *faults, Seed: seed})
	if err != nil {
		return 0, err
	}
	a.showResult(res, false)
	return exits[res.Run.Status], nil
}

func (a *app) replay(args []string) (int, error) {
	fl := flag.NewFlagSet("replay", flag.ContinueOnError)
	configPath := configFlag(fl)
	var seed *int64
	fl.Func("seed", "`number` of the saved failure (required)", seedFlag(&seed))
	if err := a.parse(fl, args); err != nil {
		return 0, err
	}
	if seed == nil {
		return 0, usageErr("prescale replay --seed 4819", "replay: --seed is required")
	}
	r, err := a.runner(*configPath)
	if err != nil {
		return 0, err
	}
	run, err := r.Store.LoadRun(*seed)
	if errors.Is(err, store.ErrNotFound) {
		return 0, usageErr(savedSeeds(r.Store), "replay: no saved run for seed %d in %s", *seed, store.DefaultDir)
	}
	if err != nil {
		return 0, usageErr("", "replay: %v", err)
	}
	f, err := pickFlow(r.Store, run.FlowName, "")
	if err != nil {
		return 0, err
	}
	res, err := r.Replay(a.ctx, run, f)
	if err != nil {
		return 0, err
	}
	a.showResult(res, true)
	return exits[res.Run.Status], nil
}

func (a *app) mcp(args []string) (int, error) {
	if err := a.parse(flag.NewFlagSet("mcp", flag.ContinueOnError), args); err != nil {
		return 0, err
	}
	return 0, usageErr("use record, amplify and replay with --json", "mcp isn't built yet")
}

func (a *app) version(args []string) (int, error) {
	if err := a.parse(flag.NewFlagSet("version", flag.ContinueOnError), args); err != nil {
		return 0, err
	}
	if a.json {
		a.printJSON(map[string]string{"schema_version": "1", "prescale_version": version})
		return exitPass, nil
	}
	fmt.Fprintf(a.stdout, "prescale %s\n", version)
	return exitPass, nil
}

func (a *app) init(args []string) (int, error) {
	if err := a.parse(flag.NewFlagSet("init", flag.ContinueOnError), args); err != nil {
		return 0, err
	}
	path := filepath.Join(a.dir, config.DefaultPath)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return 0, usageErr("", "init: %s already exists; it wasn't changed", config.DefaultPath)
	}
	if err != nil {
		return 0, err
	}
	_, err = f.WriteString(config.Starter)
	if err := errors.Join(err, f.Close()); err != nil {
		return 0, err
	}
	if a.json {
		a.printJSON(map[string]string{"schema_version": "1", "status": "pass", "created": config.DefaultPath})
		return exitPass, nil
	}
	fmt.Fprintf(a.stdout, "wrote %s\nnext: prescale record -- ./my-app\n", config.DefaultPath)
	return exitPass, nil
}

func configFlag(fl *flag.FlagSet) *string {
	return fl.String("config", "", "settings `file` (default: "+config.DefaultPath+", if there is one)")
}

// runner loads the settings and returns a Runner for the project.
func (a *app) runner(configPath string) (*runner.Runner, error) {
	path, optional := configPath, false
	if path == "" {
		path, optional = filepath.Join(a.dir, config.DefaultPath), true
	}
	cfg, err := config.Load(path, optional)
	if err != nil {
		return nil, usageErr("", "%v", err)
	}
	red := redact.New(slices.Concat(cfg.Redact.Headers, cfg.Redact.JSONFields)...)
	return &runner.Runner{
		Dir: a.dir, Version: version, Config: cfg, Redactor: red,
		Store: store.Open(filepath.Join(a.dir, store.DefaultDir), red),
		// Progress goes to stderr, so that stdout holds only the result.
		Progress: func(format string, args ...any) { fmt.Fprintf(a.stderr, format+"\n", args...) },
	}, nil
}

// pickFlow finds the flow to run: the one asked for, the one in the settings, or
// the only one there is.
func pickFlow(st *store.Store, asked, configured string) (store.Flow, error) {
	names, err := st.Flows()
	if err != nil {
		return store.Flow{}, err
	}
	name := asked
	if name == "" {
		name = configured
	}
	if name == "" {
		switch len(names) {
		case 0:
			return store.Flow{}, usageErr("prescale record -- ./my-app", "no recorded flows yet")
		case 1:
			name = names[0]
		default:
			return store.Flow{}, usageErr("--flow "+names[0], "there are %d flows, so choose one: %s", len(names), strings.Join(names, ", "))
		}
	}
	f, err := st.LoadFlow(name)
	if errors.Is(err, store.ErrNotFound) {
		hint := "prescale record --flow " + name + " -- ./my-app"
		if len(names) > 0 {
			hint = "one of these flows: " + strings.Join(names, ", ")
		}
		return f, usageErr(hint, "no recorded flow named %q", name)
	}
	if err != nil {
		return f, usageErr("", "%v", err)
	}
	return f, nil
}

func savedSeeds(st *store.Store) string {
	seeds, err := st.Seeds()
	if err != nil || len(seeds) == 0 {
		return "prescale amplify"
	}
	list := make([]string, len(seeds))
	for i, s := range seeds {
		list[i] = strconv.FormatInt(s, 10)
	}
	return "one of these saved seeds: " + strings.Join(list, ", ")
}

func seedFlag(dst **int64) func(string) error {
	return func(s string) error {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 || n > store.MaxSeed {
			return fmt.Errorf("use a whole number from 0 to %d", int64(store.MaxSeed))
		}
		*dst = &n
		return nil
	}
}

// parseMultiplier reads "100x" or "100".
func parseMultiplier(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSuffix(strings.ToLower(s), "x"))
	if err != nil || n < 1 || n > config.MaxMultiplier {
		return 0, fmt.Errorf("--at %q isn't between 1x and %dx", s, config.MaxMultiplier)
	}
	return n, nil
}

func basePort(base string) (int, error) {
	u, err := url.Parse(base)
	if err != nil {
		return 0, err
	}
	p := u.Port()
	if p == "" {
		return net.LookupPort("tcp", u.Scheme)
	}
	return strconv.Atoi(p)
}
