// Package store keeps flows and runs as JSON files under .prescale/.
//
// Every save goes through the redactor, so no caller can write a raw secret by
// forgetting a step.
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pyjeebz/prescale/internal/redact"
)

const (
	// SchemaVersion is the version of the flow and run files.
	SchemaVersion = "1"
	// DefaultDir is the store's folder, relative to the project.
	DefaultDir = ".prescale"
)

// ErrNotFound means the flow or run was never saved here.
var ErrNotFound = errors.New("not found")

// Store reads and writes one .prescale folder.
type Store struct {
	dir string
	red *redact.Redactor
}

// Open returns a Store for dir. It creates folders only when something is saved.
func Open(dir string, r *redact.Redactor) *Store {
	if r == nil {
		r = redact.New()
	}
	return &Store{dir: dir, red: r}
}

// Flow names become file names, and agents can choose them, so nothing that could
// leave the folder is allowed.
var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// CheckName reports whether name can be used for a flow.
func CheckName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("flow name %q isn't valid; use up to 64 letters, digits, - and _", name)
	}
	return nil
}

func checkSeed(seed int64) error {
	if seed < 0 || seed > MaxSeed {
		return fmt.Errorf("seed %d is out of range; use 0 to %d", seed, int64(MaxSeed))
	}
	return nil
}

func (s *Store) flowPath(name string) string {
	return filepath.Join(s.dir, "flows", name+".json")
}

func (s *Store) runPath(seed int64) string {
	return filepath.Join(s.dir, strconv.FormatInt(seed, 10)+".json")
}

func (s *Store) replayPath(seed int64) string {
	return filepath.Join(s.dir, "runs", strconv.FormatInt(seed, 10)+".json")
}

// SaveFlow masks secrets in f and writes it. It returns the file's path and the
// saved, masked flow. f itself isn't changed.
func (s *Store) SaveFlow(f Flow) (string, Flow, error) {
	f.SchemaVersion = SchemaVersion
	if err := f.validate(); err != nil {
		return "", Flow{}, err
	}
	f = f.scrubbed(s.red)
	path := s.flowPath(f.Name)
	return path, f, writeJSON(path, f)
}

// LoadFlow reads a saved flow. It masks the addresses of its calls again. They are compared
// with those of the app, and an older version may have left something readable that is
// masked there now. The rest stays, because the app may need it.
func (s *Store) LoadFlow(name string) (Flow, error) {
	var f Flow
	if err := CheckName(name); err != nil {
		return f, err
	}
	if err := readJSON(s.flowPath(name), &f); err != nil {
		return f, wrap(err, "flow %q", name)
	}
	for _, calls := range [][]Call{f.Startup, f.Calls} {
		for i := range calls {
			calls[i].Request.URL, _ = s.red.URL(calls[i].Request.URL)
		}
	}
	return f, nil
}

// SaveRun masks secrets in r, writes it as <seed>.json and returns the path.
func (s *Store) SaveRun(r Run) (string, error) {
	r.SchemaVersion = SchemaVersion
	if err := r.validate(); err != nil {
		return "", err
	}
	path := s.runPath(r.Seed)
	return path, writeJSON(path, r.scrubbed(s.red))
}

// SaveReplay writes the result of replaying a seed to runs/, which isn't meant to be
// committed. The original failure stays as it was.
func (s *Store) SaveReplay(r Run) (string, error) {
	r.SchemaVersion = SchemaVersion
	if err := r.validate(); err != nil {
		return "", err
	}
	path := s.replayPath(r.Seed)
	return path, writeJSON(path, r.scrubbed(s.red))
}

// LoadRun reads the run saved for seed.
func (s *Store) LoadRun(seed int64) (Run, error) {
	var r Run
	if err := checkSeed(seed); err != nil {
		return r, err
	}
	err := readJSON(s.runPath(seed), &r)
	return r, wrap(err, "seed %d", seed)
}

// LoadReplay reads the newest replay of seed.
func (s *Store) LoadReplay(seed int64) (Run, error) {
	var r Run
	if err := checkSeed(seed); err != nil {
		return r, err
	}
	err := readJSON(s.replayPath(seed), &r)
	return r, wrap(err, "replay of seed %d", seed)
}

// Flows lists saved flow names in alphabetical order.
func (s *Store) Flows() ([]string, error) {
	return jsonFiles(filepath.Join(s.dir, "flows"), func(name string) bool { return CheckName(name) == nil })
}

// Seeds lists saved seeds, smallest first.
func (s *Store) Seeds() ([]int64, error) {
	names, err := jsonFiles(s.dir, func(string) bool { return true })
	var seeds []int64
	for _, n := range names {
		seed, perr := strconv.ParseInt(n, 10, 64)
		if perr == nil && checkSeed(seed) == nil && strconv.FormatInt(seed, 10) == n {
			seeds = append(seeds, seed)
		}
	}
	slices.Sort(seeds)
	return seeds, err
}

func jsonFiles(dir string, keep func(string) bool) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if ok && !e.IsDir() && keep(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

func wrap(err error, format string, args ...any) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf(format+": %w", append(args, err)...)
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var head struct {
		SchemaVersion string `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return fmt.Errorf("%s isn't valid JSON: %w", path, err)
	}
	if head.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%s has schema_version %q; this build reads %q", path, head.SchemaVersion, SchemaVersion)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// writeJSON writes to a temporary file and renames it, so a crash can't leave half
// a file behind. Files are private to the user: they hold recorded traffic.
func writeJSON(path string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(buf.Bytes())
	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}
