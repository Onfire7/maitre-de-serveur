// Package files is the file manager's back end (decision 122): browse a
// Space's Pool as one tree or a Drive's root, say where each entry lives and
// how big it is, and move things between Spaces, Drives and Nodes. Moves
// copy with rsync, then remove the source; a failed move leaves the source
// untouched and says what was left at the destination.
package files

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/proto"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
	"github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1/maitrev1connect"
	"github.com/Onfire7/maitre-de-serveur/server/internal/layout"
	"github.com/Onfire7/maitre-de-serveur/server/internal/owner"
	"github.com/Onfire7/maitre-de-serveur/server/internal/pool"
	"github.com/Onfire7/maitre-de-serveur/server/internal/storage"
	"github.com/Onfire7/maitre-de-serveur/server/internal/store"
)

// mountedForTest, when set, stands in for the mount table.
var mountedForTest map[string]bool

func isMounted(dir string) bool {
	if mountedForTest != nil {
		return mountedForTest[dir]
	}
	return pool.Mounted(dir)
}

// Manager answers FilesService on one Node.
type Manager struct {
	st     *store.Store
	log    *slog.Logger
	run    storage.Runner
	self   string
	Mounts string // Drives: Mounts/<drive_id>
	Pools  string // Pools: Pools/<space_id>
	Remote string // peers' Pools: Remote/<node_id>/<space_id>
	// PeerAddr returns an address of a peer Node ("" if unknown), and
	// PeerHTTP the mTLS client to call it with; nil on a single-Node setup.
	PeerAddr func(nodeID string) string
	PeerHTTP func() *http.Client
	// Rsync is the rsync binary; "rsync" by default.
	Rsync string

	mu     sync.Mutex
	usage  map[string]*usageEntry
	jobs   map[string]*job
	order  []string
	seq    int
	cancel map[string]context.CancelFunc
	// pending are the queued jobs in order; active the running ones; wake
	// tells Run to look at pending again (decision 279).
	pending []*job
	active  map[string]*job
	wake    chan struct{}
}

type usageEntry struct {
	bytes, files uint64
	done         bool
	at           time.Time
}

type job struct {
	mu  sync.Mutex
	pb  *maitrev1.Job
	ctx context.Context
	// done runs once the job finished, with nil on success, the error on
	// failure, or context.Canceled when cancelled.
	done func(error)
	// run does the work of a job that is not a move (Zip, Unzip).
	run func(ctx context.Context, j *job) error
	// keepOwner: a Service's own volume moving (MoveThen) keeps the owner
	// its container gave it; file manager moves take the destination
	// Space's owner (decision 173).
	keepOwner bool
	// owner is who run acts as (owner.As, decision 189): the Space's owner.
	owner uint32
	// noted is when the message last told of a long walk's progress.
	noted time.Time
	// drives are the Drives of this Node the job touches, when its request
	// names them all; nil when it may touch any (through a Pool, the Space
	// deciding, or another Node), which runs alone (decision 279).
	drives []string
	// phases are a move's steps (decision 331); nil for other jobs.
	phases *tracker
	// restore, when set, gives the trees the job touches their Space's
	// owner as root after the owner was refused somewhere in them, and the
	// job runs once more (decision 334); nil when there is nothing to
	// give (no owner, a Service's own folders, a peer's files).
	restore func(j *job) error
}

func (j *job) state() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.pb.State
}

// moveDrives names the Drives a move touches when both ends are Drives of
// this Node; nil otherwise.
func moveDrives(req *maitrev1.MoveRequest, self string) []string {
	from, to := req.GetFrom().GetDriveId(), req.GetToDriveId()
	if from == "" || to == "" || req.GetFromNodeId() != "" || (req.GetToNodeId() != "" && req.GetToNodeId() != self) {
		return nil
	}
	if from == to {
		return []string{from}
	}
	return []string{from, to}
}

// scopeDrives names the Drive a zip, unzip or delete works on, when its
// scope is a Drive's own files; nil for a Space.
func scopeDrives(sc *maitrev1.Scope) []string {
	if d := sc.GetDriveId(); d != "" {
		return []string{d}
	}
	return nil
}

// note puts a long walk's progress in the job's message, at most a few
// times a second: "Counting: 12,345 files, 3.2 GB so far" (decision 278).
// final clears it.
func (j *job) note(verb string, bytes, files uint64, final bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if final {
		j.pb.Message, j.noted = "", time.Time{}
		return
	}
	if time.Since(j.noted) < 250*time.Millisecond {
		return
	}
	j.noted = time.Now()
	msg := fmt.Sprintf("%s: %s files", verb, commas(files))
	if bytes > 0 {
		msg += ", " + humanBytes(bytes)
	}
	j.pb.Message = msg + " so far"
}

