// Package nmcli drives NetworkManager through its command-line client: the
// saved Wi-Fi networks of one device, a scan, adding and removing a network,
// its priority, and the device's state. Every call runs nmcli in terse mode
// (-t) and parses its colon-separated, backslash-escaped fields.
package nmcli

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// Runner runs nmcli with args and returns its standard output. Tests replace
// it; Exec is the real one.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// Exec runs the nmcli binary.
func Exec(ctx context.Context, args ...string) ([]byte, error) {
	var stderr bytes.Buffer

	// A fixed binary with no shell: an SSID or a key is one argument, and the
	// callers pass profile ids only after checking them.
	cmd := exec.CommandContext(ctx, "nmcli", args...) //nolint:gosec // see above.
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("nmcli %s: %w: %s", strings.Join(redact(args), " "), err, strings.TrimSpace(stderr.String()))
	}

	return out, nil
}

// redact hides the value that follows a Wi-Fi key in an error message.
func redact(args []string) []string {
	out := slices.Clone(args)

	for i := range len(out) - 1 {
		if out[i] == "wifi-sec.psk" || out[i] == "password" {
			out[i+1] = "***"
		}
	}

	return out
}

// Client is NetworkManager seen through nmcli.
type Client struct {
	run Runner
}

// New returns a Client that runs nmcli through run.
func New(run Runner) *Client {
	return &Client{run: run}
}

// Network is a saved Wi-Fi client profile.
type Network struct {
	UUID     string `json:"uuid"`
	Name     string `json:"name"`
	SSID     string `json:"ssid"`
	Priority int    `json:"priority"`
	Active   bool   `json:"active"`
	// Trusted is didban's mark, not NetworkManager's: the network is a
	// trusted uplink (see config.Travel.TrustedUplinks).
	Trusted bool `json:"trusted"`
}

// Seen is one network a scan found.
type Seen struct {
	SSID     string `json:"ssid"`
	Signal   int    `json:"signal"`
	Security string `json:"security"`
	InUse    bool   `json:"in_use"`
}

// Device is a network interface's state.
type Device struct {
	Name       string   `json:"name"`
	State      string   `json:"state"`
	Connection string   `json:"connection"`
	Addresses  []string `json:"addresses"`
	Gateway    string   `json:"gateway,omitempty"`
}

// Connected reports whether NetworkManager has the device fully up.
func (d Device) Connected() bool {
	return strings.HasPrefix(d.State, "100")
}

// Saved lists the Wi-Fi client profiles bound to iface or to no device,
// highest priority first. Access-point profiles (the setup network, the LAN's
// own SSID) are left out.
func (c *Client) Saved(ctx context.Context, iface string) ([]Network, error) {
	out, err := c.run(ctx, "-t", "-f", "UUID,TYPE,ACTIVE", "connection", "show")
	if err != nil {
		return nil, err
	}

	var nets []Network

	for _, row := range rows(out) {
		if len(row) < 3 || row[1] != "802-11-wireless" {
			continue
		}

		n, ok, err := c.profile(ctx, row[0], iface)
		if err != nil {
			return nil, err
		}

		if ok {
			n.Active = row[2] == "yes"
			nets = append(nets, n)
		}
	}

	slices.SortStableFunc(nets, func(a, b Network) int { return b.Priority - a.Priority })

	return nets, nil
}

// profile reads one Wi-Fi profile; ok is false for an access point or a
// profile bound to another device.
func (c *Client) profile(ctx context.Context, uuid, iface string) (Network, bool, error) {
	out, err := c.run(ctx, "-t", "-f",
		"connection.id,802-11-wireless.ssid,802-11-wireless.mode,connection.interface-name,connection.autoconnect-priority",
		"connection", "show", "uuid", uuid)
	if err != nil {
		return Network{}, false, err
	}

	f := fields(out)
	if f["802-11-wireless.mode"] == "ap" {
		return Network{}, false, nil
	}

	if bound := f["connection.interface-name"]; bound != "" && bound != iface {
		return Network{}, false, nil
	}

	prio, _ := strconv.Atoi(f["connection.autoconnect-priority"])

	return Network{UUID: uuid, Name: f["connection.id"], SSID: f["802-11-wireless.ssid"], Priority: prio}, true, nil
}

// Scan asks iface for a fresh scan and lists what it sees, strongest first,
// one entry per SSID. Hidden networks are left out.
func (c *Client) Scan(ctx context.Context, iface string) ([]Seen, error) {
	out, err := c.run(ctx, "-t", "-f", "IN-USE,SSID,SIGNAL,SECURITY", "device", "wifi", "list", "ifname", iface, "--rescan", "yes")
	if err != nil {
		return nil, err
	}

	best := map[string]Seen{}

	for _, row := range rows(out) {
		if len(row) < 4 || row[1] == "" {
			continue
		}

		signal, _ := strconv.Atoi(row[2])
		s := Seen{SSID: row[1], Signal: signal, Security: row[3], InUse: row[0] == "*"}

		if old, ok := best[s.SSID]; !ok || s.Signal > old.Signal || s.InUse {
			s.InUse = s.InUse || old.InUse
			best[s.SSID] = s
		}
	}

	seen := make([]Seen, 0, len(best))
	for _, s := range best {
		seen = append(seen, s)
	}

	slices.SortFunc(seen, func(a, b Seen) int {
		if a.Signal != b.Signal {
			return b.Signal - a.Signal
		}

		return strings.Compare(a.SSID, b.SSID)
	})

	return seen, nil
}

