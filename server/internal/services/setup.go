package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"google.golang.org/protobuf/proto"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
)

// Setup (ADR 0010) is the part of a Service a person changes beyond its
// install form: its network choice, reach from the Fleet's other Nodes,
// fixed address, Pages and container-option overrides. The Console shows
// the rendered units first (PreviewSetup), then applies (SetSetup).

// Preview is what PreviewSetup answers.
type Preview struct {
	Units     map[string]unit
	Protected []ProtectedOption
	Restarts  []string
	// Plan narrows Restarts for this Service (decision 337).
	Plan RestartPlan
}

// RestartPlan is what applying a Setup restarts of the Service itself
// (decision 337): a container restarts only when the unit it was started
// from changes.
type RestartPlan struct {
	// The whole Service, as before this: its one container's unit changed,
	// or something its containers share did.
	Whole bool
	// Otherwise these components alone, in the Service's order; none when
	// no unit changes.
	Components []string
}

// restartPlan compares the units spec renders to, set, with the ones on
// this Node. Those are what its containers were started from: every path
// that writes units restarts what runs from them. A Service of several
// containers restarts only those whose own unit differs, and the ones that
// require them (a component's after:), which systemd restarts with them.
// Anything else that differs is shared by all of them (the network, the
// target, the unit that empties temporary volumes) and restarts the whole
// Service, as does joining or leaving a Tunnel and any change on one,
// whose restart takes the Service with it.
func (m *Manager) restartPlan(cur, spec *maitrev1.ServiceSpec, set map[string]string) RestartPlan {
	if cur.GetNetworkKind() != spec.GetNetworkKind() || cur.GetNetworkTarget() != spec.GetNetworkTarget() || spec.GetNetworkKind() == NetworkTunnel {
		return RestartPlan{Whole: true}
	}
	comps := components(spec)
	byUnit := map[string]string{}
	for _, c := range comps {
		byUnit[unitBase(spec.GetName(), c)+".container"] = c.Name
	}
	changed := map[string]bool{}
	for name, body := range set {
		if on, err := os.ReadFile(m.unitPath(name)); err == nil && string(on) == body {
			continue
		}
		c, ok := byUnit[name]
		if !ok || !isMulti(spec) {
			return RestartPlan{Whole: true}
		}
		changed[c] = true
	}
	for grew := true; grew; {
		grew = false
		for _, c := range comps {
			for _, dep := range c.After {
				if changed[dep] && !changed[c.Name] {
					changed[c.Name], grew = true, true
				}
			}
		}
	}
	var out RestartPlan
	for _, c := range comps {
		if changed[c.Name] {
			out.Components = append(out.Components, c.Name)
		}
	}
	return out
}

// Names are the preview's unit names, containers first, then the rest
// alphabetically.
func (p *Preview) Names() []string {
	var out []string
	for name := range p.Units {
		out = append(out, name)
	}
	sort.Slice(out, func(i, j int) bool {
		ci, cj := strings.HasSuffix(out[i], ".container"), strings.HasSuffix(out[j], ".container")
		if ci != cj {
			return ci
		}
		return out[i] < out[j]
	})
	return out
}

// withSetup is spec with setup's fields replaced, the rest untouched.
func withSetup(spec *maitrev1.ServiceSpec, setup *maitrev1.Setup) *maitrev1.ServiceSpec {
	out := proto.Clone(spec).(*maitrev1.ServiceSpec)
	if setup == nil {
		return out
	}
	out.NetworkKind, out.NetworkTarget = setup.GetNetworkKind(), setup.GetNetworkTarget()
	out.FleetReach, out.Ports = setup.GetFleetReach(), append([]string(nil), setup.GetPorts()...)
	out.Address = setup.GetAddress()
	out.NetworkInternal = setup.GetNetworkInternal()
	out.Shells = nil
	for _, sh := range setup.GetShells() {
		if len(sh.GetArgv()) > 0 {
			out.Shells = append(out.Shells, proto.Clone(sh).(*maitrev1.ContainerShell))
		}
	}
	out.Overrides = nil
	for _, o := range setup.GetOverrides() {
		out.Overrides = append(out.Overrides, proto.Clone(o).(*maitrev1.UnitOverride))
	}
	// Pages keep the loopback ports they had; new ones get theirs below.
	had := map[string]uint32{}
	for _, p := range pagesOf(spec) {
		had[p.GetName()] = p.GetHostPort()
	}
	out.Pages = nil
	for _, p := range setup.GetPages() {
		np := proto.Clone(p).(*maitrev1.ServicePage)
		np.HostPort = had[np.GetName()]
		out.Pages = append(out.Pages, np)
	}
	normalizePages(out)
	return out
}

