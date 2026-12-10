package files

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
)

// fakeRsync stands in for rsync: before runs first, then it copies its
// last two arguments as rsync -a would ("dir/" copies the folder's
// contents), then after runs with the destination as $dst.
func fakeRsync(t *testing.T, dir, before, after string) string {
	t.Helper()
	p := filepath.Join(dir, "rsync")
	script := "#!/bin/sh\n" + before + `
for a; do src=$dst; dst=$a; done
case "$src" in
*/) mkdir -p "$dst" && cp -a "${src}." "$dst" ;;
*) cp -a "$src" "$dst" ;;
esac
` + after + "\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// moveAndWait runs a move to its end with m's queue running.
func moveAndWait(t *testing.T, m *Manager, req *maitrev1.MoveRequest) *maitrev1.Job {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.Run(ctx)
	j, err := m.Move(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	return waitFor(t, m, j.GetJobId())
}

func waitFor(t *testing.T, m *Manager, id string) *maitrev1.Job {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, j := range m.Jobs() {
			if j.GetJobId() == id && j.GetState() != "queued" && j.GetState() != "running" {
				return j
			}
		}
	}
	t.Fatalf("%s never finished", id)
	return nil
}

func inbox(t *testing.T, dir string, files int) {
	t.Helper()
	os.MkdirAll(filepath.Join(dir, "pools/media/Inbox/Dune/extras"), 0o755)
	for i := 0; i < files; i++ {
		sub := "Inbox/Dune"
		if i%2 == 1 {
			sub = "Inbox/Dune/extras"
		}
		os.WriteFile(filepath.Join(dir, "pools/media", sub, fmt.Sprintf("part%d.mkv", i)), []byte(strings.Repeat(fmt.Sprint(i), 1000)), 0o644)
	}
	os.Symlink("part0.mkv", filepath.Join(dir, "pools/media/Inbox/Dune/latest"))
}

// A copy reports each step in order and ends with all of them done, the
// check and the removal counting every file (decision 331).
func TestMoveReportsEachStep(t *testing.T) {
	m, _, dir := setup(t)
	m.Rsync = fakeRsync(t, dir, "", "")
	inbox(t, dir, 4)
	j := moveAndWait(t, m, &maitrev1.MoveRequest{From: &maitrev1.Scope{SpaceId: "media"}, Path: "Inbox/Dune", ToSpace: "general", ToPath: "Dune"})
	if j.GetState() != "done" {
		t.Fatalf("job %v", j)
	}
	var names []string
	for _, p := range j.GetPhases() {
		names = append(names, p.GetName())
		if p.GetState() != "done" || p.GetFilesTotal() != 5 || p.GetFilesDone() < 5 {
			t.Errorf("%s: %v", p.GetName(), p)
		}
	}
	if got := strings.Join(names, " "); got != "counting copying verifying owning removing" {
		t.Fatalf("steps %q", got)
	}
	if v := j.GetPhases()[2]; v.GetBytesDone() != v.GetBytesTotal() || v.GetBytesTotal() != 4000+uint64(len("part0.mkv")) {
		t.Errorf("verifying bytes %v", v)
	}
	if _, err := os.Stat(filepath.Join(dir, "pools/general/Dune/extras/part3.mkv")); err != nil {
		t.Fatal("not copied")
	}
	if _, err := os.Stat(filepath.Join(dir, "pools/media/Inbox/Dune")); !os.IsNotExist(err) {
		t.Fatal("original still there")
	}
}

// A copy that differs from the original is copied once more; when it
// differs again the move fails naming the file and keeps the original.
func TestVerifyCatchesAlteredCopy(t *testing.T) {
	spoil := `f="$dst/extras/part1.mkv"; [ -f "$f" ] || f="$dst"; printf X | dd of="$f" bs=1 seek=10 conv=notrunc 2>/dev/null`
	t.Run("again and again", func(t *testing.T) {
		m, _, dir := setup(t)
		m.Rsync = fakeRsync(t, dir, "", spoil)
		inbox(t, dir, 2)
		j := moveAndWait(t, m, &maitrev1.MoveRequest{From: &maitrev1.Scope{SpaceId: "media"}, Path: "Inbox/Dune", ToSpace: "general", ToPath: "Dune"})
		if j.GetState() != "failed" || !strings.Contains(j.GetMessage(), "the copy of extras/part1.mkv has different contents") || !strings.Contains(j.GetMessage(), "the source is untouched") {
			t.Fatalf("job %v", j)
		}
		if _, err := os.Stat(filepath.Join(dir, "pools/media/Inbox/Dune/extras/part1.mkv")); err != nil {
			t.Fatal("original removed")
		}
	})
	t.Run("once", func(t *testing.T) {
		m, _, dir := setup(t)
		once := filepath.Join(dir, "spoiled")
		m.Rsync = fakeRsync(t, dir, "", `[ -e `+once+` ] || { touch `+once+`; `+spoil+`; }`)
		inbox(t, dir, 2)
		j := moveAndWait(t, m, &maitrev1.MoveRequest{From: &maitrev1.Scope{SpaceId: "media"}, Path: "Inbox/Dune", ToSpace: "general", ToPath: "Dune"})
		if j.GetState() != "done" {
			t.Fatalf("job %v", j)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "pools/general/Dune/extras/part1.mkv")); string(b) != strings.Repeat("1", 1000) {
			t.Fatal("the copy was not repaired")
		}
	})
}

