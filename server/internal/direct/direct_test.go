package direct

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
)

func TestValidHost(t *testing.T) {
	for _, ok := range []string{"photos.example.com", "a.bc", "x-y.example.co.uk"} {
		if !ValidHost(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "localhost", "Photos.Example.com", "photos.example.com.", "-a.example.com", "a..b", "a.b/c", "jellyfin.local"} {
		if ValidHost(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

// From home a browser goes to the public address, and only a router that
// loops it back in gets it to the web entry Node (decision 329).
func TestCheckHome(t *testing.T) {
	m := New(slog.Default())
	var asked string
	loops := true
	m.dial = func(_ context.Context, addr, host string) error {
		asked = addr + " " + host
		if !loops {
			return errors.New("connection refused")
		}
		return nil
	}
	if got := m.checkHome(context.Background(), "stash.example.com", "203.0.113.7"); got != "up" || asked != "203.0.113.7:443 stash.example.com" {
		t.Fatalf("%q after dialling %q", got, asked)
	}
	loops = false
	if got := m.checkHome(context.Background(), "stash.example.com", "203.0.113.7"); got != "not from home: the router does not send 203.0.113.7 back in" {
		t.Fatalf("no loopback: %q", got)
	}
	if got := m.checkHome(context.Background(), "stash.example.com", ""); got != "" {
		t.Fatalf("no public address yet: %q", got)
	}
}

// Decision 332: a Page answers at several host names. They are kept
// lower-case with no repeats, each is watched on its own, and a host a
// Page keeps through a change is not checked from the start again.
func TestSeveralHosts(t *testing.T) {
	if got := Clean(" Blog.Example.com ", []string{"www.blog.example.com", "blog.example.com", "", "WWW.blog.example.com", "blog.example.org"}); len(got) != 3 || got[0] != "blog.example.com" || got[1] != "www.blog.example.com" || got[2] != "blog.example.org" {
		t.Fatalf("clean: %q", got)
	}
	if got := Clean("", nil); got != nil {
		t.Fatalf("clean of nothing: %q", got)
	}
	pages := func(*maitrev1.ServiceSpec) []Page {
		return []Page{
			{Name: "ghost", Exposure: Exposure, PublicHosts: []string{"blog.example.com", "not a host", "blog.example.org"}, HostPort: 20001},
			{Name: "ghost-admin", Exposure: "remote", PublicHosts: []string{"admin.example.com"}, HostPort: 20002},
			{Name: "ghost-off", Exposure: Exposure, PublicHosts: []string{"off.example.com"}},
		}
	}
	hosts := HostsOf([]*maitrev1.ServiceSpec{{Name: "ghost"}}, pages)
	if len(hosts) != 1 || len(hosts["ghost"]) != 2 || hosts["ghost"][1] != "blog.example.org" {
		t.Fatalf("hosts: %v", hosts)
	}
	m := New(slog.Default())
	m.Reconcile(hosts)
	if all := m.All("ghost"); len(all) != 2 || all[0].Host != "blog.example.com" || all[0].State != "checking" || all[1].Host != "blog.example.org" {
		t.Fatalf("all: %+v", all)
	}
	// As a check would leave them.
	m.hosts["ghost"][0].state, m.hosts["ghost"][0].url, m.hosts["ghost"][0].home = "up", "https://blog.example.com", "up"
	m.hosts["ghost"][1].state = "waiting for DNS: no record for blog.example.org yet"
	if u, s := m.Status("ghost"); u != "https://blog.example.com" || s != "up" || m.HomeStatus("ghost") != "up" {
		t.Fatalf("the main host: %q %q", u, s)
	}
	// A third name comes first: the two already watched keep what is known.
	m.Reconcile(Hosts{"ghost": {"example.net", "blog.example.com", "blog.example.org"}})
	all := m.All("ghost")
	if len(all) != 3 || all[0] != (HostStatus{Host: "example.net", State: "checking"}) || all[1].State != "up" || all[1].URL != "https://blog.example.com" || all[2].State != "waiting for DNS: no record for blog.example.org yet" {
		t.Fatalf("after a change: %+v", all)
	}
	if u, s := m.Status("ghost"); u != "" || s != "checking" {
		t.Fatalf("the new main host: %q %q", u, s)
	}
	m.Reconcile(Hosts{})
	if m.All("ghost") != nil || m.HomeStatus("ghost") != "" {
		t.Fatal("still watched")
	}
}