func commas(n uint64) string {
	s := strconv.FormatUint(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// New builds a Manager. self is this Node's id.
func New(st *store.Store, log *slog.Logger, self string) *Manager {
	m := &Manager{
		st: st, log: log, run: storage.ExecRunner{}, self: self,
		Mounts: pool.DrivesDir, Pools: pool.PoolsDir, Remote: storage.RemoteDir, Rsync: "rsync",
		usage: map[string]*usageEntry{}, jobs: map[string]*job{}, cancel: map[string]context.CancelFunc{},
		active: map[string]*job{}, wake: make(chan struct{}, 1),
	}
	return m
}

// Run executes queued jobs until ctx ends. Jobs naming their Drives (both
// ends on this Node's Drives) run alongside each other when they share no
// Drive (decision 279): a rename on one Drive need not wait for a copy of
// hours between two others. Jobs sharing a Drive run in the order queued.
// A job that may touch any Drive (through a Pool, the Space deciding, or
// another Node) waits for every running job and runs alone; jobs naming
// other Drives may start ahead of it while it waits.
func (m *Manager) Run(ctx context.Context) {
	for {
		m.start(ctx)
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		}
	}
}

// start runs every pending job that fits beside the active ones.
func (m *Manager) start(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.pending[:0]
	for _, j := range m.pending {
		if j.state() != "queued" {
			continue // cancelled while queued
		}
		if !m.fits(j.drives) {
			kept = append(kept, j)
			continue
		}
		m.active[j.pb.JobId] = j
		go func(j *job) {
			m.execute(ctx, j)
			m.mu.Lock()
			delete(m.active, j.pb.JobId)
			m.mu.Unlock()
			m.signal()
		}(j)
	}
	for i := len(kept); i < len(m.pending); i++ {
		m.pending[i] = nil
	}
	m.pending = kept
}

// fits says whether a job touching drives (nil: any) may run now. m.mu held.
func (m *Manager) fits(drives []string) bool {
	if drives == nil {
		return len(m.active) == 0
	}
	for _, a := range m.active {
		if a.drives == nil {
			return false
		}
		for _, x := range a.drives {
			for _, y := range drives {
				if x == y {
					return false
				}
			}
		}
	}
	return true
}

func (m *Manager) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

var cleanRe = regexp.MustCompile(`/+`)

// Reserved says whether a name is Maître's own (its markers, temporary
// files and the Node's config backup, all .maitre…) or mergerfs's control
// file. The file manager neither lists nor touches them. Other names
// starting with a dot are the user's (decision 206, such as .Services):
// listed, and hidden by the Console unless asked.
func Reserved(name string) bool {
	return strings.HasPrefix(name, ".maitre") || name == ".mergerfs"
}

// reservedIn is the first reserved part of a relative path, or "".
func reservedIn(p string) string {
	for _, part := range strings.Split(p, "/") {
		if Reserved(part) {
			return part
		}
	}
	return ""
}

// rel cleans a user path to a safe relative path ("" for the top).
func rel(p string) (string, error) {
	p = cleanRe.ReplaceAllString(strings.TrimSpace(p), "/")
	p = strings.Trim(p, "/")
	if p == "" {
		return "", nil
	}
	c := filepath.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") || strings.HasPrefix(c, "/") {
		return "", errors.New("bad path")
	}
	return c, nil
}

// base resolves a scope to its directory on this Node.
func (m *Manager) base(ctx context.Context, sc *maitrev1.Scope) (string, error) {
	switch {
	case sc.GetSpaceId() != "" && sc.GetDriveId() == "":
		dir := filepath.Join(m.Pools, sc.GetSpaceId())
		if !isMounted(dir) {
			return "", fmt.Errorf("Space %s has no Pool on this Node", sc.GetSpaceId())
		}
		return dir, nil
	case sc.GetDriveId() != "" && sc.GetSpaceId() == "":
		var rec maitrev1.DriveRecord
		if _, err := m.st.Get(ctx, storage.KindDrive, sc.GetDriveId(), &rec); err != nil || rec.GetNodeId() != m.self {
			return "", fmt.Errorf("Drive %s is not on this Node", sc.GetDriveId())
		}
		dir := filepath.Join(m.Mounts, sc.GetDriveId())
		if !isMounted(dir) {
			return "", fmt.Errorf("Drive %s is not mounted", rec.GetName())
		}
		return dir, nil
	}
	return "", errors.New("scope needs exactly one of space_id or drive_id")
}

