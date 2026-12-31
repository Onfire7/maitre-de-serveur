package catalogsync_test

import (
	"testing"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
	"github.com/Onfire7/maitre-de-serveur/server/internal/catalogsync"
)

func TestTheFleetFollowsStableUnlessItChoseMain(t *testing.T) {
	for in, want := range map[string]string{"": "stable", "stable": "stable", "main": "main"} {
		if got := catalogsync.Branch(&maitrev1.CatalogSource{Branch: in}); got != want {
			t.Errorf("catalogsync.Branch(%q) = %q, want %q", in, got, want)
		}
	}
	if catalogsync.Branch(nil) != "stable" {
		t.Error("no record: stable")
	}
	for _, b := range []string{"", "stable", "main"} {
		if err := catalogsync.ValidateSource(&maitrev1.CatalogSource{Branch: b}); err != nil {
			t.Errorf("%q: %v", b, err)
		}
	}
	for _, b := range []string{"dev", "refs/heads/main", "--upload-pack=x"} {
		if catalogsync.ValidateSource(&maitrev1.CatalogSource{Branch: b}) == nil {
			t.Errorf("%q accepted", b)
		}
	}
}
