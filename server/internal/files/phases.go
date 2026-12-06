package files

import (
	"context"
	"path/filepath"
	"slices"
	"time"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
	"github.com/Onfire7/maitre-de-serveur/server/internal/storage"
	"github.com/Onfire7/maitre-de-serveur/server/internal/store"
)

// A move's steps (decision 331). The Console draws one segment of the
// progress bar per step, as wide as its share of the estimated time.
const (
	phaseCounting  = "counting"
	phaseCopying   = "copying"
	phaseVerifying = "verifying"
	phaseOwning    = "owning"
	phaseRemoving  = "removing"
)

// pace is what one kind of storage costs a step: perFile for each file,
// plus the bytes at bytesPerSec (0: the step does not read or write data).
type pace struct {
	perFile     time.Duration
	bytesPerSec float64
}

// media is how fast a kind of storage is, step by step. Starting figures
// from general experience, not measured on any Node (decision 331); a step
// that is running replaces them with its own pace.
type media struct {
	name  string
	steps map[string]pace
}

const mb = 1e6

var (
	hdd = media{"hdd", map[string]pace{
		phaseCounting:  {500 * time.Microsecond, 0},
		phaseCopying:   {3 * time.Millisecond, 150 * mb},
		phaseVerifying: {1 * time.Millisecond, 150 * mb},
		phaseOwning:    {50 * time.Microsecond, 0},
		phaseRemoving:  {300 * time.Microsecond, 100_000 * mb},
	}}
	ssd = media{"ssd", map[string]pace{
		phaseCounting:  {30 * time.Microsecond, 0},
		phaseCopying:   {300 * time.Microsecond, 450 * mb},
		phaseVerifying: {100 * time.Microsecond, 450 * mb},
		phaseOwning:    {30 * time.Microsecond, 0},
		phaseRemoving:  {50 * time.Microsecond, 100_000 * mb},
	}}
	nvme = media{"nvme", map[string]pace{
		phaseCounting:  {30 * time.Microsecond, 0},
		phaseCopying:   {300 * time.Microsecond, 1500 * mb},
		phaseVerifying: {100 * time.Microsecond, 1500 * mb},
		phaseOwning:    {30 * time.Microsecond, 0},
		phaseRemoving:  {50 * time.Microsecond, 100_000 * mb},
	}}
	// Another Node's Pool over NFS on gigabit Ethernet: its Drives' costs
	// per file are unknown, so a hard drive's.
	network = media{"network", map[string]pace{
		phaseCounting:  {500 * time.Microsecond, 0},
		phaseCopying:   {3 * time.Millisecond, 110 * mb},
		phaseVerifying: {1 * time.Millisecond, 110 * mb},
		phaseOwning:    {50 * time.Microsecond, 0},
		phaseRemoving:  {300 * time.Microsecond, 100_000 * mb},
	}}
)

// slower is, step by step, the slower of two kinds of storage: a copy
// goes at the pace of the slower end.
func slower(a, b media) media {
	out := media{a.name + "+" + b.name, map[string]pace{}}
	for name, pa := range a.steps {
		pb := b.steps[name]
		p := pace{max(pa.perFile, pb.perFile), pa.bytesPerSec}
		if pb.bytesPerSec > 0 && (p.bytesPerSec == 0 || pb.bytesPerSec < p.bytesPerSec) {
			p.bytesPerSec = pb.bytesPerSec
		}
		out.steps[name] = p
	}
	return out
}

// mediaOfDrive reads a Drive's automatic tags (ssd, hdd, nvme).
func mediaOfDrive(rec *maitrev1.DriveRecord) media {
	switch tags := rec.GetAutoTags(); {
	case slices.Contains(tags, "nvme"):
		return nvme
	case slices.Contains(tags, "ssd") && !slices.Contains(tags, "hdd"):
		return ssd
	}
	return hdd
}

