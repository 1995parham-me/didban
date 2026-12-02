// Package travel runs the travel node: a Pi that joins a phone hotspot or a
// saved Wi-Fi as its uplink and carries its own LAN through a tunnel. The
// Manager watches the uplink, brings up a setup access point when no saved
// network is in range (so the page can still be reached), steps down from it
// now and then to look again, and opens a short portal window in which the LAN
// goes straight out to log in to a hotel or café network.
package travel

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/1995parham-me/didban/internal/config"
	"github.com/1995parham-me/didban/internal/infra/nmcli"
)

// The modes of the uplink.
const (
	ModeUplink    = "uplink"    // joined a saved network
	ModeSetup     = "setup"     // the setup access point is up
	ModeSearching = "searching" // neither, looking for a saved network
)

// connectTimeout bounds one attempt to join a network.
const connectTimeout = 45 * time.Second

// NetworkManager is the part of nmcli the Manager uses.
type NetworkManager interface {
	Saved(ctx context.Context, iface string) ([]nmcli.Network, error)
	Scan(ctx context.Context, iface string) ([]nmcli.Seen, error)
	Add(ctx context.Context, iface, ssid, psk string, priority int) (string, error)
	Delete(ctx context.Context, uuid string) error
	SetPriority(ctx context.Context, uuid string, priority int) error
	Up(ctx context.Context, id string) error
	Down(ctx context.Context, id string) error
	Device(ctx context.Context, iface string) (nmcli.Device, error)
	Signal(ctx context.Context, iface string) (int, error)
}

// System is what the Manager needs from the host besides NetworkManager.
type System interface {
	// Stations counts the clients of the access point on iface.
	Stations(ctx context.Context, iface string) (int, error)
	// PortalRule adds (on) or removes (off) the rule that sends subnet from
	// iif to the main table at pref.
	PortalRule(ctx context.Context, on bool, subnet, iif string, pref int) error
	// TrustGateway lets addr (a trusted uplink's gateway, the phone) reach
	// the page through the firewall; the zero Addr lets nobody.
	TrustGateway(ctx context.Context, addr netip.Addr) error
}

// Client is a device with a DHCP lease on the LAN or the setup network.
type Client struct {
	Network string    `json:"network"` // "lan" or "setup"
	MAC     string    `json:"mac"`
	IP      string    `json:"ip"`
	Name    string    `json:"name,omitempty"`
	Expires time.Time `json:"expires"`
}

// State is what the page and the display show.
type State struct {
	At          time.Time       `json:"at"`
	Mode        string          `json:"mode"`
	Signal      int             `json:"signal"` // the uplink's strength, 0–100
	Weak        bool            `json:"weak"`   // below travel.weak_signal
	Clients     []Client        `json:"clients"`
	Uplink      nmcli.Device    `json:"uplink"`
	LAN         nmcli.Device    `json:"lan"`
	Saved       []nmcli.Network `json:"saved"`
	SetupSSID   string          `json:"setup_connection"`
	SetupAddr   string          `json:"setup_address"`
	LANAddr     string          `json:"lan_address"`
	PortalUntil *time.Time      `json:"portal_until,omitempty"`
	// TrustedUplink is true while the uplink is a trusted network, whose
	// gateway may use the page with the token.
	TrustedUplink bool   `json:"trusted_uplink"`
	Error         string `json:"error,omitempty"`
}

// Address is the address to show for reaching the page from where a person
// is likely to be: the LAN's, or the setup network's while it is up.
func (s State) Address() string {
	if s.Mode == ModeSetup {
		return s.SetupAddr
	}

	return s.LANAddr
}

// UplinkAddress is the uplink's first IPv4 address without its prefix length.
func (s State) UplinkAddress() string {
	if len(s.Uplink.Addresses) == 0 {
		return ""
	}

	addr, _, _ := strings.Cut(s.Uplink.Addresses[0], "/")

	return addr
}

// Manager owns the uplink and the portal window.
type Manager struct {
	cfg config.Travel
	nm  NetworkManager
	sys System

	mu         sync.Mutex
	state      State
	lastUp     time.Time // the uplink was last seen joined
	searchFrom time.Time // the current search started
	lastTry    time.Time // the setup network last stepped down
	portal     *time.Timer
	portalEnd  time.Time
	trusted    map[string]bool // trusted uplink SSIDs
	gateway    netip.Addr      // the trusted uplink's gateway the firewall lets in
	gatewaySet bool            // gateway was handed to the firewall at least once
}

