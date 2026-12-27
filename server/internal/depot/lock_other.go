//go:build !unix

package depot

// lockLayout is a no-op where there is no flock. The Depot is served and
// published from Linux; Prune's age rule still keeps a fresh push's blobs.
func lockLayout(string) (func(), error) { return func() {}, nil }