// mediaOf is the slowest storage a move reads or writes on this Node: the
// Drive named, else every Drive of this Node in the Space. A Drive it
// cannot find counts as a hard drive.
func (m *Manager) mediaOf(ctx context.Context, driveID, spaceID string) media {
	var recs []*maitrev1.DriveRecord
	if driveID != "" {
		var rec maitrev1.DriveRecord
		if _, err := m.st.Get(ctx, storage.KindDrive, driveID, &rec); err != nil {
			return hdd
		}
		recs = append(recs, &rec)
	} else {
		spaces, _ := storage.Spaces(ctx, m.st)
		all, _ := store.ListLive(ctx, m.st, storage.KindDrive, func() *maitrev1.DriveRecord { return &maitrev1.DriveRecord{} })
		for _, r := range all {
			if r.GetNodeId() == m.self && slices.Contains(storage.SpacesOf(r, spaces), spaceID) {
				recs = append(recs, r)
			}
		}
	}
	if len(recs) == 0 {
		return hdd
	}
	out := mediaOfDrive(recs[0])
	for _, r := range recs[1:] {
		out = slower(out, mediaOfDrive(r))
	}
	return out
}

// moveMedia is the pace of a move: the slower of its source and
// destination, and the network when it pulls from another Node.
func (m *Manager) moveMedia(ctx context.Context, req *maitrev1.MoveRequest) media {
	to := m.mediaOf(ctx, req.GetToDriveId(), req.GetToSpace())
	if req.GetFromNodeId() != "" && req.GetFromNodeId() != m.self {
		return slower(network, to)
	}
	return slower(m.mediaOf(ctx, req.GetFrom().GetDriveId(), req.GetFrom().GetSpaceId()), to)
}

// tracker follows a job's steps. Its methods run with the job's lock held
// (job.step and friends take it).
type tracker struct {
	media media
	// list are this Node's own steps.
	list  []*maitrev1.JobPhase
	start map[string]time.Time
	took  map[string]time.Duration
	// remote are the steps of the Node a move was handed to (mirror),
	// shown ahead of this Node's own removal.
	remote []*maitrev1.JobPhase
}

// planPhases sets the steps a job will go through, all waiting.
func (j *job) planPhases(md media, names ...string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	t := &tracker{media: md, start: map[string]time.Time{}, took: map[string]time.Duration{}}
	for _, n := range names {
		t.list = append(t.list, &maitrev1.JobPhase{Name: n, State: "waiting"})
	}
	j.phases = t
	j.pb.Phases = t.list
}

// publish refreshes the estimates and puts the steps on the job, with the
// job's lock held: for a snapshot.
func (j *job) publish(now time.Time) {
	t := j.phases
	if t == nil {
		return
	}
	t.refresh(now)
	j.pb.Phases = append(slices.Clone(t.remote), t.list...)
}