// ListDir lists one directory of a scope.
func (m *Manager) ListDir(ctx context.Context, sc *maitrev1.Scope, path string) ([]*maitrev1.Entry, error) {
	base, err := m.base(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := rel(path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(base, r)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if sc.GetSpaceId() != "" {
			return nil, m.explain(ctx, sc.GetSpaceId(), base, r, err)
		}
		return nil, err
	}
	var out []*maitrev1.Entry
	for _, e := range entries {
		name := e.Name()
		if Reserved(name) || (r == "" && name == "lost+found") {
			// Maître's own markers, the Node's config backup, and the
			// filesystem's lost+found are not the user's files.
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		en := &maitrev1.Entry{Name: name, Dir: e.IsDir(), ModifiedUnixMs: info.ModTime().UnixMilli()}
		if !e.IsDir() {
			en.SizeBytes = uint64(info.Size())
		}
		if sc.GetSpaceId() != "" {
			en.Locations = m.locations(filepath.Join(dir, name))
		} else {
			en.Locations = []*maitrev1.Location{{NodeId: m.self, DriveId: sc.GetDriveId()}}
		}
		out = append(out, en)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// ErrUnavailable marks a folder a Drive or a peer holds but did not answer
// for; ErrGone one that no Drive of the Space holds any more.
var (
	ErrUnavailable = errors.New("unavailable")
	ErrGone        = errors.New("gone")
)

// branchesForTest, when set, stands in for a Pool's branch list.
var branchesForTest func(pool string) []string

// explain says why a Space's folder could not be read, Drive by Drive
// (decision 283): a folder the parent listed but no branch can open is
// mergerfs's "no such file or directory", which said nothing about the
// peer that holds it. Each branch is tried and logged; the error names the
// Node and Drive the folder is on and what they answered.
func (m *Manager) explain(ctx context.Context, space, base, r string, cause error) error {
	branches := branchList(base)
	if branchesForTest != nil {
		branches = branchesForTest(base)
	}
	if len(branches) == 0 {
		return cause
	}
	what := filepath.Base(r)
	if r == "" {
		what = "the top folder"
	}
	var held, failed []string
	for _, b := range branches {
		where := m.describe(ctx, b)
		_, err := os.Stat(filepath.Join(b, r))
		m.log.Warn("list folder", "space", space, "path", r, "branch", b, "err", err)
		switch {
		case err == nil:
			held = append(held, where)
		case errors.Is(err, fs.ErrNotExist):
		default:
			failed = append(failed, fmt.Sprintf("%s did not answer (%s)", where, sysErr(err)))
		}
	}
	switch {
	case len(failed) > 0:
		msg := fmt.Sprintf("%s could not be read: %s", what, strings.Join(failed, "; "))
		if len(held) > 0 {
			msg += "; the rest is on " + strings.Join(held, ", ")
		}
		return fmt.Errorf("%s: %w", msg, ErrUnavailable)
	case len(held) == 0:
		return fmt.Errorf("%s is on no Drive of %s any more; the listing that showed it is out of date: %w", what, m.spaceName(space), ErrGone)
	}
	return fmt.Errorf("%s on %s: %w", what, strings.Join(held, ", "), cause)
}

// describe names a branch's Node and Drive for a person.
func (m *Manager) describe(ctx context.Context, branch string) string {
	l := m.locate(branch)
	if l == nil {
		return branch
	}
	node := l.GetNodeId()
	var n maitrev1.Node
	if _, err := m.st.Get(ctx, store.KindNode, l.GetNodeId(), &n); err == nil && n.GetName() != "" {
		node = n.GetName()
	}
	if l.GetDriveId() == "" {
		return node
	}
	drive := l.GetDriveId()
	var d maitrev1.DriveRecord
	if _, err := m.st.Get(ctx, storage.KindDrive, l.GetDriveId(), &d); err == nil && d.GetName() != "" {
		drive = d.GetName()
	}
	return fmt.Sprintf("%s's Drive %s", node, drive)
}

func (m *Manager) spaceName(space string) string {
	spaces, _ := storage.Spaces(context.Background(), m.st)
	for _, s := range spaces {
		if s.GetSpaceId() == space && s.GetName() != "" {
			return s.GetName()
		}
	}
	return space
}

// sysErr is the system's word for an error, without Go's path prefix.
func sysErr(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	return err.Error()
}

// ErrExists is returned by MakeDir when the name is taken.
var ErrExists = errors.New("already exists")

// MakeDir makes one folder at path; its parent must exist. Names starting
// with a dot are refused: ListDir hides them, so the folder would vanish.
func (m *Manager) MakeDir(ctx context.Context, sc *maitrev1.Scope, path string) error {
	base, err := m.base(ctx, sc)
	if err != nil {
		return err
	}
	r, err := rel(path)
	if err != nil {
		return err
	}
	if r == "" {
		return errors.New("name the new folder")
	}
	if part := reservedIn(r); part != "" {
		return fmt.Errorf("%q is a name Maître keeps for itself", part)
	}
	// Decision 189: as the Space's owner, like every change the file
	// manager makes for a person.
	if err := owner.As(m.ownerOf(sc.GetSpaceId()), func() error { return os.Mkdir(filepath.Join(base, r), 0o775) }); err == nil {
		m.own(filepath.Join(base, r))
	} else {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s %w", r, ErrExists)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s: the folder it goes in does not exist", r)
		}
		return err
	}
	return nil
}

// locations asks mergerfs which branches hold an entry (xattr
// user.mergerfs.allpaths, NUL-separated) and maps each branch to a Node
// and Drive.
func (m *Manager) locations(p string) []*maitrev1.Location {
	paths := allPaths(p)
	if len(paths) == 0 {
		return nil
	}
	var out []*maitrev1.Location
	for _, full := range paths {
		if l := m.locate(full); l != nil {
			out = append(out, l)
		}
	}
	return out
}

// locate maps a branch path to its Node and Drive.
func (m *Manager) locate(full string) *maitrev1.Location {
	if r, err := filepath.Rel(m.Mounts, full); err == nil && !strings.HasPrefix(r, "..") {
		parts := strings.SplitN(r, string(filepath.Separator), 2)
		return &maitrev1.Location{NodeId: m.self, DriveId: parts[0]}
	}
	if r, err := filepath.Rel(m.Remote, full); err == nil && !strings.HasPrefix(r, "..") {
		parts := strings.SplitN(r, string(filepath.Separator), 2)
		return &maitrev1.Location{NodeId: parts[0]}
	}
	return nil
}

// Usage returns the size of a tree; the first call starts the walk and
// reports in_progress, later calls return the cached answer (a minute).
func (m *Manager) Usage(ctx context.Context, sc *maitrev1.Scope, path string) (*maitrev1.UsageResponse, error) {
	base, err := m.base(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := rel(path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(base, r)
	m.mu.Lock()
	u := m.usage[dir]
	if u != nil && (!u.done || time.Since(u.at) < time.Minute) {
		m.mu.Unlock()
		return &maitrev1.UsageResponse{Bytes: u.bytes, Files: u.files, InProgress: !u.done}, nil
	}
	u = &usageEntry{at: time.Now()}
	m.usage[dir] = u
	m.mu.Unlock()
	go func() {
		bytes, files := walk(dir)
		m.mu.Lock()
		u.bytes, u.files, u.done, u.at = bytes, files, true, time.Now()
		m.mu.Unlock()
	}()
	return &maitrev1.UsageResponse{InProgress: true}, nil
}

func walk(dir string) (bytes, files uint64) {
	bytes, files, _ = walkCtx(context.Background(), dir, nil)
	return bytes, files
}

// walkEach, when set by a test, runs at every entry of walkCtx.
var walkEach func()

// walkCtx counts a tree's files and bytes, telling progress as it goes and
// stopping with ctx's error when ctx ends: a Docker folder of a million
// small files takes minutes to count on a cold disk, and a cancel must not
// wait for that (decision 278).
func walkCtx(ctx context.Context, dir string, progress func(bytes, files uint64)) (bytes, files uint64, err error) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if walkEach != nil {
			walkEach()
		}
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			bytes += uint64(info.Size())
			files++
			if progress != nil {
				progress(bytes, files)
			}
		}
		return nil
	})
	return bytes, files, ctx.Err()
}

