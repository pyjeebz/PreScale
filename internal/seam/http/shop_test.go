package httpseam

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/scheduler"
	"github.com/pyjeebz/prescale/internal/store"
	"github.com/pyjeebz/prescale/internal/testport"
)

// These tests run the example app as a real, separate process and touch it only
// through its environment, as PreScale does with anyone's app.

func buildShop(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "shop.exe") // Windows needs the ending, and nobody else minds
	if out, err := exec.Command("go", "build", "-o", bin, "../../../examples/buggy-checkout-agent").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func freeAddr(t *testing.T) string {
	t.Helper()
	return testport.Addr(testport.Pick(t))
}

// startShop starts the app and returns a function that stops it.
func startShop(t *testing.T, bin string, p *Proxy, addr, services string) (stop func()) {
	t.Helper()
	env, err := p.Env(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-addr", addr, "-fake-addr", services)
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop = func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	t.Cleanup(stop)
	for range 200 {
		if resp, err := http.Get("http://" + addr + "/healthz"); err == nil {
			resp.Body.Close()
			return stop
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the shop didn't start")
	return nil
}

func recordShop(t *testing.T, bin, services, path, body string) store.Flow {
	t.Helper()
	ca, addr := newCA(t), freeAddr(t)
	rec := NewRecorder(&url.URL{Scheme: "http", Host: addr}, "/healthz", nil)
	rec.Ready()
	p := listen(t, ca, rec.Inbound(), rec.Outbound())
	stop := startShop(t, bin, p, addr, services)
	defer stop()
	if resp, reply := send(t, http.DefaultClient, "POST", p.URL()+path, body); resp.StatusCode != 200 {
		t.Fatalf("%s returned %d: %s", path, resp.StatusCode, reply)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := rec.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, flow, err := store.Open(t.TempDir(), nil).SaveFlow(store.Flow{Name: "shop", Trigger: got.Trigger, Calls: got.Calls})
	if err != nil {
		t.Fatal(err)
	}
	return flow
}

type rig struct {
	player *Player
	addr   string
	flow   store.Flow
}

func newRig(t *testing.T, bin, services string, flow store.Flow) rig {
	t.Helper()
	player, err := NewPlayer(flow, redact.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ca, addr := newCA(t), freeAddr(t)
	startShop(t, bin, listen(t, ca, nil, player), addr, services)
	return rig{player, addr, flow}
}

func (r rig) run(t *testing.T, n int, opts scheduler.Options) (rep scheduler.Report) {
	t.Helper()
	for range 6 { // the machine may be too busy, as the runner knows too
		if rep = r.runOnce(t, n, opts); rep.Disturbed == 0 && !rep.Starved {
			break
		}
	}
	return rep
}

func (r rig) runOnce(t *testing.T, n int, opts scheduler.Options) scheduler.Report {
	t.Helper()
	s := scheduler.New(opts)
	if err := r.player.Use(s, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	u, _ := url.Parse(r.flow.Trigger.Request.URL)
	rep, err := s.Run(ctx, "POST "+u.Path, n, func(ctx context.Context, _ int) string {
		req, err := http.NewRequestWithContext(ctx, "POST", "http://"+r.addr+u.Path, strings.NewReader(string(r.flow.Trigger.Request.Body)))
		if err != nil {
			return err.Error()
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err.Error()
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return strconv.Itoa(resp.StatusCode)
	})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// most returns the largest number of matching calls made by one request.
func most(rep scheduler.Report, operation string, statuses ...string) int {
	counts, top := map[string]int{}, 0
	for _, e := range rep.Events {
		for _, st := range statuses {
			if strings.HasPrefix(e.Operation, operation) && e.Direction == "outbound" && e.Status == st {
				counts[e.LogicalRequestID]++
				top = max(top, counts[e.LogicalRequestID])
			}
		}
	}
	return top
}

func TestRealAppCheckout(t *testing.T) {
	bin, services := buildShop(t), freeAddr(t)
	flow := recordShop(t, bin, services, "/checkout", `{"cart_id":"c1","email":"ada@example.com","sku":"mug-blue","amount_cents":1800}`)
	if len(flow.Calls) != 2 || !strings.HasPrefix(flow.Calls[0].Request.URL, "http://payments.localhost:") || !strings.HasPrefix(flow.Calls[1].Request.URL, "http://orders.localhost:") {
		t.Fatalf("recorded %+v", flow.Calls)
	}
	r := newRig(t, bin, services, flow)
	limits := scheduler.Options{Seed: 4819, Limits: config.Limits{MaxInFlight: 10, RetryAfterMS: 1000}}

	if rep := r.run(t, 1, limits); rep.Unmatched != 0 || most(rep, "POST /v1/", "ok") != 2 {
		t.Errorf("1 copy: %+v", rep)
	}
	if rep := r.run(t, 10, limits); rep.LimitTripped || rep.PeakInFlight != 10 {
		t.Errorf("10 copies: tripped=%v, peak=%d; want no trouble at the limit", rep.LimitTripped, rep.PeakInFlight)
	}
	storm := r.run(t, 11, limits)
	if got := most(storm, "POST /v1/charges", "429"); !storm.LimitTripped || got != 12 {
		t.Errorf("11 copies: one request made %d refused payment calls, want 12", got)
	}
	for i := range 20 {
		again := r.run(t, 11, limits)
		if again.Disturbed > 0 {
			t.Logf("rerun %d skipped: this machine was too slow for the shop's 250 ms timeout", i+1)
			continue
		}
		if !reflect.DeepEqual(again, storm) {
			for j, e := range again.Events[:min(len(again.Events), len(storm.Events))] {
				if e != storm.Events[j] && e.Direction == "outbound" {
					t.Fatalf("rerun %d (disturbed %d) first differs at\n%+v\nwant\n%+v", i+1, again.Disturbed, e, storm.Events[j])
				}
			}
			t.Fatalf("rerun %d (disturbed %d) has %d events, want %d", i+1, again.Disturbed, len(again.Events), len(storm.Events))
		}
	}

	late := scheduler.Options{Seed: 4819, Limits: limits.Limits, Faults: []config.Fault{{Type: "timeout", Match: "POST /v1/orders", Call: 1}}}
	rep := r.run(t, 1, late)
	if got := most(rep, "POST /v1/orders", "timeout", "ok"); got != 2 || most(rep, "POST /v1/orders", "timeout") != 1 {
		t.Errorf("a late answer led to %d orders, want 2: %+v", got, rep.Events)
	}
}

func TestRealAppAgent(t *testing.T) {
	bin, services := buildShop(t), freeAddr(t)
	flow := recordShop(t, bin, services, "/agent", `{"question":"Is the blue mug in stock?"}`)
	if len(flow.Calls) != 3 || flow.Calls[0].Seam != "llm" || flow.Calls[1].Seam != "http" || flow.Calls[2].Seam != "llm" {
		t.Fatalf("recorded %+v", flow.Calls)
	}
	raw, err := json.Marshal(flow)
	if err != nil || strings.Contains(string(raw), "fake-key") {
		t.Errorf("the API key was saved (%v)", err)
	}
	r := newRig(t, bin, services, flow)
	broken := scheduler.Options{Seed: 1, Faults: []config.Fault{{Type: "status_500", Match: "GET /v1/stock/"}}}
	rep := r.run(t, 1, broken)
	if got := most(rep, "POST /v1/messages", "ok"); got != 25 {
		t.Errorf("a failing tool led to %d model calls, want 25", got)
	}
	if again := r.run(t, 1, broken); !reflect.DeepEqual(again, rep) {
		t.Error("the same seed gave different events")
	}
	if fine := r.run(t, 5, scheduler.Options{Seed: 1}); fine.Unmatched != 0 || most(fine, "POST /v1/messages", "ok") != 2 {
		t.Errorf("5 healthy agents: unmatched=%d, most model calls=%d", fine.Unmatched, most(fine, "POST /v1/messages", "ok"))
	}
}
