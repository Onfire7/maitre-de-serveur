package nodeservice

import (
	"context"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"connectrpc.com/connect/v2"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
	"github.com/Onfire7/maitre-de-serveur/server/internal/services"
)

// logSources are the journals the Console may read (decision 187): only
// these, never an arbitrary unit. Services are added per Node; a Service of
// several components is listed whole (every component's journal, interleaved)
// and once per component, as "service:<name>/<component>".
//
// The "-prev" pair reads the boot before this one, which is the only boot
// worth reading after a Node comes back from a crash: a panic writes its
// last words to the screen nobody was watching, and everything that led up
// to it is in a journal that "-b" stops just short of. They are separate
// sources rather than a field on the request so that a Node too old to
// have them simply does not list them, and asking anyway is answered
// "no log source" instead of quietly returning this boot instead.
//
// "selinux" is the kernel's journal narrowed to what SELinux refused. A
// Node runs no audit daemon, so it has no audit log and no ausearch, and
// the kernel's journal is the only place a denial is written (issue 30).
// A denial is the first thing to look for when a container cannot start or
// a device cannot be used, and it is lost among the kernel's other lines.
var logSources = []struct {
	id, label string
	args      []string
}{
	{"agent", "Maître agent", []string{"-u", "maitre-agent.service"}},
	{"pool", "Storage pool", []string{"-u", "maitre-pool.service"}},
	{"caddy", "Web routes (Caddy)", []string{"-u", "caddy.service"}},
	{"health", "Boot health checks", []string{"-u", "greenboot-healthcheck.service"}},
	{"panic", "Last kernel panic", []string{"-u", "maitre-panic.service"}},
	{"kernel", "Kernel", []string{"-k", "-b"}},
	{"kernel-prev", "Kernel, previous boot", []string{"-k", "-b", "-1"}},
	{"selinux", "SELinux denials", []string{"-k", "-b", "-g", denied}},
	{"selinux-prev", "SELinux denials, previous boot", []string{"-k", "-b", "-1", "-g", denied}},
	{"system", "Everything since boot", []string{"-b"}},
	{"system-prev", "Everything, previous boot", []string{"-b", "-1"}},
}

// denied matches the kernel's line for an SELinux denial, "avc:  denied".
const denied = "avc: +denied"

// Journal runs journalctl; swapped in tests.
var Journal = func(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "journalctl", args...).CombinedOutput()
	return string(out), err
}

// GetNodeLogs implements NodeService (decision 187).
func (s *Service) GetNodeLogs(ctx context.Context, req *maitrev1.GetNodeLogsRequest) (*maitrev1.GetNodeLogsResponse, error) {
	res := &maitrev1.GetNodeLogsResponse{}
	args := map[string][]string{}
	for _, l := range logSources {
		res.Sources = append(res.Sources, &maitrev1.LogSource{Id: l.id, Label: l.label})
		args[l.id] = l.args
	}
	if s.Services != nil {
		for _, st := range s.Services(ctx) {
			name := st.GetSpec().GetName()
			id := "service:" + name
			res.Sources = append(res.Sources, &maitrev1.LogSource{Id: id, Label: name})
			args[id] = unitArgs(st.GetSpec(), "")
			for _, c := range st.GetSpec().GetComponents() {
				cid := id + "/" + c.GetName()
				res.Sources = append(res.Sources, &maitrev1.LogSource{Id: cid, Label: name + ": " + c.GetName()})
				args[cid] = unitArgs(st.GetSpec(), c.GetName())
			}
		}
	}
	src := req.GetSource()
	if src == "" {
		src = "agent"
	}
	a, ok := args[src]
	if !ok {
		return nil, connect.Errorf(connect.CodeNotFound, "no log source %q on this Node", src)
	}
	n := req.GetLines()
	if n == 0 {
		n = 300
	}
	if n > 5000 {
		n = 5000
	}
	// With a pattern journalctl counts -n from the newest line and prints
	// newest first, and it fails when nothing matches. Neither is how the
	// other sources read: the order is asked for outright and turned back
	// below, and no denials is an empty log, not a failure.
	grep := slices.Contains(a, "-g")
	if grep {
		a = append(append([]string{}, a...), "-r")
	}
	out, err := Journal(ctx, append(append([]string{}, a...), "-n", strconv.Itoa(int(n)), "--no-pager", "-o", "short-iso")...)
	if err != nil && grep && noEntries(out) {
		return res, nil
	}
	if err != nil {
		// A Node that has only ever booted once has no previous boot, and
		// never will have that one: NotFound, not Unavailable, which would
		// invite the Console to keep asking.
		code := connect.CodeUnavailable
		if slices.Contains(a, "-1") {
			code = connect.CodeNotFound
		}
		return nil, connect.Errorf(code, "journalctl: %v: %s", err, strings.TrimSpace(out))
	}
	out = strings.TrimRight(out, "\n")
	if out != "" && !noEntries(out) {
		res.Lines = strings.Split(out, "\n")
		if grep {
			slices.Reverse(res.Lines)
		}
	}
	return res, nil
}

// noEntries reports whether journalctl found nothing to print.
func noEntries(out string) bool {
	out = strings.TrimSpace(out)
	return out == "" || out == "-- No entries --"
}

// unitArgs is journalctl's -u flags for a Service, or one of its components.
func unitArgs(spec *maitrev1.ServiceSpec, component string) []string {
	units, _ := services.LogUnits(spec, component)
	var a []string
	for _, u := range units {
		a = append(a, "-u", u)
	}
	return a
}