// count sets a job's total from its source, reporting as it goes.
func (m *Manager) count(ctx context.Context, j *job, src string, info fs.FileInfo) (bytes, files uint64, err error) {
	if !info.IsDir() {
		j.advance(phaseCounting, 1, uint64(info.Size()))
		return uint64(info.Size()), 1, nil
	}
	bytes, files, err = walkCtx(ctx, src, func(b, f uint64) {
		j.note("Counting", b, f, false)
		j.advance(phaseCounting, f, b)
	})
	j.note("", 0, 0, true)
	return bytes, files, err
}

// Move queues a move and returns its job.
func (m *Manager) Move(ctx context.Context, req *maitrev1.MoveRequest) (*maitrev1.Job, error) {
	return m.MoveThen(ctx, req, nil)
}

// MoveThen queues a move and runs done when it has finished (nil, the
// error, or context.Canceled). Used by Service volume moves.
func (m *Manager) MoveThen(ctx context.Context, req *maitrev1.MoveRequest, done func(error)) (*maitrev1.Job, error) {
	if _, err := rel(req.GetPath()); err != nil {
		return nil, err
	}
	if req.GetPath() == "" || req.GetPath() == "/" {
		return nil, errors.New("pick a file or folder, not the top")
	}
	if req.GetToSpace() == "" {
		return nil, errors.New("a destination Space is required")
	}
	if req.GetToPath() == "" {
		req.ToPath = req.GetPath()
	}
	if _, err := rel(req.GetToPath()); err != nil {
		return nil, err
	}
	for _, p := range []string{req.GetPath(), req.GetToPath()} {
		if part := reservedIn(p); part != "" {
			return nil, fmt.Errorf("%q is a name Maître keeps for itself", part)
		}
	}
	spaces, err := storage.Spaces(ctx, m.st)
	if err != nil {
		return nil, err
	}
	var dest *maitrev1.Space
	for _, b := range spaces {
		if b.GetSpaceId() == req.GetToSpace() {
			dest = b
		}
	}
	if dest == nil {
		return nil, fmt.Errorf("no Space %s", req.GetToSpace())
	}
	if req.GetToDriveId() != "" {
		var rec maitrev1.DriveRecord
		if _, err := m.st.Get(ctx, storage.KindDrive, req.GetToDriveId(), &rec); err != nil {
			return nil, fmt.Errorf("no Drive %s", req.GetToDriveId())
		}
		member := false
		for _, id := range storage.SpacesOf(&rec, spaces) {
			member = member || id == req.GetToSpace()
		}
		if !member {
			return nil, fmt.Errorf("Drive %s does not serve Space %s", rec.GetName(), dest.GetName())
		}
		req.ToNodeId = rec.GetNodeId()
	}
	j := &job{pb: &maitrev1.Job{State: "queued", Request: req}, done: done, keepOwner: done != nil, drives: moveDrives(req, m.self)}
	if req.GetFromNodeId() == "" {
		// Our own source: it must resolve here.
		base, err := m.base(ctx, req.GetFrom())
		if err != nil {
			return nil, err
		}
		// Refused somewhere in the source, the job gives it its Space's
		// owner and goes again (decision 334); a Drive's own files, which
		// have none, take the destination's, as they do once moved.
		if done == nil {
			id := m.ownerOf(req.GetFrom().GetSpaceId())
			if req.GetFrom().GetSpaceId() == "" {
				id = m.ownerOf(req.GetToSpace())
			}
			j.restore = m.restorer(m.mediaOf(ctx, req.GetFrom().GetDriveId(), req.GetFrom().GetSpaceId()), id, base, "", filepath.Join(base, req.GetPath()))
		}
	} else if req.GetFrom().GetSpaceId() == "" {
		return nil, errors.New("a move from another Node must come from a Space")
	}
	if req.GetToNodeId() != "" && req.GetToNodeId() != m.self && req.GetFrom().GetDriveId() != "" {
		return nil, errors.New("files on a Drive move to a Space on this Node first; then anywhere")
	}
	return m.enqueue(j), nil
}