// New returns a Manager. Call Run to start it.
func New(cfg config.Travel, nm NetworkManager, sys System) *Manager {
	now := time.Now()

	return &Manager{
		cfg: cfg, nm: nm, sys: sys,
		lastUp: now, searchFrom: now, lastTry: now,
		state:   State{Mode: ModeSearching, SetupSSID: cfg.SetupConnection, SetupAddr: cfg.SetupAddress, LANAddr: cfg.LANAddress},
		trusted: loadTrust(cfg),
	}
}

// State returns the newest state.
func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.state
}

// Run watches the uplink every Poll until ctx is done. A portal rule left by
// an earlier run is removed first, and again on the way out.
func (m *Manager) Run(ctx context.Context) {
	_ = m.sys.PortalRule(ctx, false, m.cfg.LANSubnet, m.cfg.LANBridge, m.cfg.PortalPref)

	defer func() {
		_ = m.sys.PortalRule(context.WithoutCancel(ctx), false, m.cfg.LANSubnet, m.cfg.LANBridge, m.cfg.PortalPref)
	}()

	ticker := time.NewTicker(m.cfg.Poll)
	defer ticker.Stop()

	for {
		m.Step(ctx, time.Now())

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Step reads the uplink once and acts on it: it records a joined uplink,
// brings up the setup network after FallbackAfter without one, and steps the
// setup network down every Retry when nobody uses it and a saved network
// exists.
func (m *Manager) Step(ctx context.Context, now time.Time) {
	up, err := m.nm.Device(ctx, m.cfg.Uplink)
	saved, sErr := m.nm.Saved(ctx, m.cfg.Uplink)
	lan, _ := m.nm.Device(ctx, m.cfg.LANBridge)
	clients := m.clients(now)

	setupUp := up.Connected() && up.Connection == m.cfg.SetupConnection

	signal := 0
	if up.Connected() && !setupUp {
		signal, _ = m.nm.Signal(ctx, m.cfg.Uplink)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.state.At, m.state.Uplink, m.state.LAN, m.state.Saved, m.state.Error = now, up, lan, saved, ""
	m.state.Signal, m.state.Clients = signal, clients
	m.state.Weak = signal > 0 && signal < m.cfg.WeakSignal

	if err = errors.Join(err, sErr); err != nil {
		m.state.Error = err.Error()
	}

	m.applyTrust(ctx, up.Connected() && !setupUp)

	switch {
	case up.Connected() && !setupUp:
		m.state.Mode = ModeUplink
		m.lastUp = now
	case setupUp:
		m.state.Mode = ModeSetup

		if len(saved) == 0 || now.Sub(m.lastTry) < m.cfg.Retry {
			return
		}

		if n, err := m.sys.Stations(ctx, m.cfg.Uplink); err != nil || n > 0 {
			return
		}

		slog.InfoContext(ctx, "setup network steps down to look for a saved network")

		m.lastTry, m.searchFrom = now, now
		if err := m.nm.Down(ctx, m.cfg.SetupConnection); err != nil {
			m.state.Error = err.Error()
		}
	default:
		if m.state.Mode != ModeSearching {
			m.searchFrom = now
		}

		m.state.Mode = ModeSearching

		if now.Sub(m.searchFrom) < m.cfg.FallbackAfter || now.Sub(m.lastUp) < m.cfg.FallbackAfter {
			return
		}

		slog.InfoContext(ctx, "no saved network in range, the setup network comes up")

		m.lastTry = now
		if err := m.nm.Up(ctx, m.cfg.SetupConnection); err != nil {
			m.state.Error = err.Error()
		}
	}
}

// clients reads the dnsmasq lease files of the LAN bridge and the setup
// network. A missing file is an empty network, not an error.
func (m *Manager) clients(now time.Time) []Client {
	var out []Client

	for _, n := range []struct{ name, dev string }{{"lan", m.cfg.LANBridge}, {"setup", m.cfg.Uplink}} {
		data, err := os.ReadFile(filepath.Join(m.cfg.LeasesDir, "dnsmasq-"+n.dev+".leases"))
		if err != nil {
			continue
		}

		out = append(out, ParseLeases(data, n.name, now)...)
	}

	return out
}

// ParseLeases reads a dnsmasq lease file ("expiry mac ip name client-id" per
// line) and keeps the leases that have not expired. An expiry of 0 never ends.
func ParseLeases(data []byte, network string, now time.Time) []Client {
	var out []Client

	for line := range strings.SplitSeq(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}

		sec, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}

		c := Client{Network: network, MAC: f[1], IP: f[2]}
		if f[3] != "*" {
			c.Name = f[3]
		}

		if sec > 0 {
			c.Expires = time.Unix(sec, 0)
			if c.Expires.Before(now) {
				continue
			}
		}

		out = append(out, c)
	}

	return out
}

// Scan lists the networks the uplink radio sees. While the setup network is
// up, the radio is an access point and may see little.
func (m *Manager) Scan(ctx context.Context) ([]nmcli.Seen, error) {
	return m.nm.Scan(ctx, m.cfg.Uplink)
}

// Add saves a network and tries to join it at once.
func (m *Manager) Add(ctx context.Context, ssid, psk string, priority int) error {
	ssid = strings.TrimSpace(ssid)
	if ssid == "" {
		return errors.New("the network needs a name")
	}

	if psk != "" && (len(psk) < 8 || len(psk) > 63) {
		return errors.New("a WPA key has 8 to 63 characters")
	}

	uuid, err := m.nm.Add(ctx, m.cfg.Uplink, ssid, psk, priority)
	if err != nil {
		return fmt.Errorf("save %q: %w", ssid, err)
	}

	return m.Connect(ctx, uuid)
}

// Connect leaves the setup network, if it is up, and joins a saved network.
// When the network cannot be joined, Step brings the setup network back after
// FallbackAfter.
func (m *Manager) Connect(ctx context.Context, uuid string) error {
	m.mu.Lock()
	setupUp := m.state.Mode == ModeSetup
	m.searchFrom, m.lastTry = time.Now(), time.Now()
	m.mu.Unlock()

	if setupUp {
		_ = m.nm.Down(ctx, m.cfg.SetupConnection)
	}

	cctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	if err := m.nm.Up(cctx, uuid); err != nil {
		return fmt.Errorf("join: %w", err)
	}

	return nil
}

// Forget deletes a saved network.
func (m *Manager) Forget(ctx context.Context, uuid string) error {
	return m.nm.Delete(ctx, uuid)
}

// SetPriority changes a saved network's priority (higher is tried first).
func (m *Manager) SetPriority(ctx context.Context, uuid string, priority int) error {
	return m.nm.SetPriority(ctx, uuid, priority)
}

// Portal lets the LAN go straight out over the uplink for d (capped at
// PortalMax), so a login page of the uplink network can be opened. It ends by
// itself; a second call restarts the window.
func (m *Manager) Portal(ctx context.Context, d time.Duration) (time.Time, error) {
	d = min(max(d, time.Minute), m.cfg.PortalMax)

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.portal == nil {
		if err := m.sys.PortalRule(ctx, true, m.cfg.LANSubnet, m.cfg.LANBridge, m.cfg.PortalPref); err != nil {
			return time.Time{}, fmt.Errorf("portal rule: %w", err)
		}
	} else {
		m.portal.Stop()
	}

	m.portalEnd = time.Now().Add(d)
	end := m.portalEnd
	m.state.PortalUntil = &end
	m.portal = time.AfterFunc(d, func() { m.EndPortal(context.WithoutCancel(ctx)) })

	slog.InfoContext(ctx, "portal window open", "until", end)

	return end, nil
}

// EndPortal closes the portal window now.
func (m *Manager) EndPortal(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.portal == nil {
		return
	}

	m.portal.Stop()
	m.portal = nil
	m.state.PortalUntil = nil

	if err := m.sys.PortalRule(ctx, false, m.cfg.LANSubnet, m.cfg.LANBridge, m.cfg.PortalPref); err != nil {
		slog.WarnContext(ctx, "portal rule removal failed", "err", err)
	}

	slog.InfoContext(ctx, "portal window closed")
}

// Host is the System of a Linux host: iw for the stations, ip for the rule,
// and nft for the portal's DNS. Uplink is the uplink's interface, whose
// resolver the LAN asks while the portal is open.
type Host struct {
	Uplink string
}

// portalDNSChain is the firewall's chain (travel-firewall.nft) that holds the
// portal's DNS redirect; it is empty while the portal is closed.
const portalDNSChain = "portal-dns"

// Stations counts "Station" entries in iw's station dump.
func (Host) Stations(ctx context.Context, iface string) (int, error) {
	out, err := exec.CommandContext(ctx, "iw", "dev", iface, "station", "dump").Output() //nolint:gosec // a fixed binary; iface comes from the config file.
	if err != nil {
		return 0, fmt.Errorf("iw station dump: %w", err)
	}

	n := 0

	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "Station ") {
			n++
		}
	}

	return n, nil
}

