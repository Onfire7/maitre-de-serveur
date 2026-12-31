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
// says when, and when each was first seen running, by name (unix ms); false
// when ctx ends or they have not within limit. A list that errs has not
// settled.
func WaitServices(ctx context.Context, list func(context.Context) ([]*maitrev1.ServiceStatus, error), every, limit time.Duration) (time.Time, map[string]int64, bool) {
	deadline := time.Now().Add(limit)
	t := time.NewTicker(every)
	defer t.Stop()
	each := map[string]int64{}
	for {
		l, err := list(ctx)
		now := time.Now()
		for _, s := range l {
			if name := s.GetSpec().GetName(); name != "" && s.GetState() == maitrev1.ServiceStatus_STATE_RUNNING && each[name] == 0 {
				each[name] = now.UnixMilli()
			}
		}
		if err == nil && Settled(l) {
			return now, each, true
		}
		if !time.Now().Before(deadline) {
			return time.Time{}, nil, false
		}
		select {
		case <-ctx.Done():
			return time.Time{}, nil, false
		case <-t.C:
		}
	}
}