// CheckPeerMove limits a move another Node hands us (decision 189): it
// must pull from that Node's own Pool, into this Node, between Spaces that
// span Nodes, whose files the Node already reaches over NFS. So a
// compromised Node cannot use moves to read or plant files in Spaces it
// does not share, such as a Service's private data.
func (m *Manager) CheckPeerMove(ctx context.Context, caller string, req *maitrev1.MoveRequest) error {
	if req.GetFromNodeId() != caller {
		return errors.New("a Node may only move files from its own Pool")
	}
	if to := req.GetToNodeId(); to != "" && to != m.self {
		return errors.New("a Node may only move files to this Node")
	}
	spaces, err := storage.Spaces(ctx, m.st)
	if err != nil {
		return err
	}
	spans := map[string]bool{}
	for _, b := range spaces {
		spans[b.GetSpaceId()] = b.GetSpanNodes()
	}
	if !spans[req.GetFrom().GetSpaceId()] || !spans[req.GetToSpace()] {
		return errors.New("a Node may only move files between Spaces that span Nodes")
	}
	return nil
}

// enqueue gives j an id and queues it behind the other jobs.
func (m *Manager) enqueue(j *job) *maitrev1.Job {
	m.mu.Lock()
	m.seq++
	j.pb.JobId = fmt.Sprintf("job-%d-%d", time.Now().Unix(), m.seq)
	m.jobs[j.pb.JobId] = j
	m.order = append(m.order, j.pb.JobId)
	full := len(m.pending) >= 64
	if !full {
		m.pending = append(m.pending, j)
	}
	m.mu.Unlock()
	if full {
		m.setState(j, "failed", "too many queued jobs")
	} else {
		m.signal()
	}
	return m.snapshot(j)
}

// Jobs lists every job, newest last.
func (m *Manager) Jobs() []*maitrev1.Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*maitrev1.Job
	for _, id := range m.order {
		out = append(out, m.snapshot(m.jobs[id]))
	}
	return out
}

// Cancel stops a queued or running job.
func (m *Manager) Cancel(id string) error {
	m.mu.Lock()
	j := m.jobs[id]
	c := m.cancel[id]
	m.mu.Unlock()
	if j == nil {
		return errors.New("no such job")
	}
	j.mu.Lock()
	state := j.pb.State
	j.mu.Unlock()
	if state == "queued" {
		m.setState(j, "cancelled", "")
		return nil
	}
	if c != nil {
		c()
	}
	return nil
}

func (m *Manager) snapshot(j *job) *maitrev1.Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.pb.State == "running" {
		j.publish(time.Now())
	}
	return proto.Clone(j.pb).(*maitrev1.Job)
}

func (m *Manager) setState(j *job, state, msg string) {
	j.mu.Lock()
	j.pb.State, j.pb.Message = state, msg
	if state == "running" {
		j.pb.StartedUnixMs = time.Now().UnixMilli()
	} else if state != "queued" {
		j.pb.FinishedUnixMs = time.Now().UnixMilli()
	}
	j.mu.Unlock()
}

