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
	"github.com/pyjeebz/prescale/internal/store"
)

// notBuilt is returned by commands whose engine comes in a later step. It is never
// a pass, so nobody can mistake a stub for a clean result.
func notBuilt(command string) error {
	return usageErr("", "%s checks its input but can't run yet; the engine isn't built", command)
}

func (a *app) record(args []string) error {
	ours, command, found := splitCommand(args)
	fl := flag.NewFlagSet("record", flag.ContinueOnError)
	configPath := configFlag(fl)
	port := fl.Int("port", 0, "`port` the app listens on (default: from target.base_url)")
	flow := fl.String("flow", "", "`name` for the recording (default: from the request path)")
	if err := a.parse(fl, ours); err != nil {
		return err
	}
	if !found || len(command) == 0 {
		return usageErr("prescale record -- ./my-app", "record: no command to run")
	}
	cfg, _, err := a.open(*configPath)
	if err != nil {
		return err
	}
	if *port == 0 {
		if *port, err = basePort(cfg.Target.BaseURL); err != nil {
			return usageErr("prescale record --port 8080 -- ./my-app", "record: %v", err)
		}
	}
	if *port < 1 || *port > 65535 {
		return usageErr("prescale record --port 8080 -- ./my-app", "record: port %d isn't between 1 and 65535", *port)
	}
	if *flow != "" {
		if err := store.CheckName(*flow); err != nil {
			return usageErr("", "record: %v", err)
		}
	}
	return notBuilt("record")
}

func (a *app) amplify(args []string) error {
	fl := flag.NewFlagSet("amplify", flag.ContinueOnError)
	configPath := configFlag(fl)
	flow := fl.String("flow", "", "recorded flow `name` (default: the only one, or flow in prescale.yaml)")
	at := fl.String("at", "", "try up to this many `copies` at once, such as 100x")
	fl.String("faults", "", "fault `profile` (default: "+config.LoadThreshold+", which injects nothing)")
	var seed *int64
	fl.Func("seed", "`number` that fixes the schedule (default: random, and printed)", seedFlag(&seed))
	if err := a.parse(fl, args); err != nil {
		return err
	}
	if *at != "" {
		if _, err := parseMultiplier(*at); err != nil {
			return usageErr("prescale amplify --at 100x", "amplify: %v", err)
		}
	}
	cfg, st, err := a.open(*configPath)
	if err != nil {
		return err
	}
	if _, err := pickFlow(st, *flow, cfg.Flow); err != nil {
		return err
	}
	return notBuilt("amplify")
}

func (a *app) replay(args []string) error {
	fl := flag.NewFlagSet("replay", flag.ContinueOnError)
	configPath := configFlag(fl)
	var seed *int64
	fl.Func("seed", "`number` of the saved failure (required)", seedFlag(&seed))
	if err := a.parse(fl, args); err != nil {
		return err
	}
	if seed == nil {
		return usageErr("prescale replay --seed 4819", "replay: --seed is required")
	}
	_, st, err := a.open(*configPath)
	if err != nil {
		return err
	}
	run, err := st.LoadRun(*seed)
	if errors.Is(err, store.ErrNotFound) {
		return usageErr(savedSeeds(st), "replay: no saved run for seed %d in %s", *seed, store.DefaultDir)
	}
	if err != nil {
		return usageErr("", "replay: %v", err)
	}
	if _, err := pickFlow(st, run.FlowName, ""); err != nil {
		return err
	}
	return notBuilt("replay")
}

func (a *app) mcp(args []string) error {
	if err := a.parse(flag.NewFlagSet("mcp", flag.ContinueOnError), args); err != nil {
		return err
	}
	return notBuilt("mcp")
}

func (a *app) version(args []string) error {
	if err := a.parse(flag.NewFlagSet("version", flag.ContinueOnError), args); err != nil {
		return err
	}
	if a.json {
		a.printJSON(map[string]string{"schema_version": "1", "prescale_version": version})
		return nil
	}
	fmt.Fprintf(a.stdout, "prescale %s\n", version)
	return nil
}

func (a *app) init(args []string) error {
	if err := a.parse(flag.NewFlagSet("init", flag.ContinueOnError), args); err != nil {
		return err
	}
	path := filepath.Join(a.dir, config.DefaultPath)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return usageErr("", "init: %s already exists; it wasn't changed", config.DefaultPath)
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(config.Starter)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if a.json {
		a.printJSON(map[string]string{"schema_version": "1", "status": "pass", "created": config.DefaultPath})
		return nil
	}
	fmt.Fprintf(a.stdout, "wrote %s\nnext: prescale record -- ./my-app\n", config.DefaultPath)
	return nil
}

func configFlag(fl *flag.FlagSet) *string {
	return fl.String("config", "", "settings `file` (default: "+config.DefaultPath+", if there is one)")
}

// open loads the settings and the store that uses them.
func (a *app) open(configPath string) (config.Config, *store.Store, error) {
	path, optional := configPath, false
	if path == "" {
		path, optional = filepath.Join(a.dir, config.DefaultPath), true
	}
	cfg, err := config.Load(path, optional)
	if err != nil {
		return cfg, nil, usageErr("", "%v", err)
	}
	red := redact.New(slices.Concat(cfg.Redact.Headers, cfg.Redact.JSONFields)...)
	return cfg, store.Open(filepath.Join(a.dir, store.DefaultDir), red), nil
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
