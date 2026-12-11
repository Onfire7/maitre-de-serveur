package files

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
	"github.com/Onfire7/maitre-de-serveur/server/internal/owner"
	"github.com/Onfire7/maitre-de-serveur/server/internal/storage"
)

// owned gives the Spaces owners and stands in for chown and setfacl, which
// need root; the modes Apply sets are real. The test process stands for
// the Space's owner: what it cannot read, the owner could not either.
func owned(t *testing.T, m *Manager, ctx context.Context) (chowned map[string]int) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root reads anything")
	}
	m.st.Put(ctx, storage.KindSpace, "general", &maitrev1.Space{SpaceId: "general", Name: "General", Placement: "local_first", DefaultForNew: true, OwnerId: 61002}, true)
	m.st.Put(ctx, storage.KindSpace, "media", &maitrev1.Space{SpaceId: "media", Name: "Media", Placement: "most_free", OwnerId: 61001}, true)
	chowned = map[string]int{}
	oc, oa := owner.Chown, owner.ACL
	owner.Chown = func(p string, uid, _ int) error { chowned[p] = uid; return nil }
	owner.ACL = func(...string) error { return nil }
	t.Cleanup(func() { owner.Chown, owner.ACL = oc, oa })
	return chowned
}

// Decision 334: "open /var/mnt/pools/data/photos: permission denied" on a
// Delete of a folder a container had made in a shared Space. The job acts
// as the Space's owner and is refused; the Node then gives the folder the
// owner and deletes it.
func TestDeleteGivesTheOwnerAndTriesAgain(t *testing.T) {
	m, ctx, dir := setup(t)
	chowned := owned(t, m, ctx)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go m.Run(runCtx)
	photos := filepath.Join(dir, "pools/media/photos")
	os.MkdirAll(filepath.Join(photos, "2024"), 0o755)
	os.WriteFile(filepath.Join(photos, "2024/a.jpg"), make([]byte, 10), 0o644)
	os.Chmod(photos, 0o000)
	t.Cleanup(func() { os.Chmod(photos, 0o755) })
	j, err := m.Delete(ctx, &maitrev1.DeleteRequest{Scope: &maitrev1.Scope{SpaceId: "media"}, Names: []string{"photos"}})
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, m, j.GetJobId()); j.GetState() != "done" {
		t.Fatalf("job %v", j)
	}
	if _, err := os.Stat(photos); !os.IsNotExist(err) {
		t.Fatal("not deleted")
	}
	if chowned[photos] != 61001 {
		t.Fatalf("photos was not given the owner: %v", chowned)
	}
}

// A Service's own folders keep their container's owners (182): a job
// refused there is not retried, and says so as before.
func TestNoRestoreInAServicesOwnFolder(t *testing.T) {
	m, ctx, dir := setup(t)
	chowned := owned(t, m, ctx)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go m.Run(runCtx)
	vol := filepath.Join(dir, "pools/media/.Services/immich/data")
	os.MkdirAll(filepath.Join(vol, "locked"), 0o755)
	os.Chmod(filepath.Join(vol, "locked"), 0o000)
	t.Cleanup(func() { os.Chmod(filepath.Join(vol, "locked"), 0o755) })
	j, err := m.Delete(ctx, &maitrev1.DeleteRequest{Scope: &maitrev1.Scope{SpaceId: "media"}, Folder: ".Services/immich/data", Names: []string{"locked"}})
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, m, j.GetJobId()); j.GetState() != "failed" || !strings.Contains(j.GetMessage(), "the Space's owner may not change this") {
		t.Fatalf("job %v", j)
	}
	if len(chowned) != 0 {
		t.Fatalf("a Service's own folder was given the owner: %v", chowned)
	}
}

// "rsync: exit status 23; the source is untouched" said nothing: rsync's
// complaint now comes with it, and a refusal has the source given its
// Space's owner before a second try (decision 334). Between two Spaces
// here, so the copy goes through rsync.
func TestMoveGivesTheOwnerWhenRsyncIsRefused(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("no rsync")
	}
	m, ctx, dir := setup(t)
	chowned := owned(t, m, ctx)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go m.Run(runCtx)
	src := filepath.Join(dir, "pools/general/downloads")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "open.iso"), make([]byte, 100), 0o644)
	os.WriteFile(filepath.Join(src, "shut.iso"), make([]byte, 100), 0o000)
	t.Cleanup(func() { os.Chmod(filepath.Join(src, "shut.iso"), 0o644) })
	j, err := m.Move(ctx, &maitrev1.MoveRequest{From: &maitrev1.Scope{SpaceId: "general"}, Path: "downloads", ToSpace: "media"})
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, m, j.GetJobId()); j.GetState() != "done" || j.GetBytesDone() != 200 {
		t.Fatalf("job %v", j)
	}
	if _, err := os.Stat(filepath.Join(dir, "pools/media/downloads/shut.iso")); err != nil {
		t.Fatal("file not at destination")
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("source still there")
	}
	// The source was given its own Space's owner (General), the copy the
	// destination's (Media).
	if chowned[filepath.Join(src, "shut.iso")] != 61002 || chowned[filepath.Join(dir, "pools/media/downloads/shut.iso")] != 61001 {
		t.Fatalf("owners %v", chowned)
	}
}

// What rsync said comes with its exit status, and "Permission denied"
// marks it a refusal of the owner.
func TestRsyncErrorExplained(t *testing.T) {
	var st tail
	st.Write([]byte("rsync: [sender] send_files failed to open \"/var/mnt/pools/data/downloads/x.iso\": Permission denied (13)\n"))
	st.Write([]byte("rsync error: some files/attrs were not transferred (see previous errors) (code 23) at main.c(1338) [sender=3.4.1]\n"))
	err := st.explain(errors.New("exit status 23"))
	if !errors.Is(err, fs.ErrPermission) || err.Error() != `rsync: exit status 23: send_files failed to open "/var/mnt/pools/data/downloads/x.iso": Permission denied (13)` {
		t.Fatalf("got %v", err)
	}
	var none tail
	none.Write([]byte("rsync error: error in socket IO (code 10) at clientserver.c(139)\n"))
	if err := none.explain(errors.New("exit status 10")); errors.Is(err, fs.ErrPermission) || err.Error() != "rsync: exit status 10" {
		t.Fatalf("got %v", err)
	}
}

// Giving the owner shows as the owning step of the job's bar (decision
// 331), counting the files given across every tree, and leaves no steps
// behind for the run that follows to inherit.
func TestRestoreIsTheOwningStep(t *testing.T) {
	m, ctx, dir := setup(t)
	owned(t, m, ctx)
	base := filepath.Join(dir, "pools/media")
	for _, p := range []string{"a/x", "a/y", "b/z"} {
		os.MkdirAll(filepath.Join(base, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(base, p), nil, 0o644)
	}
	j := &job{pb: &maitrev1.Job{}}
	restore := m.restorer(hdd, 61001, base, base, filepath.Join(base, "a"), filepath.Join(base, "b"))
	if restore == nil {
		t.Fatal("no restore")
	}
	if err := restore(j); err != nil {
		t.Fatal(err)
	}
	if len(j.pb.Phases) != 1 || j.pb.Phases[0].GetName() != phaseOwning || j.pb.Phases[0].GetState() != "done" {
		t.Fatalf("phases %v", j.pb.Phases)
	}
	if n := j.pb.Phases[0].GetFilesDone(); n < 3 {
		t.Fatalf("owning step counted %d entries, want the files of both trees", n)
	}
}
