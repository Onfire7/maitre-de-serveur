package services_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
	"github.com/Onfire7/maitre-de-serveur/server/internal/catalog"
	"github.com/Onfire7/maitre-de-serveur/server/internal/services"
	"github.com/Onfire7/maitre-de-serveur/server/internal/store"
)

// Decision 287: a Service is installed with any of the four kinds of
// access, checked as a change of Access is: a direct one needs a usable
// host, kept lower-case and not already another Service's; a non-private
// one has the remote side reconciled at once.
func TestInstallWithAccess(t *testing.T) {
	ctx := context.Background()
	idx, err := catalog.LoadDir("../../../catalog/entries")
	if err != nil {
		t.Fatal(err)
	}
	st, _ := store.Open(filepath.Join(t.TempDir(), "fleet.db"), "node-a")
	defer st.Close()
	dir := t.TempDir()
	pools := filepath.Join(dir, "pools")
	os.MkdirAll(filepath.Join(pools, "general"), 0o755)
	m := services.New(services.Config{UnitsDir: filepath.Join(dir, "units"), SystemdDir: filepath.Join(dir, "systemd"), PoolsDir: pools, DefaultSpace: func(context.Context) string { return "general" }, HostPortBase: 20000}, st, &fakeRunner{state: "active"})
	reconciled := 0
	m.OnExposure = func() { reconciled++ }

	spec := catalog.SpecFor(idx.Find("uptime-kuma"), "", nil, "")
	spec.Exposure = "direct"
	spec.PublicHost = " Status.Example.COM "
	if _, err := m.Install(ctx, spec); err != nil {
		t.Fatal(err)
	}
	var got maitrev1.ServiceSpec
	st.Get(ctx, services.KindService, "uptime-kuma", &got)
	if got.GetExposure() != "direct" || got.GetPublicHost() != "status.example.com" {
		t.Fatalf("kept %q %q", got.GetExposure(), got.GetPublicHost())
	}
	if reconciled != 1 {
		t.Fatalf("reconciled %d times", reconciled)
	}

	for _, bad := range []struct{ exposure, host, want string }{
		{"direct", "", "full host name"},
		{"direct", "kuma.local", "full host name"},
		{"direct", "status.example.com", "already answers"},
		{"elsewhere", "", "must be private"},
	} {
		sp := catalog.SpecFor(idx.Find("memos"), "", nil, "")
		sp.Exposure, sp.PublicHost = bad.exposure, bad.host
		_, err := m.Install(ctx, sp)
		if err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	// A private install touches nothing remote; a public one by itself does.
	sp := catalog.SpecFor(idx.Find("memos"), "", nil, "")
	sp.Exposure, sp.PublicHost = "public", "ignored.example.com"
	if _, err := m.Install(ctx, sp); err != nil {
		t.Fatal(err)
	}
	st.Get(ctx, services.KindService, "memos", &got)
	if got.GetPublicHost() != "" || reconciled != 2 {
		t.Fatalf("public: host %q, reconciled %d", got.GetPublicHost(), reconciled)
	}
}

// Decision 332: a Service, or one of its Pages, answers at several host
// names. They are kept lower-case and without repeats, the main one apart;
// no two levels in the Fleet answer at the same name; and a change that
// names no further ones leaves the main one alone.
func TestSeveralPublicHosts(t *testing.T) {
	ctx := context.Background()
	m, _, _, _ := newManager(t)
	blog := single("blog", 2368)
	blog.Pages = append(blog.Pages, &maitrev1.ServicePage{Name: "admin", Port: 2369})
	blog.Exposure, blog.PublicHost, blog.MorePublicHosts = "direct", "Blog.Example.com", []string{" www.blog.example.com", "blog.example.com", "blog.example.org"}
	got, err := m.Install(ctx, blog)
	if err != nil {
		t.Fatal(err)
	}
	if sp := got.GetSpec(); sp.GetPublicHost() != "blog.example.com" || strings.Join(sp.GetMorePublicHosts(), " ") != "www.blog.example.com blog.example.org" {
		t.Fatalf("kept %q and %q", sp.GetPublicHost(), sp.GetMorePublicHosts())
	}
	// A Page of its own takes names of its own, and none the Service has.
	if _, err := m.SetPageExposure(ctx, "blog", "admin", "direct", "admin.example.com", "blog.example.org"); err == nil || !strings.Contains(err.Error(), "blog already answers at blog.example.org") {
		t.Fatalf("a Page at the Service's name: %v", err)
	}
	got, err = m.SetPageExposure(ctx, "blog", "admin", "direct", "admin.example.com", "admin.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if p := got.GetSpec().GetPages()[1]; p.GetPublicHost() != "admin.example.com" || strings.Join(p.GetMorePublicHosts(), " ") != "admin.example.org" {
		t.Fatalf("the Page kept %q and %q", p.GetPublicHost(), p.GetMorePublicHosts())
	}
	// The same names again are its own, not taken.
	if _, err := m.SetPageExposure(ctx, "blog", "admin", "direct", "admin.example.org", "admin.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetExposure(ctx, "blog", "direct", "blog.example.com", "admin.example.com"); err == nil || !strings.Contains(err.Error(), "blog's Page admin already answers at admin.example.com") {
		t.Fatalf("the Service at its Page's name: %v", err)
	}

	// Another Service takes none of them, main or further.
	if _, err := m.Install(ctx, single("wiki", 3000)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		host string
		more []string
		want string
	}{
		{"wiki.example.com", []string{"blog.example.org"}, "blog already answers at blog.example.org"},
		{"www.blog.example.com", nil, "blog already answers at www.blog.example.com"},
		{"wiki.example.com", []string{"admin.example.com"}, "blog already answers at admin.example.com"},
		{"wiki.example.com", []string{"wiki.local"}, "wiki.local is not a full host name"},
		{"", []string{"wiki.example.com"}, "needs a full host name"},
		{"wiki.example.com", []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com", "g.example.com", "h.example.com", "i.example.com", "j.example.com"}, "more than the 10"},
	} {
		if _, err := m.SetExposure(ctx, "wiki", "direct", bad.host, bad.more...); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if _, err := m.SetExposure(ctx, "wiki", "direct", "wiki.example.com", "docs.example.com"); err != nil {
		t.Fatal(err)
	}
	// A Console from before this names one host: that is all it has then.
	got, err = m.SetExposure(ctx, "wiki", "direct", "wiki.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if sp := got.GetSpec(); sp.GetPublicHost() != "wiki.example.com" || len(sp.GetMorePublicHosts()) != 0 {
		t.Fatalf("one host: %q and %q", sp.GetPublicHost(), sp.GetMorePublicHosts())
	}
	// A name let go is free again, and a level that is no longer public
	// keeps none.
	got, err = m.SetExposure(ctx, "blog", "private", "blog.example.com", "blog.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if sp := got.GetSpec(); sp.GetPublicHost() != "" || len(sp.GetMorePublicHosts()) != 0 {
		t.Fatalf("private kept %q and %q", sp.GetPublicHost(), sp.GetMorePublicHosts())
	}
	if _, err := m.SetExposure(ctx, "wiki", "direct", "wiki.example.com", "blog.example.org"); err != nil {
		t.Fatal(err)
	}
}
