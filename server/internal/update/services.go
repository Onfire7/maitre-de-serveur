package update

import (
	"context"
	"time"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
)

// Issue #86: once the agent is back up after an update, it watches its own
// Services until each is running or failed, so the Console can show how
// long they usually take to start (Typical's services) rather than counting
// that time as overtime.

// ServicesCap is how long the agent waits for its Services after an update:
// past it, they never settled and the run records nothing.
const ServicesCap = 15 * time.Minute

// ServicesEvery is how often it looks.
const ServicesEvery = 2 * time.Second

// Settled says every Service in list is running or failed: none still
// starting, nor stopped waiting for systemd to start it at boot.
func Settled(list []*maitrev1.ServiceStatus) bool {
	for _, s := range list {
		switch s.GetState() {
		case maitrev1.ServiceStatus_STATE_RUNNING, maitrev1.ServiceStatus_STATE_FAILED:
		default:
			return false
		}
	}
	return true
}

// WaitServices asks list every `every` until its Services have Settled, and
// says when; false when ctx ends or they have not within limit. A list that
// errs has not settled.
func WaitServices(ctx context.Context, list func(context.Context) ([]*maitrev1.ServiceStatus, error), every, limit time.Duration) (time.Time, bool) {
	deadline := time.Now().Add(limit)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if l, err := list(ctx); err == nil && Settled(l) {
			return time.Now(), true
		}
		if !time.Now().Before(deadline) {
			return time.Time{}, false
		}
		select {
		case <-ctx.Done():
			return time.Time{}, false
		case <-t.C:
		}
	}
}