func (t *tracker) find(name string) *maitrev1.JobPhase {
	if t == nil {
		return nil
	}
	for _, p := range t.list {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// begin starts a step; a step not planned is ignored.
func (j *job) begin(name string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if p := j.phases.find(name); p != nil {
		p.State = "running"
		j.phases.start[name] = time.Now()
	}
}

// finish ends a step, its done figures set to its totals.
func (j *job) finish(name string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	p := j.phases.find(name)
	if p == nil {
		return
	}
	if p.State == "running" {
		j.phases.took[name] = time.Since(j.phases.start[name])
	}
	p.State = "done"
	p.FilesDone, p.BytesDone = max(p.FilesDone, p.FilesTotal), max(p.BytesDone, p.BytesTotal)
}

// advance sets a step's done figures.
func (j *job) advance(name string, files, bytes uint64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if p := j.phases.find(name); p != nil {
		p.FilesDone, p.BytesDone = files, bytes
	}
}

// sized gives every step after the count its totals: what was counted.
// Removing and owning take the files only; their bytes cost almost nothing
// except removal, which frees each file's extents.
func (j *job) sized(files, bytes uint64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.phases == nil {
		return
	}
	for _, p := range j.phases.list {
		if p.Name == phaseCounting {
			p.FilesTotal, p.BytesTotal = files, bytes
			continue
		}
		p.FilesTotal = files
		if p.Name != phaseOwning {
			p.BytesTotal = bytes
		}
	}
}

// refresh works out each step's elapsed and estimated time, for a
// snapshot. A step done took what it took. A running one that has done
// some work goes at its own pace: the time so far over the share done.
// A step yet to run uses the starting figures, scaled by how a related
// step that has run compares with its own: copying for verifying (the same
// Drives, read in full), counting for owning and removing (all three are
// a file at a time). Nothing is estimated until the count is in.
func (t *tracker) refresh(now time.Time) {
	if t == nil {
		return
	}
	// Counted: this Node's count is done, or the Node a move was handed
	// to has finished its own.
	counted := true
	for _, c := range append(slices.Clone(t.remote), t.list...) {
		if c.GetName() == phaseCounting && c.GetState() != "done" {
			counted = false
		}
	}
	measured := map[string]float64{} // a step's real time over its starting figure
	for _, p := range t.list {
		prior := t.prior(p, p.FilesTotal, p.BytesTotal)
		switch p.State {
		case "done":
			p.Fraction = 1
			d := t.took[p.Name]
			p.ElapsedMs, p.EstimatedMs = d.Milliseconds(), d.Milliseconds()
			if prior > 0 && d > 0 {
				measured[p.Name] = float64(d) / float64(prior)
			}
		case "running":
			el := now.Sub(t.start[p.Name])
			p.ElapsedMs = el.Milliseconds()
			if !counted && p.Name == phaseCounting {
				p.EstimatedMs, p.Fraction = 0, 0
				continue
			}
			done := t.prior(p, min(p.FilesDone, p.FilesTotal), min(p.BytesDone, p.BytesTotal))
			if prior > 0 {
				// Never back: the work done only grows.
				p.Fraction = max(p.Fraction, float64(done)/float64(prior))
			}
			if el >= 2*time.Second && done > 0 && prior > 0 {
				est := time.Duration(float64(el) * float64(prior) / float64(done))
				p.EstimatedMs = max(est, el).Milliseconds()
				measured[p.Name] = float64(est) / float64(prior)
			} else {
				p.EstimatedMs = max(prior, el).Milliseconds()
			}
		default:
			p.ElapsedMs, p.Fraction = 0, 0
			if !counted {
				p.EstimatedMs = 0
				continue
			}
			est := float64(prior)
			if f, ok := measured[related[p.Name]]; ok {
				est *= min(max(f, 0.25), 4)
			}
			p.EstimatedMs = time.Duration(est).Milliseconds()
		}
	}
}

// related is the step whose real pace says most about a step to come.
var related = map[string]string{
	phaseVerifying: phaseCopying,
	phaseOwning:    phaseCounting,
	phaseRemoving:  phaseCounting,
}

// prior is how long files and bytes take for a step at the starting pace.
func (t *tracker) prior(p *maitrev1.JobPhase, files, bytes uint64) time.Duration {
	pc, ok := t.media.steps[p.Name]
	if !ok {
		return 0
	}
	d := time.Duration(files) * pc.perFile
	if pc.bytesPerSec > 0 {
		d += time.Duration(float64(bytes) / pc.bytesPerSec * float64(time.Second))
	}
	return d
}

// mirror copies another Node's steps into this job, for a move handed to
// it; removing, which this Node does, stays its own.
func (j *job) mirror(remote []*maitrev1.JobPhase) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.phases == nil || len(remote) == 0 {
		return
	}
	var list []*maitrev1.JobPhase
	var files, bytes uint64
	for _, p := range remote {
		if p.GetName() != phaseRemoving {
			list = append(list, p)
		}
		files, bytes = max(files, p.GetFilesTotal()), max(bytes, p.GetBytesTotal())
	}
	if own := j.phases.find(phaseRemoving); own != nil {
		own.FilesTotal, own.BytesTotal = files, bytes
	}
	j.phases.remote = list
}

// rel is a path's place under root, for naming a file in a message.
func relTo(root, p string) string {
	if r, err := filepath.Rel(root, p); err == nil && r != "." {
		return r
	}
	return filepath.Base(p)
}