// execute performs one move.
func (m *Manager) execute(parent context.Context, j *job) {
	j.mu.Lock()
	if j.pb.State != "queued" {
		j.mu.Unlock()
		return
	}
	req := j.pb.Request
	j.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	m.cancel[j.pb.JobId] = cancel
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		delete(m.cancel, j.pb.JobId)
		m.mu.Unlock()
	}()
	m.setState(j, "running", "")
	once := func() error {
		if j.run != nil {
			return owner.As(j.owner, func() error { return j.run(ctx, j) })
		}
		return m.move(ctx, j, req)
	}
	err := once()
	// Decision 334: the job acts as the Space's owner (189), and a Space's
	// shared files are meant to be the owner's (173); where they are not (a
	// container made them, an old system left them), the Node gives them
	// the owner and tries once more.
	restored := false
	if errors.Is(err, fs.ErrPermission) && ctx.Err() == nil && j.restore != nil {
		m.log.Info("job refused the Space's owner; giving the owner and trying again", "job", j.pb.JobId, "kind", j.pb.Kind, "err", err)
		if rerr := j.restore(j); rerr != nil {
			m.log.Warn("giving the Space's owner", "job", j.pb.JobId, "err", rerr)
		}
		restored = true
		// The second run plans its own steps (decision 331); a job with
		// none (zip, unzip) shows its bytes alone, as it did the first time.
		j.planPhases(hdd)
		err = once()
	}
	untouched := "; the source is untouched"
	if j.run != nil {
		untouched = "; the originals are untouched"
	}
	switch {
	case err == nil:
		m.setState(j, "done", "")
	case ctx.Err() != nil:
		m.setState(j, "cancelled", "stopped"+untouched+", a partial result may remain")
		err = context.Canceled
	default:
		msg := err.Error()
		if errors.Is(err, fs.ErrPermission) {
			// Decision 189: the file manager acts as the Space's owner.
			if restored {
				msg += " (still refused after the Space's owner was given what it could be; a Service's container may own it)"
			} else {
				msg += " (the Space's owner may not change this; a Service's container may own it)"
			}
		}
		m.setState(j, "failed", msg+untouched)
		m.log.Warn("job failed", "job", j.pb.JobId, "kind", j.pb.Kind, "err", err)
	}
	if j.done != nil {
		j.done(err)
	}
}

