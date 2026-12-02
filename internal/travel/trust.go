package travel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/1995parham-me/didban/internal/config"
	"github.com/1995parham-me/didban/internal/infra/nmcli"
)

// phoneSet is the firewall's set (travel-firewall.nft) of addresses on the
// uplink that may reach the page: the trusted uplink's gateway, or nobody.
const phoneSet = "phone"

// loadTrust reads the trusted SSIDs: the config's and the trust file's. A
// missing or broken file adds none.
func loadTrust(cfg config.Travel) map[string]bool {
	trusted := map[string]bool{}

	for _, s := range cfg.TrustedUplinks {
		trusted[s] = true
	}

	if cfg.TrustFile == "" {
		return trusted
	}

	data, err := os.ReadFile(cfg.TrustFile)
	if err != nil {
		return trusted
	}

	list := []string{}
	if err := json.Unmarshal(data, &list); err != nil {
		slog.Warn("trust file unreadable", "file", cfg.TrustFile, "err", err)

		return trusted
	}

	for _, s := range list {
		trusted[s] = true
	}

	return trusted
}

// applyTrust marks the saved networks, decides whether the joined uplink is
// trusted, and hands its gateway (or nobody) to the firewall when that
// changed. m.mu is held.
func (m *Manager) applyTrust(ctx context.Context, joined bool) {
	var ssid string

	for i := range m.state.Saved {
		n := &m.state.Saved[i]
		n.Trusted = m.trusted[n.SSID]

		if n.Active {
			ssid = n.SSID
		}
	}

	var gw netip.Addr

	m.state.TrustedUplink = joined && ssid != "" && m.trusted[ssid]
	if m.state.TrustedUplink {
		if a, err := netip.ParseAddr(m.state.Uplink.Gateway); err == nil && a.Is4() {
			gw = a
		}
	}

	if m.gatewaySet && gw == m.gateway {
		return
	}

	if err := m.sys.TrustGateway(ctx, gw); err != nil {
		m.state.Error = err.Error()

		return
	}

	m.gateway, m.gatewaySet = gw, true

	slog.InfoContext(ctx, "trusted uplink gateway", "ssid", ssid, "gateway", gw)
}

// TrustedGateway is the trusted uplink's gateway (the phone), or the zero
// Addr when the uplink is not trusted.
func (m *Manager) TrustedGateway() netip.Addr {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.gateway
}

// SetTrusted marks the saved network uuid as a trusted uplink, or not, and
// keeps the mark in the trust file. A network from the config stays trusted.
func (m *Manager) SetTrusted(ctx context.Context, uuid string, on bool) error {
	saved, err := m.nm.Saved(ctx, m.cfg.Uplink)
	if err != nil {
		return err
	}

	i := slices.IndexFunc(saved, func(n nmcli.Network) bool { return n.UUID == uuid })
	if i < 0 {
		return errors.New("no such saved network")
	}

	ssid := saved[i].SSID
	if !on && slices.Contains(m.cfg.TrustedUplinks, ssid) {
		return fmt.Errorf("%q is trusted in the config file", ssid)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if on {
		m.trusted[ssid] = true
	} else {
		delete(m.trusted, ssid)
	}

	m.gatewaySet = false

	return m.saveTrust()
}

// saveTrust writes the trusted SSIDs that are not in the config. m.mu is held.
func (m *Manager) saveTrust() error {
	if m.cfg.TrustFile == "" {
		return nil
	}

	list := []string{}

	for s := range m.trusted {
		if !slices.Contains(m.cfg.TrustedUplinks, s) {
			list = append(list, s)
		}
	}

	slices.Sort(list)

	data, err := json.Marshal(list)
	if err != nil {
		return fmt.Errorf("trust file: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(m.cfg.TrustFile), 0o700); err != nil {
		return fmt.Errorf("trust file: %w", err)
	}

	tmp := m.cfg.TrustFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("trust file: %w", err)
	}

	if err := os.Rename(tmp, m.cfg.TrustFile); err != nil {
		return fmt.Errorf("trust file: %w", err)
	}

	return nil
}

// TrustGateway replaces the firewall's phone set with addr, or empties it. A
// host without the set (no travel firewall) is left as it is.
func (Host) TrustGateway(ctx context.Context, addr netip.Addr) error {
	if err := exec.CommandContext(ctx, "nft", "flush", "set", "inet", "travel", phoneSet).Run(); err != nil {
		slog.DebugContext(ctx, "no phone set", "err", err)

		return nil
	}

	if !addr.IsValid() {
		return nil
	}

	out, err := exec.CommandContext(ctx, "nft", "add", "element", "inet", "travel", phoneSet, //nolint:gosec // addr is a parsed address.
		"{", addr.String(), "}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("nft phone set: %w: %s", err, strings.TrimSpace(string(out)))
	}

	return nil
}
