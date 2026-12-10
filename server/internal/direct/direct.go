// Package direct is Public through the user's own domain (decision 112):
// Caddy on the Node answers https://<public_host> with a certificate it
// obtains from Let's Encrypt by itself, and proxies to the Service. This
// package does the two things Caddy cannot: learn the Node's public address
// from a public IP service, so the Console can say what DNS record to make,
// and watch each host so the Console can say what is still missing.
package direct

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
)

// Exposure is the ServiceSpec.exposure value this package serves.
const Exposure = "direct"

// ForwardOwner names the router port mappings (80 and 443) that every
// "direct" Service on a Node shares (decision 115).
const ForwardOwner = "https"

// Services that report the caller's public address, tried in order. Plain
// text bodies, HTTPS, no account.
var ipServices = []string{"https://api.ipify.org", "https://checkip.amazonaws.com", "https://icanhazip.com"}

var hostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// ValidHost reports whether h is a usable public host name: lower-case
// DNS labels with at least one dot and no trailing dot.
func ValidHost(h string) bool {
	for _, reserved := range []string{".local", ".localhost", ".home.arpa", ".internal", ".lan"} {
		if strings.HasSuffix(h, reserved) {
			return false
		}
	}
	return len(h) <= 253 && hostRE.MatchString(h)
}

type watched struct {
	host  string
	state string
	url   string
	home  string // see HomeStatus
}

// Manager tracks the public address and every direct host.
type Manager struct {
	log    *slog.Logger
	client *http.Client
	// TLSAddr is where Caddy's HTTPS listener is probed: 127.0.0.1:443, or
	// the web entry Node's (decision 218), set with SetTLSAddr.
	TLSAddr string

	mu       sync.Mutex
	publicIP string
	// By Page name, in the Page's order: its main host first, then the
	// further ones (decision 332).
	hosts map[string][]*watched
	wake  chan struct{}

	// dial opens TLS to addr for host, certificate checked; a field so
	// tests can stand in for the router.
	dial func(ctx context.Context, addr, host string) error
}

// New builds a Manager.
func New(log *slog.Logger) *Manager {
	return &Manager{log: log, client: &http.Client{Timeout: 10 * time.Second}, TLSAddr: "127.0.0.1:443", hosts: map[string][]*watched{}, wake: make(chan struct{}, 1), dial: dialTLS}
}

func dialTLS(ctx context.Context, addr, host string) error {
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := d.DialContext(cctx, "tcp", addr)
	if err != nil {
		return err
	}
	return conn.Close()
}

// SetTLSAddr probes certificates at addr from now on: the Node whose Caddy
// answers the user's domain (decision 218).
func (m *Manager) SetTLSAddr(addr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.TLSAddr = addr
}

// PublicIP is the last address learned, "" when unknown.
func (m *Manager) PublicIP() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.publicIP
}

// MaxHosts is how many host names one Page answers at. Each is a
// certificate to obtain and a name to check every half-minute.
const MaxHosts = 10