func (m *Manager) move(ctx context.Context, j *job, req *maitrev1.MoveRequest) error {
	if req.GetToNodeId() != "" && req.GetToNodeId() != m.self {
		return m.forward(ctx, j, req)
	}
	// Source.
	var src string
	if req.GetFromNodeId() != "" && req.GetFromNodeId() != m.self {
		if m.PeerAddr == nil {
			return errors.New("no peers")
		}
		if m.PeerAddr(req.GetFromNodeId()) == "" {
			return fmt.Errorf("no address for Node %s", req.GetFromNodeId())
		}
		dir, err := storage.MountRemotePool(ctx, m.run, req.GetFromNodeId(), req.GetFrom().GetSpaceId())
		if err != nil {
			return fmt.Errorf("reach the source Pool: %w", err)
		}
		src = filepath.Join(dir, req.GetPath())
	} else {
		base, err := m.base(ctx, req.GetFrom())
		if err != nil {
			return err
		}
		src = filepath.Join(base, req.GetPath())
	}
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	// Destination.
	var dstBase string
	if req.GetToDriveId() != "" {
		dstBase = filepath.Join(m.Mounts, req.GetToDriveId(), req.GetToSpace())
		if !isMounted(filepath.Join(m.Mounts, req.GetToDriveId())) {
			return errors.New("the destination Drive is not mounted")
		}
	} else {
		dstBase = filepath.Join(m.Pools, req.GetToSpace())
		if !isMounted(dstBase) {
			return fmt.Errorf("Space %s has no Pool on this Node", req.GetToSpace())
		}
		// A Service's own folders (.Services/…) land on this Node's own
		// Drives of the Space (decisions 207, 208), where its container
		// mounts them: through the full Pool of a Space that spans Nodes
		// the copy could land on a peer's Drive over NFS, where root is
		// squashed (the move failed) and the container would not see it.
		if own := filepath.Join(pool.SharedDir, req.GetToSpace()); strings.HasPrefix(req.GetToPath(), layout.ServicesDir+"/") && isMounted(own) {
			dstBase = own
		} else if d := req.GetFrom().GetDriveId(); d != "" && req.GetFromNodeId() == "" && m.driveHolds(ctx, d, req.GetToSpace()) {
			// Decision 277: files already on a Drive of the Space go into
			// its folder on that Drive, which is where the Pool shows them
			// either way, so the move below is a rename.
			dstBase = filepath.Join(m.Mounts, d, req.GetToSpace())
		}
	}
	// Decision 277: from a Drive's own files into a Space on the same Drive
	// (named, or the Space's folder there chosen above) is one filesystem.
	sameDrive := req.GetFromNodeId() == "" && req.GetFrom().GetDriveId() != "" && strings.HasPrefix(dstBase, filepath.Join(m.Mounts, req.GetFrom().GetDriveId())+"/")
	dst := filepath.Join(dstBase, req.GetToPath())
	if same, _ := samePath(src, dst); same {
		return errors.New("source and destination are the same place")
	}
	if strings.HasPrefix(dst+"/", src+"/") {
		return errors.New("cannot move a folder into itself")
	}
	// Decision 189: a person's move writes as the destination Space's
	// owner and removes as the source's; a Service's own volume (keepOwner)
	// moves as root, keeping the owners its container gave its files.
	srcOwner, dstOwner := m.ownerOf(req.GetFrom().GetSpaceId()), m.ownerOf(req.GetToSpace())
	if j.keepOwner {
		srcOwner, dstOwner = 0, 0
	}
	if err := owner.As(dstOwner, func() error { return m.mkdirs(dstBase, filepath.Dir(req.GetToPath())) }); err != nil {
		return err
	}
	// Between folders of one Space on this Node, or from a Drive's own
	// files into the Space's folder on that Drive, to a name not taken: a
	// rename, instant when mergerfs keeps it on one Drive. EXDEV (the Pool
	// would have to cross Drives) falls back to the copy. The rename comes
	// before any count of the tree (decision 278): the count is only for
	// the job's figures, and a rename needs none to be instant.
	sameSpace := req.GetFromNodeId() == "" && req.GetToDriveId() == "" && req.GetFrom().GetSpaceId() != "" && req.GetFrom().GetSpaceId() == req.GetToSpace()
	if sameSpace || sameDrive {
		if _, err := os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
			err := owner.As(srcOwner, func() error { return os.Rename(src, dst) })
			if err == nil {
				if sameDrive && !j.keepOwner {
					j.planPhases(m.moveMedia(ctx, req), phaseOwning)
					m.ownTreeProgress(dst, j) // the Space's owner takes them (decision 173)
				}
				// Moved; the count that follows is for the figures alone,
				// so a cancel now ends it with the move still done.
				bytes, _, _ := m.count(ctx, j, dst, info)
				j.mu.Lock()
				j.pb.BytesTotal, j.pb.BytesDone = bytes, bytes
				j.mu.Unlock()
				return nil
			}
			if !errors.Is(err, syscall.EXDEV) {
				return err
			}
		}
	}
	// Everything else copies: across Drives, Spaces or Nodes. Its steps
	// (decision 331): count, copy, check, give the files the Space's owner
	// when the Space changes, remove the original unless the Node that
	// handed this move over removes its own.
	owning := !j.keepOwner && req.GetFrom().GetSpaceId() != req.GetToSpace()
	pulled := req.GetFromNodeId() != "" && req.GetFromNodeId() != m.self
	steps := []string{phaseCounting, phaseCopying, phaseVerifying}
	if owning {
		steps = append(steps, phaseOwning)
	}
	if !pulled {
		steps = append(steps, phaseRemoving)
	}
	j.planPhases(m.moveMedia(ctx, req), steps...)
	j.begin(phaseCounting)
	bytes, files, err := m.count(ctx, j, src, info)
	if err != nil {
		return err
	}
	j.finish(phaseCounting)
	j.sized(files, bytes)
	j.mu.Lock()
	j.pb.BytesTotal = bytes
	j.mu.Unlock()
	if err := m.rsync(ctx, j, src, dst, info.IsDir(), dstOwner, srcOwner); err != nil {
		return err
	}
	if owning {
		m.ownTreeProgress(dst, j)
	}
	if pulled {
		return nil // the forwarding Node removes its own source
	}
	// Copied and checked; remove the source. Through a Pool, removal takes
	// every branch's copy.
	return m.removeOriginal(j, src, srcOwner)
}

func samePath(a, b string) (bool, error) {
	ia, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false, nil
	}
	return os.SameFile(ia, ib), nil
}

var (
	progressRe = regexp.MustCompile(`^\s*([\d,]+)\s+\d+%`)
	// rsync's count of entries left to check of all it found:
	// "xfr#12, to-chk=88/100".
	checkedRe = regexp.MustCompile(`(?:ir|to)-chk=(\d+)/(\d+)`)
)

