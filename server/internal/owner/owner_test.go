package owner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fake(t *testing.T) (chowned map[string]int, acls map[string][]string) {
	t.Helper()
	chowned, acls = map[string]int{}, map[string][]string{}
	oc, oa := Chown, ACL
	Chown = func(p string, uid, gid int) error {
		if uid != gid {
			t.Fatalf("uid %d != gid %d", uid, gid)
		}
		chowned[p] = uid
		return nil
	}
	ACL = func(args ...string) error {
		acls[args[len(args)-1]] = args
		return nil
	}
	t.Cleanup(func() { Chown, ACL = oc, oa })
	return
}

func TestShareMakesAndWalks(t *testing.T) {
	chowned, acls := fake(t)
	root := t.TempDir()
	// A new folder two levels deep is made and owned at once.
	dir := filepath.Join(root, "Media", "Movies")
	os.MkdirAll(filepath.Join(root, "Media"), 0o755)
	if err := Share(context.Background(), dir, 61001, nil); err != nil {
		t.Fatal(err)
	}
	if chowned[dir] != 61001 || acls[dir] == nil {
		t.Fatalf("new folder not owned: %v %v", chowned, acls)
	}
	if fi, _ := os.Stat(dir); fi.Mode()&os.ModeSetgid == 0 || fi.Mode().Perm() != 0o775 {
		t.Fatalf("mode %v", fi.Mode())
	}
	// An existing tree is walked in the background, then marked.
	os.MkdirAll(filepath.Join(root, "Shows", "S1"), 0o755)
	os.WriteFile(filepath.Join(root, "Shows", "S1", "e1.mkv"), []byte("x"), 0o600)
	done := make(chan error, 1)
	if err := Share(context.Background(), filepath.Join(root, "Shows"), 61002, func(err error) { done <- err }); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("walk did not finish")
	}
	f := filepath.Join(root, "Shows", "S1", "e1.mkv")
	if chowned[f] != 61002 {
		t.Fatal("file in the tree not owned")
	}
	if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o660 {
		t.Fatalf("file mode %v", fi.Mode().Perm())
	}
	// Marked: a second Share does not walk again.
	delete(chowned, f)
	Share(context.Background(), filepath.Join(root, "Shows"), 61002, func(error) { t.Fatal("walked again") })
	time.Sleep(50 * time.Millisecond)
	if _, ok := chowned[f]; ok {
		t.Fatal("walked again")
	}
}

func TestAdmit(t *testing.T) {
	_, acls := fake(t)
	dir := t.TempDir()
	if err := Admit(dir, 0); err != nil || len(acls) != 0 {
		t.Fatalf("id 0 should do nothing: %v %v", err, acls)
	}
	if err := Admit(dir, 61001); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(acls[dir], " "); got != "-m u:61001:rwX,d:u:61001:rwX "+dir {
		t.Fatalf("acl = %q", got)
	}
}

// TreeProgress tells how many entries it has owned, so a job can report a
// long tree as it goes (decision 278).
func TestTreeProgress(t *testing.T) {
	chowned, _ := fake(t)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "a", ".maitre-tmp"), 0o755)
	os.WriteFile(filepath.Join(root, "a", "f1"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "a", "f2"), []byte("x"), 0o644)
	var seen []int
	if err := TreeProgress(root, 61003, func(n int) { seen = append(seen, n) }); err != nil {
		t.Fatal(err)
	}
	// root, a, f1, f2: the .maitre folder is skipped and not counted.
	if len(seen) != 4 || seen[3] != 4 || chowned[filepath.Join(root, "a", "f2")] != 61003 {
		t.Fatalf("seen %v chowned %v", seen, chowned)
	}
}

// A tree is owned to the end whatever one entry says (decision 333): the
// walk used to stop at the first refusal, leaving the rest as it was, and
// an unreadable folder is opened by giving it the owner before it is read.
func TestTreeProgressCarriesOn(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads anything")
	}
	chowned, _ := fake(t)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "shut"), 0o755)
	os.WriteFile(filepath.Join(root, "shut", "f"), []byte("x"), 0o000)
	os.WriteFile(filepath.Join(root, "last"), []byte("x"), 0o644)
	os.Chmod(filepath.Join(root, "shut"), 0o000)
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "shut"), 0o755) })
	oc := Chown
	Chown = func(p string, uid, gid int) error {
		if filepath.Base(p) == "f" {
			return errors.New("refused")
		}
		return oc(p, uid, gid)
	}
	err := TreeProgress(root, 61003, nil)
	if err == nil || err.Error() != "refused" {
		t.Fatalf("err %v", err)
	}
	if chowned[filepath.Join(root, "last")] != 61003 || chowned[filepath.Join(root, "shut")] != 61003 {
		t.Fatalf("stopped early: %v", chowned)
	}
	if fi, _ := os.Stat(filepath.Join(root, "shut")); fi.Mode().Perm() != 0o775 || fi.Mode()&os.ModeSetgid == 0 {
		t.Fatalf("shut mode %v", fi.Mode())
	}
}

// A link swapped in for an entry is not followed: the mode change is
// refused instead of landing where the link points.
func TestApplyRefusesASwappedLink(t *testing.T) {
	fake(t)
	root := t.TempDir()
	target := filepath.Join(root, "elsewhere")
	os.Mkdir(target, 0o700)
	// Lstat sees a folder; by the time it is held, a link is in its place.
	link := filepath.Join(root, "entry")
	os.Mkdir(link, 0o755)
	info, _ := os.Lstat(link)
	os.Remove(link)
	os.Symlink(target, link)
	if _, _, err := hold(link, info); err == nil {
		t.Fatal("held a link as a folder")
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o700 {
		t.Fatalf("the link's target changed: %v", fi.Mode())
	}
}