// Signal is the strength (0–100) of the network iface is joined to, from the
// last scan, without a new one; 0 when it is joined to none.
func (c *Client) Signal(ctx context.Context, iface string) (int, error) {
	out, err := c.run(ctx, "-t", "-f", "IN-USE,SIGNAL", "device", "wifi", "list", "ifname", iface, "--rescan", "no")
	if err != nil {
		return 0, err
	}

	for _, row := range rows(out) {
		if len(row) >= 2 && row[0] == "*" {
			n, _ := strconv.Atoi(row[1])

			return n, nil
		}
	}

	return 0, nil
}

// Add saves a Wi-Fi client profile for ssid on iface, with WPA-PSK when psk is
// not empty, and returns its UUID. NetworkManager joins it by itself when it
// is in range and has the highest priority.
func (c *Client) Add(ctx context.Context, iface, ssid, psk string, priority int) (string, error) {
	args := []string{
		"-t", "connection", "add", "type", "wifi", "ifname", iface,
		"con-name", ssid, "ssid", ssid,
		"connection.autoconnect", "yes",
		"connection.autoconnect-priority", strconv.Itoa(priority),
	}
	if psk != "" {
		args = append(args, "wifi-sec.key-mgmt", "wpa-psk", "wifi-sec.psk", psk)
	}

	out, err := c.run(ctx, args...)
	if err != nil {
		return "", err
	}

	// "Connection 'x' (uuid) successfully added."
	s := string(out)
	if i, j := strings.LastIndex(s, "("), strings.LastIndex(s, ")"); i >= 0 && j > i {
		return s[i+1 : j], nil
	}

	return "", fmt.Errorf("nmcli add: no uuid in %q", strings.TrimSpace(s))
}

// Delete removes a saved profile.
func (c *Client) Delete(ctx context.Context, uuid string) error {
	_, err := c.run(ctx, "connection", "delete", "uuid", uuid)

	return err
}

// SetPriority changes a profile's autoconnect priority (higher wins).
func (c *Client) SetPriority(ctx context.Context, uuid string, priority int) error {
	_, err := c.run(ctx, "connection", "modify", "uuid", uuid, "connection.autoconnect-priority", strconv.Itoa(priority))

	return err
}

// Up activates a profile by its UUID or its name.
func (c *Client) Up(ctx context.Context, id string) error {
	_, err := c.run(ctx, "connection", "up", id)

	return err
}

// Down deactivates a profile by its UUID or its name.
func (c *Client) Down(ctx context.Context, id string) error {
	_, err := c.run(ctx, "connection", "down", id)

	return err
}

// Device reads iface's state, profile, IPv4 addresses and gateway.
func (c *Client) Device(ctx context.Context, iface string) (Device, error) {
	out, err := c.run(ctx, "-t", "-f", "GENERAL.STATE,GENERAL.CONNECTION,IP4.ADDRESS,IP4.GATEWAY", "device", "show", iface)
	if err != nil {
		return Device{}, err
	}

	d := Device{Name: iface}

	for _, row := range rows(out) {
		if len(row) < 2 {
			continue
		}

		key, val := row[0], strings.Join(row[1:], ":")

		switch {
		case key == "GENERAL.STATE":
			d.State = val
		case key == "GENERAL.CONNECTION":
			d.Connection = val
		case strings.HasPrefix(key, "IP4.ADDRESS"):
			if val != "" {
				d.Addresses = append(d.Addresses, val)
			}
		case key == "IP4.GATEWAY":
			d.Gateway = val
		}
	}

	return d, nil
}

// fields reads "key:value" lines into a map.
func fields(out []byte) map[string]string {
	m := map[string]string{}

	for _, row := range rows(out) {
		if len(row) >= 2 {
			m[row[0]] = strings.Join(row[1:], ":")
		}
	}

	return m
}

// rows splits terse output into lines and each line into its fields: a ':'
// separates fields, and '\:' and '\\' are a literal colon and backslash.
func rows(out []byte) [][]string {
	var all [][]string

	for line := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}

		var (
			row []string
			cur strings.Builder
		)

		for i := 0; i < len(line); i++ {
			switch {
			case line[i] == '\\' && i+1 < len(line):
				i++
				cur.WriteByte(line[i])
			case line[i] == ':':
				row = append(row, cur.String())
				cur.Reset()
			default:
				cur.WriteByte(line[i])
			}
		}

		all = append(all, append(row, cur.String()))
	}

	return all
}
