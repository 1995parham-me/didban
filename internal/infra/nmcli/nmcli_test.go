package nmcli_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/1995parham-me/didban/internal/infra/nmcli"
)

// fake answers nmcli calls from a table keyed by the joined arguments.
type fake struct {
	answers map[string]string
	calls   []string
}

func (f *fake) run(_ context.Context, args ...string) ([]byte, error) {
	key := strings.Join(args, " ")
	f.calls = append(f.calls, key)

	for prefix, out := range f.answers {
		if strings.HasPrefix(key, prefix) {
			return []byte(out), nil
		}
	}

	return nil, errors.New("unexpected call: " + key)
}

func TestSavedSkipsAccessPointsAndOtherDevices(t *testing.T) {
	t.Parallel()

	f := &fake{answers: map[string]string{
		"-t -f UUID,TYPE,ACTIVE connection show": "u1:802-11-wireless:yes\nu2:802-11-wireless:no\nu3:802-11-wireless:no\nu4:802-3-ethernet:yes\nu5:802-11-wireless:no\n",
		"-t -f connection.id,802-11-wireless.ssid,802-11-wireless.mode,connection.interface-name,connection.autoconnect-priority connection show uuid u1": "connection.id:Phone\n802-11-wireless.ssid:Phone\n802-11-wireless.mode:infrastructure\nconnection.interface-name:wlan0\nconnection.autoconnect-priority:10\n",
		"-t -f connection.id,802-11-wireless.ssid,802-11-wireless.mode,connection.interface-name,connection.autoconnect-priority connection show uuid u2": "connection.id:Hotel\\:5G\n802-11-wireless.ssid:Hotel\\:5G\n802-11-wireless.mode:infrastructure\nconnection.interface-name:\nconnection.autoconnect-priority:20\n",
		"-t -f connection.id,802-11-wireless.ssid,802-11-wireless.mode,connection.interface-name,connection.autoconnect-priority connection show uuid u3": "connection.id:didban-setup\n802-11-wireless.ssid:didban\n802-11-wireless.mode:ap\nconnection.interface-name:wlan0\nconnection.autoconnect-priority:0\n",
		"-t -f connection.id,802-11-wireless.ssid,802-11-wireless.mode,connection.interface-name,connection.autoconnect-priority connection show uuid u5": "connection.id:Other\n802-11-wireless.ssid:Other\n802-11-wireless.mode:infrastructure\nconnection.interface-name:wlan1\nconnection.autoconnect-priority:0\n",
	}}

	nets, err := nmcli.New(f.run).Saved(t.Context(), "wlan0")
	if err != nil {
		t.Fatal(err)
	}

	if len(nets) != 2 {
		t.Fatalf("got %d networks, want 2: %+v", len(nets), nets)
	}

	if nets[0].SSID != "Hotel:5G" || nets[0].Priority != 20 || nets[0].Active {
		t.Errorf("first = %+v, want Hotel:5G at 20, inactive", nets[0])
	}

	if nets[1].SSID != "Phone" || !nets[1].Active {
		t.Errorf("second = %+v, want the active Phone", nets[1])
	}
}

func TestScanKeepsTheStrongestPerSSID(t *testing.T) {
	t.Parallel()

	f := &fake{answers: map[string]string{
		"-t -f IN-USE,SSID,SIGNAL,SECURITY device wifi list": " :Cafe:40:WPA2\n*:Phone:70:WPA2 WPA3\n :Cafe:65:WPA2\n ::90:WPA2\n",
	}}

	seen, err := nmcli.New(f.run).Scan(t.Context(), "wlan0")
	if err != nil {
		t.Fatal(err)
	}

	if len(seen) != 2 {
		t.Fatalf("got %+v, want two SSIDs without the hidden one", seen)
	}

	if seen[0].SSID != "Phone" || !seen[0].InUse || seen[1].SSID != "Cafe" || seen[1].Signal != 65 {
		t.Errorf("got %+v", seen)
	}
}

func TestAddReturnsTheUUIDAndSetsTheKey(t *testing.T) {
	t.Parallel()

	f := &fake{answers: map[string]string{
		"-t connection add": "Connection 'Phone' (3b1f0c4e-0d2a-4a4e-9c55-1a2b3c4d5e6f) successfully added.\n",
	}}

	uuid, err := nmcli.New(f.run).Add(t.Context(), "wlan0", "Phone", "secret123", 30)
	if err != nil {
		t.Fatal(err)
	}

	if uuid != "3b1f0c4e-0d2a-4a4e-9c55-1a2b3c4d5e6f" {
		t.Errorf("uuid = %q", uuid)
	}

	if !strings.Contains(f.calls[0], "wifi-sec.psk secret123") || !strings.Contains(f.calls[0], "connection.autoconnect-priority 30") {
		t.Errorf("call = %q", f.calls[0])
	}
}

func TestAddOpenNetworkHasNoKey(t *testing.T) {
	t.Parallel()

	f := &fake{answers: map[string]string{"-t connection add": "Connection 'Cafe' (u-1) successfully added.\n"}}

	if _, err := nmcli.New(f.run).Add(t.Context(), "wlan0", "Cafe", "", 0); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(f.calls[0], "wifi-sec") {
		t.Errorf("open network got a key: %q", f.calls[0])
	}
}

func TestDevice(t *testing.T) {
	t.Parallel()

	f := &fake{answers: map[string]string{
		"-t -f GENERAL.STATE,GENERAL.CONNECTION,IP4.ADDRESS,IP4.GATEWAY device show wlan0": "GENERAL.STATE:100 (connected)\nGENERAL.CONNECTION:Phone\nIP4.ADDRESS[1]:192.168.43.12/24\nIP4.GATEWAY:192.168.43.1\n",
	}}

	d, err := nmcli.New(f.run).Device(t.Context(), "wlan0")
	if err != nil {
		t.Fatal(err)
	}

	if !d.Connected() || d.Connection != "Phone" || len(d.Addresses) != 1 || d.Addresses[0] != "192.168.43.12/24" || d.Gateway != "192.168.43.1" {
		t.Errorf("got %+v", d)
	}
}
