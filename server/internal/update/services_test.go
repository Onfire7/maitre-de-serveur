package update

import (
	"context"
	"errors"
	"testing"
	"time"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
)

func services(states ...maitrev1.ServiceStatus_State) []*maitrev1.ServiceStatus {
	var out []*maitrev1.ServiceStatus
	for _, s := range states {
		out = append(out, &maitrev1.ServiceStatus{State: s})
	}
	return out
}

const (
	running  = maitrev1.ServiceStatus_STATE_RUNNING
	starting = maitrev1.ServiceStatus_STATE_STARTING
	stopped  = maitrev1.ServiceStatus_STATE_STOPPED
	sfailed  = maitrev1.ServiceStatus_STATE_FAILED
)

func TestSettled(t *testing.T) {
	for _, c := range []struct {
		name string
		list []*maitrev1.ServiceStatus
		want bool
	}{
		{"no Services", nil, true},
		{"all running", services(running, running), true},
		{"running or failed", services(running, sfailed), true},
		{"one still starting", services(running, starting), false},
		{"one not started yet", services(running, stopped), false},
	} {
		if got := Settled(c.list); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The wait says when the Services settled, retrying a list that erred.
func TestWaitServicesSettles(t *testing.T) {
	calls := 0
	answers := []func() ([]*maitrev1.ServiceStatus, error){
		func() ([]*maitrev1.ServiceStatus, error) { return nil, errors.New("systemd not up") },
		func() ([]*maitrev1.ServiceStatus, error) { return services(starting, stopped), nil },
		func() ([]*maitrev1.ServiceStatus, error) { return services(running, starting), nil },
		func() ([]*maitrev1.ServiceStatus, error) { return services(running, sfailed), nil },
	}
	before := time.Now()
	at, _, ok := WaitServices(context.Background(), func(context.Context) ([]*maitrev1.ServiceStatus, error) {
		a := answers[min(calls, len(answers)-1)]
		calls++
		return a()
	}, time.Millisecond, time.Minute)
	if !ok || calls != 4 || at.Before(before) {
		t.Fatalf("ok %v after %d calls at %v", ok, calls, at)
	}
}

// Services that never settle within the cap record nothing.
func TestWaitServicesGivesUp(t *testing.T) {
	_, _, ok := WaitServices(context.Background(), func(context.Context) ([]*maitrev1.ServiceStatus, error) {
		return services(starting), nil
	}, time.Millisecond, 20*time.Millisecond)
	if ok {
		t.Fatal("settled")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, ok := WaitServices(ctx, func(context.Context) ([]*maitrev1.ServiceStatus, error) { return services(starting), nil }, time.Hour, time.Hour); ok {
		t.Fatal("settled after the agent stopped")
	}
}

// ServicesUp lands on the run Back closed, once.
func TestServicesUp(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	n := &maitrev1.Node{}
	Begin(n, "x", "sha256:a", "boot-1", ByRollout, t0)
	End(n, maitrev1.UpdateRun_OUTCOME_STAGED, "sha256:a", "", t0.Add(time.Minute))
	Begin(n, "x", "sha256:a", "boot-1", ByRollout, t0.Add(time.Hour))
	Back(n, "boot-2", "sha256:b", time.Time{}, t0.Add(time.Hour+4*time.Minute))
	ended := n.GetUpdates()[1].GetEndedUnixMs()
	if ServicesUp(n, 42, t0, nil) {
		t.Fatal("recorded on a run it does not keep")
	}
	each := map[string]int64{"jellyfin": ended + 20_000}
	if !ServicesUp(n, ended, t0.Add(time.Hour+5*time.Minute), each) || n.GetUpdates()[1].GetServiceUpUnixMs()["jellyfin"] != ended+20_000 {
		t.Fatal("not recorded")
	}
	if got := n.GetUpdates()[1].GetServicesUpUnixMs() - ended; got != 60_000 || n.GetUpdates()[0].GetServicesUpUnixMs() != 0 {
		t.Fatalf("services up %d ms after; first run %v", got, n.GetUpdates()[0])
	}
	if ServicesUp(n, ended, t0.Add(2*time.Hour), nil) {
		t.Fatal("recorded twice")
	}
}

// The wait also says when each Service was first seen running, by name: a
// failed one never was.
func TestWaitServicesEach(t *testing.T) {
	st := func(name string, s maitrev1.ServiceStatus_State) *maitrev1.ServiceStatus {
		return &maitrev1.ServiceStatus{Spec: &maitrev1.ServiceSpec{Name: name}, State: s}
	}
	calls := 0
	var first time.Time
	at, each, ok := WaitServices(context.Background(), func(context.Context) ([]*maitrev1.ServiceStatus, error) {
		calls++
		if calls == 1 {
			first = time.Now()
			return []*maitrev1.ServiceStatus{st("quick", running), st("slow", starting), st("broken", starting)}, nil
		}
		time.Sleep(5 * time.Millisecond)
		return []*maitrev1.ServiceStatus{st("quick", running), st("slow", running), st("broken", sfailed)}, nil
	}, time.Millisecond, time.Minute)
	if !ok || len(each) != 2 || each["quick"] < first.UnixMilli() || each["quick"] >= each["slow"] || each["slow"] != at.UnixMilli() {
		t.Fatalf("ok %v, each %v, at %d", ok, each, at.UnixMilli())
	}
}
