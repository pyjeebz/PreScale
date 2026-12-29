package runner

import (
	"errors"
	"strconv"
	"strings"

	"github.com/pyjeebz/prescale/internal/store"
)

// PickFlow finds the flow to run: the one asked for, the one in the settings, or the
// only one there is.
func PickFlow(st *store.Store, asked, configured string) (store.Flow, error) {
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

// PickSeed finds the failure saved for a seed.
func PickSeed(st *store.Store, seed int64) (store.Run, error) {
	run, err := st.LoadRun(seed)
	if errors.Is(err, store.ErrNotFound) {
		return run, usageErr(savedSeeds(st), "no saved run for seed %d in %s", seed, store.DefaultDir)
	}
	if err != nil {
		return run, usageErr("", "%v", err)
	}
	return run, nil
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