// PortalRule runs `ip rule add|del`, and sends the LAN's DNS to the uplink's
// resolver while the rule is on: before a hotel's login page is passed the
// tunnel is down, so the house's DNS cannot answer and no page could open.
// Removing a rule that is not there is not an error.
func (h Host) PortalRule(ctx context.Context, on bool, subnet, iif string, pref int) error {
	if err := h.portalDNS(ctx, on, subnet, iif); err != nil {
		return err
	}

	args := []string{"rule", "del", "pref", strconv.Itoa(pref)}
	if on {
		args = []string{"rule", "add", "from", subnet, "iif", iif, "lookup", "main", "pref", strconv.Itoa(pref)}
	}

	out, err := exec.CommandContext(ctx, "ip", args...).CombinedOutput() //nolint:gosec // a fixed binary; every argument comes from the config file.
	if err != nil && (on || !strings.Contains(string(out), "No such file")) {
		return fmt.Errorf("ip %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}

	return nil
}

// portalDNS empties the firewall's portal-dns chain and, when on, adds one
// rule to it that sends the LAN's DNS (UDP and TCP port 53) to the uplink's
// first resolver, or to its gateway when DHCP named none. A host without the
// chain (no travel firewall) is left as it is.
func (h Host) portalDNS(ctx context.Context, on bool, subnet, iif string) error {
	if err := exec.CommandContext(ctx, "nft", "flush", "chain", "inet", "travel", portalDNSChain).Run(); err != nil {
		slog.DebugContext(ctx, "no portal-dns chain", "err", err)

		return nil
	}

	if !on || h.Uplink == "" {
		return nil
	}

	resolver, err := h.uplinkResolver(ctx)
	if err != nil {
		return err
	}

	out, err := exec.CommandContext(ctx, "nft", "add", "rule", "inet", "travel", portalDNSChain, //nolint:gosec // every argument is a checked address or comes from the config file.
		"iifname", iif, "ip", "saddr", subnet, "meta", "l4proto", "{", "udp,", "tcp", "}", "th", "dport", "53",
		"dnat", "ip", "to", resolver.String()).CombinedOutput()
	if err != nil {
		return fmt.Errorf("nft portal dns: %w: %s", err, strings.TrimSpace(string(out)))
	}

	slog.InfoContext(ctx, "portal DNS goes to the uplink's resolver", "resolver", resolver)

	return nil
}

// uplinkResolver is the uplink's first IPv4 DNS server, else its gateway.
func (h Host) uplinkResolver(ctx context.Context) (netip.Addr, error) {
	out, err := exec.CommandContext(ctx, "nmcli", "-g", "IP4.DNS,IP4.GATEWAY", "device", "show", h.Uplink).Output() //nolint:gosec // iface comes from the config file.
	if err != nil {
		return netip.Addr{}, fmt.Errorf("nmcli device show %s: %w", h.Uplink, err)
	}

	return PickResolver(string(out))
}

// PickResolver reads `nmcli -g IP4.DNS,IP4.GATEWAY` output: the first line
// lists the DNS servers ("a | b"), the second the gateway.
func PickResolver(out string) (netip.Addr, error) {
	for line := range strings.SplitSeq(out, "\n") {
		for field := range strings.SplitSeq(line, "|") {
			if a, err := netip.ParseAddr(strings.TrimSpace(field)); err == nil && a.Is4() {
				return a, nil
			}
		}
	}

	return netip.Addr{}, errors.New("the uplink has no DNS server and no gateway")
}