// Clean is a Page's host names as they are kept: lower-case, trimmed,
// without blanks or repeats, the main one first.
func Clean(main string, more []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range append([]string{main}, more...) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

// Hosts are the Pages at the user's domain: each Page's name on the LAN
// (the Service's name for its first Page, <service>-<page> after, ADR
// 0010) to the public hosts it answers at, its main one first.
type Hosts map[string][]string

// HostsOf is the Hosts of a set of Services.
func HostsOf(specs []*maitrev1.ServiceSpec, pages func(*maitrev1.ServiceSpec) []Page) Hosts {
	out := Hosts{}
	for _, sp := range specs {
		for _, p := range pages(sp) {
			if p.Exposure != Exposure || p.HostPort == 0 {
				continue
			}
			for _, h := range p.PublicHosts {
				if ValidHost(h) {
					out[p.Name] = append(out[p.Name], h)
				}
			}
		}
	}
	return out
}

// Page is what HostsOf needs of a Page: its name on the LAN, its level,
// public hosts (the main one first) and loopback port.
type Page struct {
	Name, Exposure string
	PublicHosts    []string
	HostPort       uint32
}

// Reconcile replaces the set of direct hosts and re-checks them soon. A
// host a Page keeps is not checked from the start again.
func (m *Manager) Reconcile(hosts Hosts) {
	m.mu.Lock()
	next := map[string][]*watched{}
	for name, publicHosts := range hosts {
		for _, h := range publicHosts {
			w := &watched{host: h, state: "checking"}
			for _, old := range m.hosts[name] {
				if old.host == h {
					w = old
				}
			}
			next[name] = append(next[name], w)
		}
	}
	m.hosts = next
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Status reports a direct Page's URL and state at its main host; "" when
// it is not one.
func (m *Manager) Status(name string) (url, state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ws := m.hosts[name]
	if len(ws) == 0 {
		return "", ""
	}
	return ws[0].url, ws[0].state
}

// HostStatus is where one of a Page's hosts stands: URL "" until it
// answers, State "up" or what is missing, Home as HomeStatus.
type HostStatus struct {
	Host, URL, State, Home string
}

// All reports every host of a direct Page, its main one first; nil when
// it is not one.
func (m *Manager) All(name string) []HostStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []HostStatus
	for _, w := range m.hosts[name] {
		out = append(out, HostStatus{Host: w.host, URL: w.url, State: w.state, Home: w.home})
	}
	return out
}

// HomeStatus says whether a direct Page's main address works from the home
// network too (decision 329): "up", or why not; "" when it is not one or
// is not up from the internet yet. A router that does not loop its own
// public address back in (NAT loopback) leaves the address working only
// away from home, so a Console there keeps the .local one.
func (m *Manager) HomeStatus(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ws := m.hosts[name]; len(ws) > 0 {
		return ws[0].home
	}
	return ""
}

// Run learns the public address hourly and checks every host every
// half-minute until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	ipTick := time.NewTicker(time.Hour)
	defer ipTick.Stop()
	hostTick := time.NewTicker(30 * time.Second)
	defer hostTick.Stop()
	m.learnIP(ctx)
	for {
		m.checkAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ipTick.C:
			m.learnIP(ctx)
		case <-hostTick.C:
		case <-m.wake:
			// A new host: give Caddy a moment to pick up the config.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (m *Manager) learnIP(ctx context.Context) {
	m.mu.Lock()
	need := len(m.hosts) > 0 || m.publicIP == ""
	m.mu.Unlock()
	if !need {
		return
	}
	for _, svc := range ipServices {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, svc, nil)
		if err != nil {
			continue
		}
		res, err := m.client.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(res.Body, 64))
		res.Body.Close()
		ip := net.ParseIP(strings.TrimSpace(string(body)))
		if res.StatusCode != 200 || ip == nil {
			continue
		}
		m.mu.Lock()
		changed := m.publicIP != ip.String()
		m.publicIP = ip.String()
		m.mu.Unlock()
		if changed {
			m.log.Info("public address", "ip", ip.String(), "via", svc)
		}
		return
	}
}

func (m *Manager) checkAll(ctx context.Context) {
	m.mu.Lock()
	ip := m.publicIP
	type pair struct{ name, host string }
	var todo []pair
	for name, ws := range m.hosts {
		for _, w := range ws {
			todo = append(todo, pair{name, w.host})
		}
	}
	m.mu.Unlock()
	for _, t := range todo {
		name, host := t.name, t.host
		state, url := m.check(ctx, host, ip)
		home := ""
		if state == "up" {
			home = m.checkHome(ctx, host, ip)
		}
		m.mu.Lock()
		for _, w := range m.hosts[name] {
			if w.host != host {
				continue
			}
			if w.state != state {
				m.log.Info("direct host", "service", name, "host", host, "state", state)
			}
			if w.home != home && home != "" {
				m.log.Info("direct host from home", "service", name, "host", host, "state", home)
			}
			w.state, w.url, w.home = state, url, home
		}
		m.mu.Unlock()
	}
}

// check answers, in the order a user fixes things: does the name resolve,
// does it point here, has Caddy got its certificate.
func (m *Manager) check(ctx context.Context, host, publicIP string) (state, url string) {
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	addrs, err := net.DefaultResolver.LookupHost(rctx, host)
	cancel()
	if err != nil || len(addrs) == 0 {
		if publicIP == "" {
			return "waiting for DNS: no record for " + host + " yet", ""
		}
		return "waiting for DNS: point " + host + " at " + publicIP, ""
	}
	points := publicIP == ""
	for _, a := range addrs {
		if a == publicIP {
			points = true
		}
	}
	if !points {
		return "DNS points at " + addrs[0] + ", not at " + publicIP, ""
	}
	// A certificate Caddy obtained proves the internet reached ports 80 or
	// 443 here; that is the whole chain working.
	m.mu.Lock()
	addr := m.TLSAddr
	m.mu.Unlock()
	if err := m.dial(ctx, addr, host); err != nil {
		return "waiting for a certificate; ports 80 and 443 must reach this Node", ""
	}
	return "up", "https://" + host
}

// checkHome goes the way a browser at home does: to the public address,
// which the router must send back in to the web entry Node.
func (m *Manager) checkHome(ctx context.Context, host, publicIP string) string {
	if publicIP == "" {
		return ""
	}
	if err := m.dial(ctx, net.JoinHostPort(publicIP, "443"), host); err != nil {
		return "not from home: the router does not send " + publicIP + " back in"
	}
	return "up"
}