// rsync copies src to dst with progress, then checks the copy (verify).
// It runs as as (owner.Credential, on Linux), root for 0, with the group
// of from (the source Space's owner, decision 334) so it reads what that
// owner shares with its group; new files take the destination's group
// from its setgid folders either way.
func (m *Manager) rsync(ctx context.Context, j *job, src, dst string, dir bool, as, from uint32) error {
	s, d := src, dst
	if dir {
		s, d = src+"/", dst+"/"
	}
	j.begin(phaseCopying)
	j.mu.Lock()
	var files uint64
	if p := j.phases.find(phaseCopying); p != nil {
		files = p.FilesTotal
	}
	j.mu.Unlock()
	run := func() error {
		args := []string{"-a", "--info=progress2", "--no-inc-recursive", s, d}
		cmd := exec.CommandContext(ctx, m.Rsync, args...)
		cmd.SysProcAttr = sysProcAttr(as, from)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		// What went wrong, if anything: "exit status 23" alone said
		// nothing (decision 334).
		var stderr tail
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			return err
		}
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		sc.Split(scanLinesOrCR)
		for sc.Scan() {
			line := sc.Text()
			if mm := progressRe.FindStringSubmatch(line); mm != nil {
				n, _ := strconv.ParseUint(strings.ReplaceAll(mm[1], ",", ""), 10, 64)
				// Entries checked, as a share of the files counted
				// (rsync counts folders too).
				var done uint64
				if c := checkedRe.FindStringSubmatch(line); c != nil {
					left, _ := strconv.ParseUint(c[1], 10, 64)
					all, _ := strconv.ParseUint(c[2], 10, 64)
					if all > 0 && left <= all {
						done = files * (all - left) / all
					}
				}
				j.mu.Lock()
				j.pb.BytesDone = n
				j.mu.Unlock()
				j.advance(phaseCopying, done, n)
			} else if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "sending") && !strings.HasPrefix(t, "sent ") && !strings.HasPrefix(t, "total ") {
				j.mu.Lock()
				j.pb.Current = t
				j.mu.Unlock()
			}
		}
		if err := cmd.Wait(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return stderr.explain(err)
		}
		return nil
	}
	if err := run(); err != nil {
		return err
	}
	j.finish(phaseCopying)
	j.mu.Lock()
	j.pb.BytesDone, j.pb.Current = j.pb.BytesTotal, ""
	j.mu.Unlock()
	// Check the copy before the original goes (decision 331).
	j.begin(phaseVerifying)
	if err := m.verify(ctx, j, src, dst, as, from); err != nil {
		return err
	}
	j.finish(phaseVerifying)
	j.mu.Lock()
	j.pb.Current = ""
	j.mu.Unlock()
	return nil
}

// scanLinesOrCR splits on \n or \r: rsync redraws progress with \r.
func scanLinesOrCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// forward hands a move to the destination Node: it pulls from our Pool
// over NFS; when its job finishes, we remove the source.
func (m *Manager) forward(ctx context.Context, j *job, req *maitrev1.MoveRequest) error {
	if m.PeerAddr == nil || m.PeerHTTP == nil {
		return errors.New("no peers")
	}
	addr := m.PeerAddr(req.GetToNodeId())
	if addr == "" {
		return fmt.Errorf("no address for Node %s", req.GetToNodeId())
	}
	base, err := m.base(ctx, req.GetFrom())
	if err != nil {
		return err
	}
	src := filepath.Join(base, req.GetPath())
	if _, err := os.Lstat(src); err != nil {
		return err
	}
	c := maitrev1connect.NewFilesServiceClient(connect.NewClient(connecthttp.NewTransport(m.PeerHTTP(), "https://"+addr)))
	fwd := &maitrev1.MoveRequest{From: req.GetFrom(), Path: req.GetPath(), ToSpace: req.GetToSpace(), ToPath: req.GetToPath(), ToNodeId: req.GetToNodeId(), ToDriveId: req.GetToDriveId(), FromNodeId: m.self}
	res, err := c.Move(ctx, fwd)
	if err != nil {
		return fmt.Errorf("ask %s: %w", req.GetToNodeId(), err)
	}
	remote := res.GetJobId()
	// The other Node counts, copies and checks; this one removes.
	j.planPhases(m.mediaOf(ctx, req.GetFrom().GetDriveId(), req.GetFrom().GetSpaceId()), phaseRemoving)
	for {
		select {
		case <-ctx.Done():
			_, _ = c.CancelJob(context.Background(), &maitrev1.CancelJobRequest{JobId: remote})
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
		lr, err := c.ListJobs(ctx, &maitrev1.ListJobsRequest{})
		if err != nil {
			continue
		}
		for _, rj := range lr.GetJobs() {
			if rj.GetJobId() != remote {
				continue
			}
			j.mu.Lock()
			j.pb.BytesDone, j.pb.BytesTotal, j.pb.Current = rj.GetBytesDone(), rj.GetBytesTotal(), rj.GetCurrent()
			j.mu.Unlock()
			j.mirror(rj.GetPhases())
			switch rj.GetState() {
			case "done":
				return m.removeOriginal(j, src, m.ownerOf(req.GetFrom().GetSpaceId()))
			case "failed", "cancelled":
				err := fmt.Errorf("%s: %s", req.GetToNodeId(), rj.GetMessage())
				if strings.Contains(strings.ToLower(rj.GetMessage()), "permission denied") {
					// The peer read our Pool as the Space's owner and was
					// refused: our files to give the owner (decision 334).
					return &permError{err}
				}
				return err
			}
		}
	}
}
