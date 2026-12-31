// Package catalog reads Catalog entries (catalog/FORMAT.md) and builds or
// consumes the generated index the Console and agent use.
package catalog

import (
	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"

	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ManifestFormat is the manifest format this code reads (issue #87). The
// parser ignores fields it does not know, so an entry that uses a field
// older code would misread (such as pages: in place of web:) says so with
// requires:, raised to the format that field came with, and code older
// than that leaves the entry out instead of misreading it.
const ManifestFormat = 1

// Manifest is one entry's manifest.yaml.
type Manifest struct {
	// Requires is the manifest format the entry needs; 0 or 1 for any.
	Requires       int      `yaml:"requires,omitempty" json:"requires,omitempty"`
	ID             string   `yaml:"id" json:"id"`
	Name           string   `yaml:"name" json:"name"`
	Summary        string   `yaml:"summary" json:"summary"`
	Description    string   `yaml:"description,omitempty" json:"description"`
	Icon           string   `yaml:"icon,omitempty" json:"icon"`
	Category       string   `yaml:"category,omitempty" json:"category"`
	Image          string   `yaml:"image,omitempty" json:"image"`
	Version        string   `yaml:"version,omitempty" json:"version"`
	Exposure       string   `yaml:"exposure" json:"exposure"`
	OwnLogin       bool     `yaml:"own_login,omitempty" json:"own_login"`
	Infrastructure bool     `yaml:"infrastructure,omitempty" json:"infrastructure"`
	HostPorts      []string `yaml:"host_ports,omitempty" json:"host_ports,omitempty"`
	// Lan: the Service needs an address of its own on the home network,
	// beside the Node's (decision 327, services/lan.go). A DNS Service
	// does, since port 53 of the Node is held by the Fleet DNS its
	// containers resolve through and can never be published. The address
	// is the entry's lan_address setting, which the person fills in at
	// install; nothing is allocated, because the devices of the home are
	// pointed at it and it has to be outside the router's DHCP pool.
	Lan bool `yaml:"lan,omitempty" json:"lan,omitempty"`
	// PortForward (decision 115): the app is meant to be reached from the
	// internet at its host_ports (a game server), so the Console offers to
	// have the router forward them. Still off until the user turns it on.
	PortForward bool `yaml:"port_forward,omitempty" json:"port_forward,omitempty"`
	// Web is the entry's one page, the form from before Pages (ADR 0010):
	// read as a Pages list of one, named "web".
	Web *Web `yaml:"web,omitempty" json:"web,omitempty"`
	// Pages are the web UIs the entry offers (ADR 0010); an entry gives
	// web or pages, not both.
	Pages []Page `yaml:"pages,omitempty" json:"pages,omitempty"`
	// Ports other Services may use beyond the Pages', "5432/tcp" style,
	// reachable from the Fleet's other Nodes once the person turns that on.
	Ports []string `yaml:"ports,omitempty" json:"ports,omitempty"`
	// Tunnel marks an entry whose only job is to carry other Services'
	// traffic (a VPN client); other Services may join its network.
	Tunnel   bool      `yaml:"tunnel,omitempty" json:"tunnel,omitempty"`
	Volumes  []Volume  `yaml:"volumes,omitempty" json:"volumes"`
	Settings []Setting `yaml:"settings,omitempty" json:"settings,omitempty"`
	Health   *Health   `yaml:"health,omitempty" json:"health,omitempty"`
	// Quadlet is the [Container] template, filled from <id>.container. Empty
	// in an entry of several components, whose templates are theirs.
	Quadlet string `yaml:"-" json:"quadlet"`
	// Components, when given, make the entry a Service of several containers
	// (plan C8): one <name>.container template each, and no image or
	// <id>.container of the entry's own.
	Components []Component `yaml:"components,omitempty" json:"components,omitempty"`
	// Shell is the shell a Terminal runs in the entry's one container
	// (ADR 0011), as an argv; an entry of components declares it on each.
	Shell []string `yaml:"shell,omitempty" json:"shell,omitempty"`
	// Network "internal" gives the Service's own network no route out; its
	// components marked egress still have one (plan C2).
	Network string `yaml:"network,omitempty" json:"network,omitempty"`
	// Units are the bundle's own .volume and .network files, by file name.
	Units []Unit `yaml:"-" json:"units,omitempty"`
	// Source says where an entry converted or imported from elsewhere came
	// from; omitted for one written here by hand.
	Source *Source `yaml:"source,omitempty" json:"source,omitempty"`
	// Grants are the protected options the entry needs, each with why
	// (docs/popularity-and-grants.md, G1).
	Grants []Grant `yaml:"grants,omitempty" json:"grants,omitempty"`
	// Project is the repository the app is developed in; its stars are the
	// entry's popularity (docs/popularity-and-grants.md, P1).
	Project string `yaml:"project,omitempty" json:"project,omitempty"`
	// Stars come from the Catalog's popularity.json, not the manifest (P2).
	Stars int `yaml:"-" json:"stars,omitempty"`
	// Unfinished lists what a person must still decide in a converted
	// entry (plan C10). The Console does not install it, and catalog-check
	// fails it, until the list is empty and removed.
	Unfinished []string `yaml:"unfinished,omitempty" json:"unfinished,omitempty"`
}

// Component is one container of an entry of several.
type Component struct {
	Name  string `yaml:"name" json:"name"`
	Image string `yaml:"image,omitempty" json:"image"`
	// After are components to start first; WaitHealthy makes those that
	// wait for this one wait for its health check too.
	After       []string `yaml:"after,omitempty" json:"after,omitempty"`
	WaitHealthy bool     `yaml:"wait_healthy,omitempty" json:"wait_healthy,omitempty"`
	// Egress keeps a route out when the entry's network is internal.
	Egress bool `yaml:"egress,omitempty" json:"egress,omitempty"`
	// Shell is the shell a Terminal runs in this container (ADR 0011).
	Shell []string `yaml:"shell,omitempty" json:"shell,omitempty"`
	// Quadlet is the [Container] template, filled from <name>.container.
	Quadlet string `yaml:"-" json:"quadlet"`
}

// Unit is a bundle's .volume or .network file.
type Unit struct {
	Name string `json:"name"`
	Body string `json:"body"`
}

// Source is where an entry came from (plan C8, C11), and its icon (C12).
type Source struct {
	From      string      `yaml:"from,omitempty" json:"from"`
	URL       string      `yaml:"url,omitempty" json:"url,omitempty"`
	Licence   string      `yaml:"licence,omitempty" json:"licence,omitempty"`
	Converted string      `yaml:"converted,omitempty" json:"converted,omitempty"`
	Icon      *IconCredit `yaml:"icon,omitempty" json:"icon,omitempty"`
}

// IconCredit is the pack an entry's icon file was copied from.
type IconCredit struct {
	Pack    string `yaml:"pack" json:"pack"`
	Licence string `yaml:"licence" json:"licence"`
	URL     string `yaml:"url" json:"url"`
}

// Web is the page the Console opens.
type Web struct {
	Port int    `yaml:"port,omitempty" json:"port"`
	Path string `yaml:"path,omitempty" json:"path"`
	// Component serves the page, in an entry of several components.
	Component string `yaml:"component,omitempty" json:"component,omitempty"`
}

// Page is one web UI of an entry (ADR 0010).
type Page struct {
	// Name is [a-z0-9-]; the first Page is reached at <service>.local, the
	// others at <service>-<name>.local.
	Name string `yaml:"name" json:"name"`
	// Label is what the sidebar calls it when the Service has several.
	Label     string `yaml:"label,omitempty" json:"label,omitempty"`
	Port      int    `yaml:"port" json:"port"`
	Path      string `yaml:"path,omitempty" json:"path"`
	Component string `yaml:"component,omitempty" json:"component,omitempty"`
	// Health is the HTTP path probed; empty means the Page's path.
	Health string `yaml:"health,omitempty" json:"health,omitempty"`
}

// PagesOf is the entry's Pages: pages as given, else web as one Page
// named "web" with the entry's health path.
func (m *Manifest) PagesOf() []Page {
	if len(m.Pages) > 0 {
		return m.Pages
	}
	if m.Web == nil {
		return nil
	}
	p := Page{Name: "web", Port: m.Web.Port, Path: m.Web.Path, Component: m.Web.Component}
	if m.Health != nil {
		p.Health = m.Health.HTTP
	}
	return []Page{p}
}

// Volume is a named data directory.
type Volume struct {
	Name string `yaml:"name" json:"name"`
	Path string `yaml:"path,omitempty" json:"path"`
	Size string `yaml:"size,omitempty" json:"size,omitempty"`
	// Shared suggests a folder the user picks, used by other Services too
	// (decision 175).
	Shared bool `yaml:"shared,omitempty" json:"shared,omitempty"`
	// Scratch marks data the Service can make again (decision 335):
	// ScratchCache is kept between starts, ScratchTemporary is emptied by
	// the Node every time the Service starts. Such a volume needs no
	// protection, so it goes to the Fleet's Scratch Space when there is
	// one, and the Service must start correctly when it is empty.
	Scratch string `yaml:"scratch,omitempty" json:"scratch,omitempty"`
}

// The kinds of scratch volume (Volume.Scratch, ServiceVolume.scratch).
const (
	ScratchCache     = "cache"
	ScratchTemporary = "temporary"
)

// Setting is asked at install time.
type Setting struct {
	Key     string `yaml:"key,omitempty" json:"key"`
	Label   string `yaml:"label,omitempty" json:"label"`
	Type    string `yaml:"type,omitempty" json:"type"`
	Default string `yaml:"default,omitempty" json:"default,omitempty"`
	// Device is the kind of device a device setting names: serial, video
	// or any (docs/popularity-and-grants.md, G5).
	Device string `yaml:"device,omitempty" json:"device,omitempty"`
	// Format and Bytes shape a generated secret (G7): alnum (32 letters
	// and digits, the default), or hex or base64 of Bytes random bytes.
	Format string `yaml:"format,omitempty" json:"format,omitempty"`
	Bytes  int    `yaml:"bytes,omitempty" json:"bytes,omitempty"`
}

// Health is how the agent decides a Service is up.
type Health struct {
	HTTP string `yaml:"http,omitempty" json:"http,omitempty"`
	Cmd  string `yaml:"cmd,omitempty" json:"cmd,omitempty"`
}

// hasLANAddressSetting reports whether the entry asks for its address on
// the home network the one way the Console and the agent both know.
func (m *Manifest) hasLANAddressSetting() bool {
	for _, s := range m.Settings {
		if s.Key == LANAddressSetting && s.Type == "address" {
			return true
		}
	}
	return false
}

// LANAddressSetting is the key an entry marked lan: true asks for its
// address on the home network under. One fixed key, so the Console's
// settings form asks for it with no special case, a later edit there
// reaches the same field, and the agent knows where to look.
const LANAddressSetting = "lan_address"

// Index is the generated index.json.
type Index struct {
	Format  int        `json:"format"`
	Entries []Manifest `json:"entries"`
}

var (
	idRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)
	digestRe = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	portRe   = regexp.MustCompile(`^\d{1,5}/(tcp|udp)$`)
	// A volume or component name is also a Go template field
	// ({{ .Volumes.name }}), so it cannot hold a dash.
	fieldRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
	compRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	unitRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.(volume|network)$`)
)

// LoadEntry reads entries/<id>/manifest.yaml and <id>.container.
func LoadEntry(dir string) (*Manifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.yaml"))
	if err != nil {
		return nil, err
	}
	// requires: alone first: in a newer format, a field this code knows may
	// hold something it cannot read.
	var need struct {
		Requires int `yaml:"requires"`
	}
	if err := yaml.Unmarshal(raw, &need); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	if need.Requires > ManifestFormat {
		return nil, fmt.Errorf("%s: needs a newer Maître Desktop (it requires Catalog format %d; this one reads format %d)", dir, need.Requires, ManifestFormat)
	}
	var m Manifest
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	if err := m.readUnits(dir); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	if err := m.readIcon(dir); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	return &m, nil
}

// readUnits fills the entry's templates from its folder: <id>.container
// for one container, or <name>.container per component, plus any .volume
// and .network files. A .container file no component names is refused, so
// a renamed component cannot leave its old template behind unnoticed.
func (m *Manifest) readUnits(dir string) error {
	read := func(name string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		return string(b), err
	}
	wanted := map[string]bool{}
	if len(m.Components) == 0 {
		q, err := read(m.ID + ".container")
		if err != nil {
			return err
		}
		m.Quadlet = q
		wanted[m.ID+".container"] = true
	}
	for i := range m.Components {
		c := &m.Components[i]
		q, err := read(c.Name + ".container")
		if err != nil {
			return fmt.Errorf("component %s: %w", c.Name, err)
		}
		c.Quadlet = q
		wanted[c.Name+".container"] = true
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		switch filepath.Ext(f.Name()) {
		case ".container":
			if !wanted[f.Name()] {
				return fmt.Errorf("%s is not the template of any component", f.Name())
			}
		case ".volume", ".network":
			body, err := read(f.Name())
			if err != nil {
				return err
			}
			m.Units = append(m.Units, Unit{Name: f.Name(), Body: body})
		case ".pod", ".kube", ".build", ".image":
			return fmt.Errorf("%s: a bundle holds .container, .volume and .network units only", f.Name())
		}
	}
	return nil
}

// iconTypes are the icon files an entry may hold, by extension.
var iconTypes = map[string]string{".svg": "image/svg+xml", ".png": "image/png"}

// readIcon inlines an icon copied into the entry (icon: icon.svg) as a data
// URI, so the index carries it and the Console needs no other server
// (plan C12). A copied icon must say where it came from.
func (m *Manifest) readIcon(dir string) error {
	if m.Icon == "" || strings.Contains(m.Icon, "://") || strings.HasPrefix(m.Icon, "data:") {
		return nil
	}
	if strings.ContainsAny(m.Icon, "/\\") {
		return fmt.Errorf("icon %q: name a file beside the manifest", m.Icon)
	}
	typ, ok := iconTypes[filepath.Ext(m.Icon)]
	if !ok {
		return fmt.Errorf("icon %q: an .svg or .png", m.Icon)
	}
	b, err := os.ReadFile(filepath.Join(dir, m.Icon))
	if err != nil {
		return err
	}
	if m.Source == nil || m.Source.Icon == nil || m.Source.Icon.Pack == "" || m.Source.Icon.Licence == "" {
		return fmt.Errorf("icon %s: say in source.icon which pack it was copied from, and its licence", m.Icon)
	}
	m.Icon = "data:" + typ + ";base64," + base64.StdEncoding.EncodeToString(b)
	return nil
}

// templates are the entry's [Container] templates, for checks that apply
// to each.
func (m *Manifest) templates() []string {
	if len(m.Components) == 0 {
		return []string{m.Quadlet}
	}
	out := make([]string, len(m.Components))
	for i, c := range m.Components {
		out[i] = c.Quadlet
	}
	return out
}

// Validate checks the rules in FORMAT.md.
func (m *Manifest) Validate() error {
	if err := m.validateComponents(); err != nil {
		return err
	}
	switch {
	case !idRe.MatchString(m.ID):
		return fmt.Errorf("bad id %q", m.ID)
	case m.Name == "" || m.Summary == "":
		return fmt.Errorf("name and summary are required")
	case m.Exposure != "private" && m.Exposure != "remote":
		return fmt.Errorf("exposure must be private or remote, got %q", m.Exposure)
	case m.Network != "" && m.Network != "internal":
		return fmt.Errorf("network must be internal or left out, got %q", m.Network)
	case m.Infrastructure && len(m.HostPorts) == 0 && !m.Lan:
		return fmt.Errorf("an infrastructure entry must declare host_ports, or lan: true for an address of its own")
	case m.PortForward && len(m.HostPorts) == 0:
		return fmt.Errorf("port_forward needs host_ports")
	case m.PortForward && m.Infrastructure:
		return fmt.Errorf("network infrastructure cannot be port forwarded")
	case m.Lan && len(m.HostPorts) > 0:
		return fmt.Errorf("lan: true holds every port on the Service's own address, so it declares no host_ports")
	case m.Lan && len(m.Components) > 0:
		return fmt.Errorf("lan: true gives one container the address, so an entry of several components cannot ask for it")
	case m.Lan && !m.hasLANAddressSetting():
		return fmt.Errorf("lan: true needs a setting %q of type address, which is where the person says which address to use", LANAddressSetting)
	}
	for _, p := range m.HostPorts {
		if !portRe.MatchString(p) {
			return fmt.Errorf("bad host port %q", p)
		}
	}
	seen := map[string]bool{}
	for _, v := range m.Volumes {
		if !fieldRe.MatchString(v.Name) || !strings.HasPrefix(v.Path, "/") || seen[v.Name] {
			return fmt.Errorf("bad volume %+v: a name of lowercase letters, digits and underscores, and an absolute path", v)
		}
		seen[v.Name] = true
		switch v.Scratch {
		case "":
		case ScratchCache, ScratchTemporary:
			if v.Shared {
				// A shared volume is a folder the person picks, holding
				// their own files, which nothing may leave behind or empty.
				return fmt.Errorf("volume %q: scratch is for a volume with a folder of its own, not a shared one", v.Name)
			}
		default:
			return fmt.Errorf("volume %q: scratch is %s or %s, not %q", v.Name, ScratchCache, ScratchTemporary, v.Scratch)
		}
		used := false
		for _, q := range m.templates() {
			used = used || strings.Contains(q, "{{ .Volumes."+v.Name+" }}")
		}
		if !used {
			return fmt.Errorf("volume %q is not used by any quadlet template", v.Name)
		}
	}
	for _, s := range m.Settings {
		switch s.Type {
		case "text", "number", "password", "timezone", "bool", "address":
			if s.Device != "" {
				return fmt.Errorf("setting %q: device: is for a setting of type device", s.Key)
			}
		case "device":
			// A device of the Node the person picks (G5); empty is none.
			switch s.Device {
			case "serial", "video", "any":
			default:
				return fmt.Errorf("setting %q: device must be serial, video or any, got %q", s.Key, s.Device)
			}
			if s.Default != "" {
				return fmt.Errorf("setting %q: a device setting has no default; the person picks one of the Node's", s.Key)
			}
		default:
			return fmt.Errorf("setting %q has unknown type %q", s.Key, s.Type)
		}
		if s.Default == Generate && s.Type != "password" {
			return fmt.Errorf("setting %q: only a password can be generated", s.Key)
		}
		switch {
		case (s.Format != "" || s.Bytes != 0) && s.Default != Generate:
			return fmt.Errorf("setting %q: format and bytes shape a generated secret (default: generate)", s.Key)
		case s.Format != "" && s.Format != "alnum" && s.Format != "hex" && s.Format != "base64":
			return fmt.Errorf("setting %q: format must be alnum, hex or base64, got %q", s.Key, s.Format)
		case s.Bytes != 0 && (s.Format == "" || s.Format == "alnum"):
			return fmt.Errorf("setting %q: bytes is for hex and base64; alnum is always 32 characters", s.Key)
		case s.Bytes != 0 && (s.Bytes < 16 || s.Bytes > 64):
			return fmt.Errorf("setting %q: bytes must be 16 to 64", s.Key)
		}
	}
	if m.Web != nil && (m.Web.Port <= 0 || m.Web.Port > 65535) {
		return fmt.Errorf("web.port out of range")
	}
	if m.Web != nil && len(m.Pages) > 0 {
		return fmt.Errorf("give web or pages, not both")
	}
	pageNames := map[string]bool{}
	for _, p := range m.Pages {
		switch {
		case !compRe.MatchString(p.Name):
			return fmt.Errorf("page name %q: lowercase letters, digits and dashes", p.Name)
		case pageNames[p.Name]:
			return fmt.Errorf("two pages named %q", p.Name)
		case p.Port <= 0 || p.Port > 65535:
			return fmt.Errorf("page %s: port out of range", p.Name)
		case strings.ContainsAny(p.Path+p.Health+p.Label, "\n\r"):
			return fmt.Errorf("page %s: a line break", p.Name)
		}
		pageNames[p.Name] = true
	}
	for _, hp := range m.Ports {
		if !portRe.MatchString(hp) {
			return fmt.Errorf("port %q: write it as 5432/tcp or 1194/udp", hp)
		}
	}
	if m.Tunnel && len(m.Components) > 0 {
		return fmt.Errorf("a Tunnel is an entry of one container")
	}
	if err := m.validateGrants(); err != nil {
		return err
	}
	if m.Project != "" {
		if _, _, err := ProjectRepo(m.Project); err != nil {
			return err
		}
	}
	if m.Source != nil {
		switch m.Source.From {
		case "compose", "casaos", "hand":
		default:
			return fmt.Errorf("source.from must be compose, casaos or hand, got %q", m.Source.From)
		}
	}
	return nil
}

// validateComponents checks the entry's container definitions: one image and
// template, or components each with theirs, every image pinned by digest.
func (m *Manifest) validateComponents() error {
	if len(m.Components) == 0 {
		switch {
		case !digestRe.MatchString(m.Image):
			return fmt.Errorf("image must be pinned by @sha256 digest")
		case !strings.Contains(m.Quadlet, "[Container]"):
			return fmt.Errorf("quadlet template needs a [Container] section")
		case m.Web != nil && m.Web.Component != "":
			return fmt.Errorf("web.component names a component, and the entry has none")
		case pageComponent(m.Pages) != "":
			return fmt.Errorf("page %s names a component, and the entry has none", pageComponent(m.Pages))
		case len(m.Units) > 0:
			return fmt.Errorf(".volume and .network units need components")
		case m.Network != "":
			return fmt.Errorf("network: internal needs components")
		}
		return validShell(m.Shell)
	}
	if m.Image != "" {
		return fmt.Errorf("an entry of components has no image of its own; each component names its image")
	}
	if len(m.Shell) > 0 {
		return fmt.Errorf("an entry of components declares shell: on each component")
	}
	names := map[string]bool{}
	for _, c := range m.Components {
		switch {
		case !compRe.MatchString(c.Name):
			return fmt.Errorf("component name %q: lowercase letters, digits and dashes", c.Name)
		case names[c.Name]:
			return fmt.Errorf("two components named %q", c.Name)
		case !digestRe.MatchString(c.Image):
			return fmt.Errorf("component %s: image must be pinned by @sha256 digest", c.Name)
		case !strings.Contains(c.Quadlet, "[Container]"):
			return fmt.Errorf("component %s: quadlet template needs a [Container] section", c.Name)
		}
		if err := validShell(c.Shell); err != nil {
			return fmt.Errorf("component %s: %w", c.Name, err)
		}
		names[c.Name] = true
	}
	for _, c := range m.Components {
		for _, a := range c.After {
			if !names[a] {
				return fmt.Errorf("component %s starts after %q, which is not a component", c.Name, a)
			}
		}
	}
	if err := noCycle(m.Components); err != nil {
		return err
	}
	if m.Web != nil && !names[m.Web.Component] {
		return fmt.Errorf("web.component must name the component that serves the page")
	}
	for _, p := range m.Pages {
		if !names[p.Component] {
			return fmt.Errorf("page %s: component must name the component that serves it", p.Name)
		}
	}
	for _, u := range m.Units {
		if !unitRe.MatchString(u.Name) {
			return fmt.Errorf("unit %q: name it <name>.volume or <name>.network", u.Name)
		}
	}
	return nil
}

// validShell checks a declared shell: none, or an absolute program and its
// arguments.
func validShell(argv []string) error {
	if len(argv) > 0 && !strings.HasPrefix(argv[0], "/") {
		return fmt.Errorf("shell: the program is an absolute path, as in [/bin/bash, -l]")
	}
	return nil
}

// pageComponent is the name of the first page naming a component, "" if none.
func pageComponent(pages []Page) string {
	for _, p := range pages {
		if p.Component != "" {
			return p.Name
		}
	}
	return ""
}

// noCycle refuses components that wait for each other in a ring, which
// systemd would break by starting one of them anyway.
func noCycle(cs []Component) error {
	after := map[string][]string{}
	for _, c := range cs {
		after[c.Name] = c.After
	}
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var visit func(string) error
	visit = func(n string) error {
		switch state[n] {
		case visiting:
			return fmt.Errorf("components wait for each other in a ring through %q", n)
		case done:
			return nil
		}
		state[n] = visiting
		for _, a := range after[n] {
			if err := visit(a); err != nil {
				return err
			}
		}
		state[n] = done
		return nil
	}
	for _, c := range cs {
		if err := visit(c.Name); err != nil {
			return err
		}
	}
	return nil
}

// LoadDir reads every entry under entriesDir.
func LoadDir(entriesDir string) (*Index, error) {
	dirs, err := os.ReadDir(entriesDir)
	if err != nil {
		return nil, err
	}
	idx := &Index{Format: 1}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		m, err := LoadEntry(filepath.Join(entriesDir, d.Name()))
		if err != nil {
			return nil, err
		}
		if m.ID != d.Name() {
			return nil, fmt.Errorf("%s: id %q does not match directory", d.Name(), m.ID)
		}
		idx.Entries = append(idx.Entries, *m)
	}
	sort.Slice(idx.Entries, func(i, j int) bool { return idx.Entries[i].ID < idx.Entries[j].ID })
	if err := idx.applyPopularity(entriesDir); err != nil {
		return nil, err
	}
	return idx, nil
}

// Problem is an entry of a user's Catalog that could not be read.
type Problem struct {
	Entry string `json:"entry"`
	Error string `json:"error"`
}

// LoadDirLenient reads a user's Catalog (plan C9): the entries that load,
// and the ones that do not with why, so one broken entry does not hide the
// rest. The project's own Catalog uses LoadDir, which refuses them all.
func LoadDirLenient(entriesDir string) (*Index, []Problem, error) {
	dirs, err := os.ReadDir(entriesDir)
	if err != nil {
		return nil, nil, err
	}
	idx := &Index{Format: 1}
	var problems []Problem
	for _, d := range dirs {
		if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			continue
		}
		m, err := LoadEntry(filepath.Join(entriesDir, d.Name()))
		if err == nil && m.ID != d.Name() {
			err = fmt.Errorf("id %q does not match its folder", m.ID)
		}
		if err != nil {
			problems = append(problems, Problem{Entry: d.Name(), Error: strings.TrimPrefix(err.Error(), filepath.Join(entriesDir, d.Name())+": ")})
			continue
		}
		idx.Entries = append(idx.Entries, *m)
	}
	sort.Slice(idx.Entries, func(i, j int) bool { return idx.Entries[i].ID < idx.Entries[j].ID })
	if err := idx.applyPopularity(entriesDir); err != nil {
		problems = append(problems, Problem{Entry: PopularityFile, Error: err.Error()})
	}
	return idx, problems, nil
}

// ParseIndex decodes index.json.
func ParseIndex(raw []byte) (*Index, error) {
	var idx Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, err
	}
	if idx.Format != 1 {
		return nil, fmt.Errorf("unsupported catalog index format %d", idx.Format)
	}
	for i := range idx.Entries {
		if err := idx.Entries[i].Validate(); err != nil {
			return nil, err
		}
	}
	return &idx, nil
}

// Find returns the entry with id.
func (idx *Index) Find(id string) *Manifest {
	for i := range idx.Entries {
		if idx.Entries[i].ID == id {
			return &idx.Entries[i]
		}
	}
	return nil
}

// Generate as a setting's default makes the Console (and SpecFor) fill it
// with a fresh password at install (plan C7).
const Generate = "generate"

// GeneratePassword is 32 letters and digits, about 190 bits: letters and
// digits only, since apps such as Immich take nothing else in a database
// password. The Console's generatePassword makes the same kind.
func GeneratePassword() string {
	const abc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, 0, 32)
	buf := make([]byte, 48)
	for len(out) < 32 {
		if _, err := rand.Read(buf); err != nil {
			panic(err) // crypto/rand does not fail on supported systems
		}
		for _, b := range buf {
			// Rejection sampling keeps every character equally likely.
			if b < 248 && len(out) < 32 {
				out = append(out, abc[int(b)%len(abc)])
			}
		}
	}
	return string(out)
}

// GenerateSecret makes a setting's secret in its shape (G7): 32 letters
// and digits by default, or hex or standard base64 of n random bytes (32
// when n is 0). The Console's generateSecret makes the same shapes.
func GenerateSecret(format string, n int) string {
	if format == "" || format == "alnum" {
		return GeneratePassword()
	}
	if n == 0 {
		n = 32
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	if format == "hex" {
		return hex.EncodeToString(b)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// SpecFor turns an entry plus the user's choices into the ServiceSpec the
// Node runs (decision 78). The Console does the same in TypeScript.
func SpecFor(e *Manifest, name string, settings map[string]string, exposure string) *maitrev1.ServiceSpec {
	return SpecWithout(e, name, settings, exposure, nil)
}

// SpecWithout is SpecFor with some of the entry's optional features off.
func SpecWithout(e *Manifest, name string, settings map[string]string, exposure string, without []string) *maitrev1.ServiceSpec {
	off := map[string]bool{}
	for _, f := range without {
		off[f] = true
	}
	if name == "" {
		name = e.ID
	}
	if exposure == "" {
		exposure = e.Exposure
	}
	merged := map[string]string{}
	for _, s := range e.Settings {
		merged[s.Key] = s.Default
		if s.Default == Generate {
			merged[s.Key] = GenerateSecret(s.Format, s.Bytes)
		}
	}
	for k, v := range settings {
		merged[k] = v
	}
	spec := &maitrev1.ServiceSpec{
		Name:            name,
		CatalogId:       e.ID,
		Image:           e.Image,
		Settings:        merged,
		Exposure:        exposure,
		Quadlet:         e.Quadlet,
		Infrastructure:  e.Infrastructure,
		NetworkInternal: e.Network == "internal",
		Shell:           e.Shell,
	}
	// Every optional feature on, unless the person turned it off (G9).
	for _, f := range e.Features() {
		if spec.OptionalGrants == nil {
			spec.OptionalGrants = map[string]bool{}
		}
		spec.OptionalGrants[f] = !off[f]
	}
	for _, c := range e.Components {
		spec.Components = append(spec.Components, &maitrev1.ServiceComponent{Name: c.Name, Image: c.Image, Quadlet: c.Quadlet, After: c.After, WaitHealthy: c.WaitHealthy, Egress: c.Egress, Shell: c.Shell})
	}
	for _, u := range e.Units {
		spec.Units = append(spec.Units, &maitrev1.ServiceUnit{Name: u.Name, Body: u.Body})
	}
	for i, p := range e.PagesOf() {
		spec.Pages = append(spec.Pages, &maitrev1.ServicePage{Name: p.Name, Label: p.Label, Component: p.Component, Port: uint32(p.Port), Path: p.Path, HealthHttp: p.Health})
		if i == 0 {
			// Mirrored for code from before Pages.
			spec.WebPort = uint32(p.Port)
			spec.WebPath = p.Path
			spec.WebComponent = p.Component
			spec.HealthHttp = p.Health
		}
	}
	spec.Ports = append([]string(nil), e.Ports...)
	spec.Tunnel = e.Tunnel
	if e.Lan {
		// services.NetworkLAN, written out: the Catalog is read by the
		// Console too and must not drag the agent's packages in.
		spec.NetworkKind = "lan"
		spec.LanAddress = strings.TrimSpace(merged[LANAddressSetting])
	}
	for _, v := range e.Volumes {
		spec.Volumes = append(spec.Volumes, &maitrev1.ServiceVolume{Name: v.Name, Path: v.Path, Size: v.Size, Shared: v.Shared, Scratch: v.Scratch})
	}
	return spec
}