// checkSetup validates a Service with a Setup applied, on this Node, and
// gives its Pages their loopback ports.
func (m *Manager) checkSetup(ctx context.Context, spec *maitrev1.ServiceSpec) error {
	if err := validatePages(spec); err != nil {
		return err
	}
	if err := validateOverrides(spec); err != nil {
		return err
	}
	if err := validateShells(spec); err != nil {
		return err
	}
	liftLANAddress(spec)
	if err := m.validateNetwork(ctx, spec); err != nil {
		return err
	}
	if spec.GetAddress() == "" {
		addr, err := m.allocateAddress(ctx)
		if err != nil {
			return err
		}
		spec.Address = addr
	} else if err := m.checkAddress(ctx, spec.GetName(), spec.GetAddress()); err != nil {
		return err
	}
	if spec.GetNetworkInternal() && !isMulti(spec) {
		return fmt.Errorf("%s has no network of its own to make internal", spec.GetName())
	}
	for _, p := range spec.GetPages() {
		if p.GetExposure() != "" {
			host, more, err := m.checkExposure(ctx, p.GetName(), spec, p.GetExposure(), p.GetPublicHost(), p.GetMorePublicHosts())
			if err != nil {
				return fmt.Errorf("page %s: %w", p.GetName(), err)
			}
			p.PublicHost, p.MorePublicHosts = host, more
		}
	}
	return m.assignHostPorts(ctx, spec)
}

// validateShells checks the shells set for Terminals (ADR 0011): each an
// absolute program, for a container the Service has.
func validateShells(spec *maitrev1.ServiceSpec) error {
	for _, sh := range spec.GetShells() {
		if !strings.HasPrefix(sh.GetArgv()[0], "/") {
			return fmt.Errorf("a Terminal's shell is an absolute path, such as /bin/bash; not %q", sh.GetArgv()[0])
		}
		found := sh.GetComponent() == "" && !isMulti(spec)
		for _, c := range spec.GetComponents() {
			found = found || c.GetName() == sh.GetComponent()
		}
		if !found {
			return fmt.Errorf("%s has no container named %q for a shell", spec.GetName(), sh.GetComponent())
		}
	}
	return nil
}

// restartsFor lists the Services that restart when spec replaces cur:
// itself, the Tunnel it joins or leaves, and the Services on those.
func (m *Manager) restartsFor(ctx context.Context, cur, spec *maitrev1.ServiceSpec) []string {
	seen := map[string]bool{spec.GetName(): true}
	out := []string{spec.GetName()}
	for _, t := range []string{cur.GetNetworkTarget(), spec.GetNetworkTarget()} {
		if t == "" || seen[t] {
			continue
		}
		var ts maitrev1.ServiceSpec
		if _, err := m.store.Get(ctx, KindService, t, &ts); err != nil || !ts.GetTunnel() {
			continue
		}
		seen[t] = true
		out = append(out, t)
		for _, d := range m.dependants(ctx, t) {
			if d.GetNetworkKind() == NetworkTunnel && !seen[d.GetName()] {
				seen[d.GetName()] = true
				out = append(out, d.GetName())
			}
		}
	}
	if spec.GetTunnel() {
		for _, d := range m.dependants(ctx, spec.GetName()) {
			if d.GetNetworkKind() == NetworkTunnel && !seen[d.GetName()] {
				seen[d.GetName()] = true
				out = append(out, d.GetName())
			}
		}
	}
	sort.Strings(out[1:])
	return out
}

// PreviewSetup renders a Service as SetSetup would leave it, without
// changing anything; a nil setup renders it as it is.
func (m *Manager) PreviewSetup(ctx context.Context, name string, setup *maitrev1.Setup) (*Preview, error) {
	var cur maitrev1.ServiceSpec
	if _, err := m.store.Get(ctx, KindService, name, &cur); err != nil {
		return nil, ErrNotFound
	}
	spec := withSetup(&cur, setup)
	if setup != nil {
		if err := m.checkSetup(ctx, spec); err != nil {
			return nil, err
		}
	}
	vols, extra, err := m.layout(ctx, spec)
	if err != nil {
		return nil, err
	}
	out := &Preview{}
	if out.Protected, err = protectedOptions(spec, vols, extra, m.planNetwork(ctx, spec), managedDirs(vols, extra)); err != nil {
		return nil, err
	}
	if out.Units, err = m.renderAnnotated(ctx, spec, vols, extra); err != nil {
		return nil, err
	}
	if setup != nil {
		out.Restarts = m.restartsFor(ctx, &cur, spec)
		set := make(map[string]string, len(out.Units))
		for name, u := range out.Units {
			set[name] = u.String()
		}
		out.Plan = m.restartPlan(&cur, spec, set)
	}
	return out, nil
}

