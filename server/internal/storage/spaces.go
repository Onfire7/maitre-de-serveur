package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
	"github.com/Onfire7/maitre-de-serveur/server/internal/owner"
	"github.com/Onfire7/maitre-de-serveur/server/internal/pool"
	"github.com/Onfire7/maitre-de-serveur/server/internal/store"
)

// KindSpace is the Record kind for Storage Spaces (decisions 121-128).
const KindSpace = "space"

var spaceColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

var spaceIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}[a-z0-9]$|^[a-z0-9]$`)

// Placement policies for new files in a Space's Pool.
const (
	PlacementLocalFirst      = "local_first"
	PlacementMostFree        = "most_free"
	PlacementMostFreePercent = "most_free_percent"
	// Decision 201: fill the fullest Drive first, by bytes or by share.
	PlacementLeastFree        = "least_free"
	PlacementLeastFreePercent = "least_free_percent"
)

var placements = map[string]bool{PlacementLocalFirst: true, PlacementMostFree: true, PlacementMostFreePercent: true, PlacementLeastFree: true, PlacementLeastFreePercent: true}

// Spaces lists the Fleet's Spaces, highest priority first.
func Spaces(ctx context.Context, st *store.Store) ([]*maitrev1.Space, error) {
	spaces, err := store.ListLive(ctx, st, KindSpace, func() *maitrev1.Space { return &maitrev1.Space{} })
	if err != nil {
		return nil, err
	}
	sort.SliceStable(spaces, func(i, j int) bool { return spaces[i].GetPriority() > spaces[j].GetPriority() })
	return spaces, nil
}

// ValidateSpace is what a Node accepts as a Space record (Console writes go
// through PutRecord): an id, a name, a known placement, and a rule when the
// Space is exclusive, since an exclusive Space with an empty rule would take
// every Drive from every other Space.
func ValidateSpace(b *maitrev1.Space) error {
	switch {
	case b.GetSpaceId() == "" || b.GetName() == "":
		return errors.New("a Space needs an id and a name")
	case !spaceIDRe.MatchString(b.GetSpaceId()):
		return errors.New("a Space id is lower-case letters, digits and dashes")
	case !placements[b.GetPlacement()]:
		return errors.New("placement must be local_first, most_free, most_free_percent, least_free or least_free_percent")
	case b.GetExclusive() && len(b.GetRequireTags()) == 0 && len(b.GetNodeIds()) == 0:
		return errors.New("an exclusive Space needs at least one required tag or Node; otherwise it would claim every Drive")
	case b.GetColor() != "" && !spaceColorRe.MatchString(b.GetColor()):
		return errors.New("a Space's colour is #rrggbb")
	case b.GetOwnerId() != 0 && OwnerOf(b) == 0:
		return fmt.Errorf("a Space's owner id is between %d and %d", MinOwnerID, MaxOwnerID)
	case b.GetParityLevel() > 2:
		return errors.New("a Space's Parity Level is 0, 1 or 2")
	case b.GetCopies() > 3:
		return errors.New("a Space keeps 1, 2 or 3 copies")
	case b.GetMirrored() && b.GetParityLevel() > 0:
		return errors.New("a Mirrored Space has no Parity Level; its Drives already survive a failed disk")
	case b.GetScratchForNew() && !Unprotected(b):
		return errors.New("the Scratch Space holds files a Service can make again, so it has no Parity Level, one copy and plain Drives, and does not span Nodes")
	}
	return nil
}

// Unprotected says whether a Space can be the Scratch Space (decision 335):
// nothing copies, scans or mirrors its files, and they stay on the Node
// that wrote them.
func Unprotected(b *maitrev1.Space) bool {
	return b.GetParityLevel() == 0 && Copies(b) == 1 && !b.GetMirrored() && !b.GetSpanNodes()
}

// Copies is how many Drives must hold each of a Space's files: at least 1.
func Copies(b *maitrev1.Space) int {
	if b.GetCopies() < 1 {
		return 1
	}
	return int(b.GetCopies())
}

// Drive roles (DriveRecord.role, ADR 0009).
const (
	RoleData = "data"
	// TagNoPool marks a Drive that exists for the Node's own use and is
	// not the user's storage: decision 321 always makes the OS disk's data
	// partition, because decision 319 puts the container image store on
	// it, and the Installer's flag now says only whether it may also join
	// a Pool. Without the flag it carries this tag and no Space takes it.
	TagNoPool    = "no-pool"
	RoleParity   = "parity"
	RoleMirrored = "mirrored"
)

// RoleOf is a Drive's role, RoleData when the record has none.
func RoleOf(d *maitrev1.DriveRecord) string {
	if r := d.GetRole(); r != "" {
		return r
	}
	return RoleData
}

// Owner ids a Space may have (decision 189): never a system account, and
// never root, which NFS would otherwise map a peer's root to.
const (
	MinOwnerID = 1000
	MaxOwnerID = 65533
)

// OwnerOf is a Space's owner id, 0 when it has none or one outside
// MinOwnerID..MaxOwnerID.
func OwnerOf(b *maitrev1.Space) uint32 {
	if id := b.GetOwnerId(); id >= MinOwnerID && id <= MaxOwnerID {
		return id
	}
	return 0
}

// matches reports whether a Space's rule selects a Drive. An empty rule
// selects every plain Drive. A Parity Drive matches nothing (decision
// 225); a Mirrored Drive matches only Mirrored Spaces, and a plain Drive
// never matches one (decision 255), whatever their tags.
func matches(b *maitrev1.Space, d *maitrev1.DriveRecord) bool {
	switch RoleOf(d) {
	case RoleParity:
		return false
	case RoleMirrored:
		if !b.GetMirrored() {
			return false
		}
	default:
		if b.GetMirrored() {
			return false
		}
	}
	have := map[string]bool{}
	for _, t := range d.GetAutoTags() {
		have[t] = true
	}
	for _, t := range d.GetTags() {
		have[t] = true
	}
	if have[TagNoPool] {
		return false
	}
	for _, need := range b.GetRequireTags() {
		if !have[need] {
			return false
		}
	}
	if len(b.GetNodeIds()) > 0 {
		ok := false
		for _, n := range b.GetNodeIds() {
			if n == d.GetNodeId() {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// SpacesOf resolves a Drive's Spaces: if any exclusive Space matches, the
// highest-priority one alone; otherwise every Space whose rule matches. spaces
// must be sorted highest priority first (Spaces does that).
func SpacesOf(d *maitrev1.DriveRecord, spaces []*maitrev1.Space) []string {
	var out []string
	for _, b := range spaces {
		if !matches(b, d) {
			continue
		}
		if b.GetExclusive() {
			return []string{b.GetSpaceId()}
		}
		out = append(out, b.GetSpaceId())
	}
	sort.Strings(out)
	return out
}

// DefaultSpace returns the Space new Service volumes land in, or nil when the
// Fleet has none marked.
func DefaultSpace(spaces []*maitrev1.Space) *maitrev1.Space {
	var best *maitrev1.Space
	for _, b := range spaces {
		if b.GetDefaultForNew() && (best == nil || b.GetCreatedUnixMs() > best.GetCreatedUnixMs()) {
			best = b
		}
	}
	return best
}

// ScratchSpace returns the Space a Service's scratch volumes land in
// (decision 335), or nil when the Fleet has none marked. A marked Space
// that has since gained protection does not count: ValidateSpace refuses
// such a record, but a Node that does not know the mark could have written
// one.
func ScratchSpace(spaces []*maitrev1.Space) *maitrev1.Space {
	var best *maitrev1.Space
	for _, b := range spaces {
		if b.GetScratchForNew() && Unprotected(b) && (best == nil || b.GetCreatedUnixMs() > best.GetCreatedUnixMs()) {
			best = b
		}
	}
	return best
}

// ScratchSpaceOn is the id of the Scratch Space when the Node has a Drive
// in it, or "": a Service's own folders stay on its Node's Drives, so a
// Scratch Space made of another Node's Drives is of no use to this one.
// spaces must be sorted as Spaces sorts them (SpacesOf needs it).
func ScratchSpaceOn(spaces []*maitrev1.Space, drives []*maitrev1.DriveRecord, nodeID string) string {
	b := ScratchSpace(spaces)
	if b == nil {
		return ""
	}
	for _, d := range drives {
		if d.GetNodeId() != nodeID {
			continue
		}
		for _, id := range SpacesOf(d, spaces) {
			if id == b.GetSpaceId() {
				return id
			}
		}
	}
	return ""
}

// LocalBranches groups this Node's mounted Drives' Space folders by Space: the
// branch lists each Pool is assembled from. Every Space gets an entry, empty
// when no local Drive belongs to it. Folders are created as needed.
//
// Decision 247: a Drive that is draining, or that a rule no longer selects,
// stays a branch of each Space whose folder on it still holds files, marked
// no-create (noCreate), so its files stay visible until Drain has moved them.
func (m *Manager) LocalBranches(ctx context.Context) (branches map[string][]string, noCreate map[string]bool, err error) {
	spaces, err := Spaces(ctx, m.st)
	if err != nil {
		return nil, nil, err
	}
	records, err := store.ListLive(ctx, m.st, KindDrive, func() *maitrev1.DriveRecord { return &maitrev1.DriveRecord{} })
	if err != nil {
		return nil, nil, err
	}
	out := map[string][]string{}
	noCreate = map[string]bool{}
	owners := map[string]uint32{}
	for _, b := range spaces {
		out[b.GetSpaceId()] = nil
		owners[b.GetSpaceId()] = OwnerOf(b)
	}
	for _, r := range records {
		if r.GetNodeId() != m.st.NodeID() {
			continue
		}
		dir := filepath.Join(m.Mounts, r.GetDriveId())
		if !mounted(dir) {
			continue
		}
		mine := map[string]bool{}
		for _, id := range SpacesOf(r, spaces) {
			mine[id] = true
			branch := filepath.Join(dir, id)
			if err := os.MkdirAll(branch, 0o755); err != nil {
				continue
			}
			ownBranch(branch, owners[id])
			if r.GetDraining() {
				noCreate[branch] = true
			}
			out[id] = append(out[id], branch)
		}
		if RoleOf(r) == RoleParity {
			continue
		}
		for _, b := range spaces {
			id := b.GetSpaceId()
			if mine[id] {
				continue
			}
			branch := filepath.Join(dir, id)
			if HasFiles(branch) {
				noCreate[branch] = true
				out[id] = append(out[id], branch)
			}
		}
	}
	return out, noCreate, nil
}

// ownBranch gives a Space's folder on a Drive the Space's owner (decision
// 277). The file manager makes folders as that owner (decision 189), and a
// branch root made by root, as these were, refused it the top level of the
// Space: "mkdir …/media/Libraries: permission denied". Checked on every
// assembly so Drives from before get it too; 0 (no owner) is left alone.
func ownBranch(branch string, id uint32) {
	if id == 0 {
		return
	}
	if info, err := os.Lstat(branch); err == nil && ownedBy(info, id) && info.Mode().Perm()&0o070 == 0o070 {
		return
	}
	_ = owner.Apply(branch, id)
}

// HasFiles reports whether a Space folder holds anything besides the Space
// marker: what keeps a Drive in a Pool while it drains.
func HasFiles(branch string) bool {
	entries, err := os.ReadDir(branch)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name() != spaceMarker {
			return true
		}
	}
	return false
}

// Folders describes the top-level folders of a mounted Drive (decision 124:
// Space folders, folders of removed Spaces, and files that were there before
// the Drive was adopted). Hidden entries and lost+found are skipped.
func Folders(dir string, spaces []*maitrev1.Space, mine []string) []*maitrev1.DriveFolder {
	known := map[string]bool{}
	for _, b := range spaces {
		known[b.GetSpaceId()] = true
	}
	member := map[string]bool{}
	for _, id := range mine {
		member[id] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []*maitrev1.DriveFolder
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || name == "lost+found" || name == "System Volume Information" || name == "$RECYCLE.BIN" {
			continue
		}
		f := &maitrev1.DriveFolder{Name: name, Kind: "unsorted"}
		switch {
		case e.IsDir() && member[name]:
			f.Kind, f.SpaceId = "space", name
		case e.IsDir() && (known[name] || isSpaceMarker(filepath.Join(dir, name))):
			f.Kind, f.SpaceId = "orphan", name
		}
		out = append(out, f)
	}
	return out
}

// spaceMarker names the file a Space folder carries so a folder of a Space that
// was later removed is still recognised as one (and not as pre-adoption
// files).
const spaceMarker = ".maitre-space"

func isSpaceMarker(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, spaceMarker)); err == nil {
		return true
	}
	_, err := os.Stat(filepath.Join(dir, ".maitre-bin")) // the marker's first name
	return err == nil
}

// MarkSpaceFolders writes the marker into each branch given.
func MarkSpaceFolders(branches []string) {
	for _, b := range branches {
		p := filepath.Join(b, spaceMarker)
		if _, err := os.Stat(p); err != nil {
			_ = os.WriteFile(p, []byte("This folder belongs to a Maître Storage Space.\n"), 0o644)
		}
	}
}

// MigrateTiers converts a Fleet's Tier records (the model before Spaces) once:
// each Tier becomes a Space with the same rule, the former "default" Tier
// becomes the Space marked default for new volumes, and on this Node's Drives
// the files that lived at the Drive root (the old layout used the root as the
// Pool branch) move into the default Space's folder. Returns whether anything
// was converted. Decision 121.
func (m *Manager) MigrateTiers(ctx context.Context) (bool, error) {
	// The old Tier message shares field numbers 1-7 with Space (id, name,
	// placement "local"|"spanning", tags, nodes, priority, created), so the
	// old records decode as Spaces.
	// Records of the short-lived kind "bin" (the same message under its
	// first name) move to kind "space" as they are.
	converted := false
	if bins, err := store.ListLive(ctx, m.st, "bin", func() *maitrev1.Space { return &maitrev1.Space{} }); err == nil && len(bins) > 0 {
		for _, b := range bins {
			if _, err := m.st.Get(ctx, KindSpace, b.GetSpaceId(), &maitrev1.Space{}); err == nil {
				continue
			}
			if _, err := m.st.Put(ctx, KindSpace, b.GetSpaceId(), b, true); err != nil {
				return false, err
			}
			converted = true
		}
		for _, b := range bins {
			_, _ = m.st.Delete(ctx, "bin", b.GetSpaceId(), true)
		}
	}
	tiers, err := store.ListLive(ctx, m.st, "tier", func() *maitrev1.Space { return &maitrev1.Space{} })
	if err != nil || len(tiers) == 0 {
		return converted, err
	}
	spaces, _ := Spaces(ctx, m.st)
	have := map[string]bool{}
	for _, b := range spaces {
		have[b.GetSpaceId()] = true
	}
	for _, t := range tiers {
		if have[t.GetSpaceId()] {
			continue
		}
		b := &maitrev1.Space{
			SpaceId: t.GetSpaceId(), Name: t.GetName(), Placement: PlacementLocalFirst, RequireTags: t.GetRequireTags(), NodeIds: t.GetNodeIds(),
			Priority: t.GetPriority(), CreatedUnixMs: t.GetCreatedUnixMs(), SpanNodes: t.GetPlacement() == "spanning", DefaultForNew: t.GetSpaceId() == "default",
		}
		if b.CreatedUnixMs == 0 {
			b.CreatedUnixMs = time.Now().UnixMilli()
		}
		if _, err := m.st.Put(ctx, KindSpace, b.SpaceId, b, true); err != nil {
			return false, err
		}
	}
	for _, t := range tiers {
		if _, err := m.st.Delete(ctx, "tier", t.GetSpaceId(), true); err != nil {
			return false, err
		}
	}
	return true, nil
}

// MoveRootFilesIntoSpace moves the top-level entries of each of this Node's
// Drives into <drive>/<spaceID>/ once (marker .maitre-layout), for Drives
// adopted under the old root-as-branch layout. Space folders, hidden entries
// and lost+found stay. Renames within the same filesystem: no data copied.
func (m *Manager) MoveRootFilesIntoSpace(ctx context.Context, spaceID string) error {
	records, err := store.ListLive(ctx, m.st, KindDrive, func() *maitrev1.DriveRecord { return &maitrev1.DriveRecord{} })
	if err != nil {
		return err
	}
	spaces, _ := Spaces(ctx, m.st)
	known := map[string]bool{}
	for _, b := range spaces {
		known[b.GetSpaceId()] = true
	}
	for _, r := range records {
		if r.GetNodeId() != m.st.NodeID() {
			continue
		}
		dir := filepath.Join(m.Mounts, r.GetDriveId())
		if !mounted(dir) {
			continue
		}
		marker := filepath.Join(dir, ".maitre-layout")
		if _, err := os.Stat(marker); err == nil {
			continue
		}
		if r.GetOrigin() == "adopted" {
			// Pre-adoption files stay where they are: the file manager
			// moves them (decision 122). Only mark the layout.
			_ = os.WriteFile(marker, []byte("spaces\n"), 0o644)
			continue
		}
		target := filepath.Join(dir, spaceID)
		if err := os.MkdirAll(target, 0o755); err != nil {
			return err
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || name == "lost+found" || known[name] {
				continue
			}
			_ = os.Rename(filepath.Join(dir, name), filepath.Join(target, name))
		}
		_ = os.WriteFile(marker, []byte("spaces\n"), 0o644)
	}
	return nil
}

// PoolDir is where a Space's Pool is mounted on a Node.
func PoolDir(spaceID string) string { return filepath.Join(pool.PoolsDir, spaceID) }

// ParityDriveCounts is how many Parity Drives each Node of the Fleet has,
// from the synced Drive records.
func ParityDriveCounts(ctx context.Context, st *store.Store) map[string]int {
	out := map[string]int{}
	records, err := store.ListLive(ctx, st, KindDrive, func() *maitrev1.DriveRecord { return &maitrev1.DriveRecord{} })
	if err != nil {
		return out
	}
	for _, r := range records {
		if RoleOf(r) == RoleParity && r.GetReplacedBy() == "" {
			out[r.GetNodeId()]++
		}
	}
	return out
}

// UnprotectedNoCreate is noCreate widened for a Spanning Space with a
// Parity Level (decision 258): the branches of Nodes with fewer Parity
// Drives than the level take no new files, as long as some Node has
// enough. local are this Node's branches, remote the peers' Pools at
// RemoteDir/<node_id>/<space>.
func UnprotectedNoCreate(noCreate map[string]bool, local, remote []string, self string, level int, counts map[string]int) map[string]bool {
	able := counts[self] >= level
	for _, r := range remote {
		if counts[filepath.Base(filepath.Dir(r))] >= level {
			able = true
		}
	}
	if !able {
		return noCreate
	}
	out := map[string]bool{}
	for k, v := range noCreate {
		out[k] = v
	}
	if counts[self] < level {
		for _, b := range local {
			out[b] = true
		}
	}
	for _, r := range remote {
		if counts[filepath.Base(filepath.Dir(r))] < level {
			out[r] = true
		}
	}
	return out
}