// Cancel during the check stops it and keeps the original.
func TestCancelWhileVerifying(t *testing.T) {
	m, _, dir := setup(t)
	m.Rsync = fakeRsync(t, dir, "", "")
	inbox(t, dir, 2)
	entered, release := make(chan struct{}), make(chan struct{})
	first := true
	verifyEach = func() {
		if first {
			first = false
			close(entered)
			<-release
		}
	}
	t.Cleanup(func() { verifyEach = nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)
	j, err := m.Move(ctx, &maitrev1.MoveRequest{From: &maitrev1.Scope{SpaceId: "media"}, Path: "Inbox/Dune", ToSpace: "general", ToPath: "Dune"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the check never started")
	}
	for _, x := range m.Jobs() {
		if x.GetJobId() == j.GetJobId() {
			if v := x.GetPhases()[2]; v.GetName() != phaseVerifying || v.GetState() != "running" || x.GetPhases()[1].GetState() != "done" {
				t.Fatalf("while checking: %v", x.GetPhases())
			}
		}
	}
	m.Cancel(j.GetJobId())
	close(release)
	if got := waitFor(t, m, j.GetJobId()); got.GetState() != "cancelled" {
		t.Fatalf("job %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "pools/media/Inbox/Dune/part0.mkv")); err != nil {
		t.Fatal("original touched")
	}
}

// The bar's shares from the starting figures, hard drive to hard drive:
// one large file is copying and checking; many small ones give counting,
// owning and removing their part (decision 331).
func TestEstimates(t *testing.T) {
	shares := func(files, bytes uint64) map[string]float64 {
		j := &job{pb: &maitrev1.Job{}}
		j.planPhases(hdd, phaseCounting, phaseCopying, phaseVerifying, phaseOwning, phaseRemoving)
		j.begin(phaseCounting)
		j.finish(phaseCounting)
		j.phases.took[phaseCounting] = j.phases.prior(&maitrev1.JobPhase{Name: phaseCounting}, files, bytes)
		j.sized(files, bytes)
		j.publish(time.Now())
		var total float64
		for _, p := range j.pb.Phases {
			total += float64(p.GetEstimatedMs())
		}
		out := map[string]float64{}
		for _, p := range j.pb.Phases {
			out[p.GetName()] = math.Round(float64(p.GetEstimatedMs()) / total * 100)
		}
		return out
	}
	check := func(got, want map[string]float64) {
		t.Helper()
		for k, w := range want {
			if math.Abs(got[k]-w) > 1 {
				t.Errorf("%s: %v%%, want %v%% (all %v)", k, got[k], w, got)
			}
		}
	}
	check(shares(1, 50e9), map[string]float64{phaseCounting: 0, phaseCopying: 50, phaseVerifying: 50, phaseOwning: 0, phaseRemoving: 0})
	check(shares(100_000, 1e9), map[string]float64{phaseCounting: 10, phaseCopying: 62, phaseVerifying: 21, phaseOwning: 1, phaseRemoving: 6})

	// Until the count is in, nothing is estimated.
	j := &job{pb: &maitrev1.Job{}}
	j.planPhases(hdd, phaseCounting, phaseCopying)
	j.begin(phaseCounting)
	j.publish(time.Now())
	for _, p := range j.pb.Phases {
		if p.GetEstimatedMs() != 0 {
			t.Fatalf("estimated while counting: %v", p)
		}
	}
	// A running step that has done some work goes at its own pace, and
	// the check to come scales with it.
	j = &job{pb: &maitrev1.Job{}}
	j.planPhases(hdd, phaseCopying, phaseVerifying)
	j.sized(1, 150e6) // 1 s at the starting pace
	j.begin(phaseCopying)
	j.phases.start[phaseCopying] = time.Now().Add(-4 * time.Second)
	j.advance(phaseCopying, 0, 75e6) // half in 4 s: 8 s in all
	j.publish(time.Now())
	if c, v := j.pb.Phases[0].GetEstimatedMs(), j.pb.Phases[1].GetEstimatedMs(); c < 7900 || c > 8100 || v < 3900 || v > 4100 {
		t.Fatalf("copying %d ms, verifying %d ms", c, v)
	}
	if f := j.pb.Phases[0].GetFraction(); f < 0.49 || f > 0.5 {
		t.Fatalf("copying is %v done", f)
	}
}