// SetSetup replaces a Service's Setup: saved, applied, and what the change
// touches restarted (restartPlan), with the Tunnel it joins or leaves.
func (m *Manager) SetSetup(ctx context.Context, name string, setup *maitrev1.Setup) (*maitrev1.ServiceStatus, error) {
	if setup == nil {
		return nil, errors.New("no setup")
	}
	var cur maitrev1.ServiceSpec
	if _, err := m.store.Get(ctx, KindService, name, &cur); err != nil {
		return nil, ErrNotFound
	}
	if cur.GetNodeId() != "" && cur.GetNodeId() != m.store.NodeID() {
		return nil, fmt.Errorf("%s runs on another Node; ask that one", name)
	}
	spec := withSetup(&cur, setup)
	if cur.GetTunnel() && spec.GetNetworkKind() != NetworkOwn {
		return nil, fmt.Errorf("%s is a Tunnel; it stays on its own network", name)
	}
	if err := m.checkSetup(ctx, spec); err != nil {
		return nil, err
	}
	// Before the units are written: what differs from the ones there now.
	plan := RestartPlan{Whole: true}
	if vols, extra, err := m.layout(ctx, spec); err == nil {
		if set, err := m.renderUnits(ctx, spec, vols, extra); err == nil {
			plan = m.restartPlan(&cur, spec, set)
		}
	}
	if err := m.apply(ctx, spec); err != nil {
		return nil, err
	}
	if _, err := m.store.Put(ctx, KindService, name, spec, false); err != nil {
		return nil, err
	}
	// The Tunnels it leaves and joins publish for it no longer and from
	// now on; restarting a Tunnel restarts the Services on it.
	for _, t := range []string{cur.GetNetworkTarget(), spec.GetNetworkTarget()} {
		if t == "" {
			continue
		}
		if err := m.reapplyTunnel(ctx, t); err != nil {
			return nil, err
		}
	}
	if units := restartUnits(spec, plan); len(units) > 0 {
		if _, err := m.run.Run(ctx, "systemctl", append([]string{"try-restart", "--no-block"}, units...)...); err != nil {
			return nil, err
		}
	}
	if m.OnExposure != nil {
		m.OnExposure()
	}
	return m.Status(ctx, spec)
}

// restartUnits are the systemd units a plan restarts: the Service's
// lifecycle unit, or the units of the components it names.
func restartUnits(spec *maitrev1.ServiceSpec, plan RestartPlan) []string {
	if plan.Whole {
		return []string{lifecycleUnit(spec)}
	}
	var out []string
	for _, c := range components(spec) {
		for _, name := range plan.Components {
			if c.Name == name {
				out = append(out, unitBase(spec.GetName(), c)+".service")
			}
		}
	}
	return out
}

// reapplyTunnel writes a Tunnel's unit again, with the Services now on it,
// and restarts it if it runs, which restarts them (BindsTo, Wants). Not a
// Tunnel, or not here: nothing to do.
func (m *Manager) reapplyTunnel(ctx context.Context, name string) error {
	var t maitrev1.ServiceSpec
	if _, err := m.store.Get(ctx, KindService, name, &t); err != nil || !t.GetTunnel() || t.GetNodeId() != m.store.NodeID() {
		return nil
	}
	if err := m.apply(ctx, &t); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if _, err := m.run.Run(ctx, "systemctl", "try-restart", "--no-block", lifecycleUnit(&t)); err != nil {
		return fmt.Errorf("restart %s: %w", name, err)
	}
	return nil
}

// SetPageExposure changes where one Page is reachable; page "" changes
// the Service's own level, which every Page without one follows.
func (m *Manager) SetPageExposure(ctx context.Context, name, page, exposure, publicHost string, more ...string) (*maitrev1.ServiceStatus, error) {
	if page == "" {
		return m.SetExposure(ctx, name, exposure, publicHost, more...)
	}
	var spec maitrev1.ServiceSpec
	if _, err := m.store.Get(ctx, KindService, name, &spec); err != nil {
		return nil, ErrNotFound
	}
	normalizePages(&spec)
	p := PageByName(&spec, page)
	if p == nil {
		return nil, fmt.Errorf("%s has no Page %q", name, page)
	}
	if exposure == "" {
		// Back to following the Service: the Page keeps no level or
		// address of its own.
		p.Exposure, p.PublicHost, p.MorePublicHosts = "", "", nil
	} else {
		host, more, err := m.checkExposure(ctx, p.GetName(), &spec, exposure, publicHost, more)
		if err != nil {
			return nil, err
		}
		p.Exposure, p.PublicHost, p.MorePublicHosts = exposure, host, more
	}
	if _, err := m.store.Put(ctx, KindService, name, &spec, false); err != nil {
		return nil, err
	}
	if m.OnExposure != nil {
		m.OnExposure()
	}
	return m.Status(ctx, &spec)
}
