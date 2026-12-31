package catalogsync

import (
	"fmt"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
)

// The Maître Catalog (issue #87): the project's own Catalog, which every
// Console reads from git, from the branch the Fleet chose.
const (
	// MaitreURL is where the Maître Catalog is cloned from.
	MaitreURL = "https://github.com/Onfire7/maitre-catalog"
	// SourceKind and SourceID name the Fleet's record of which branch it
	// follows (maitrev1.CatalogSource), signed by a Trusted Device.
	SourceKind = "catalog_source"
	SourceID   = "fleet"
	// Stable moves only by a fast-forward from Main, by hand.
	Stable = "stable"
	Main   = "main"
)

// Branch is the branch a Fleet's record says to follow: stable unless it
// chose main.
func Branch(s *maitrev1.CatalogSource) string {
	if s.GetBranch() == Main {
		return Main
	}
	return Stable
}

// ValidateSource refuses a record naming any branch but stable or main;
// other sources are User Catalogs.
func ValidateSource(s *maitrev1.CatalogSource) error {
	switch s.GetBranch() {
	case "", Stable, Main:
		return nil
	}
	return fmt.Errorf("the Maître Catalog's branch is stable or main, not %q", s.GetBranch())
}
