package travel_test

import (
	"context"
	"net/netip"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/1995parham-me/didban/internal/config"
	"github.com/1995parham-me/didban/internal/infra/nmcli"
	"github.com/1995parham-me/didban/internal/travel"
)

// fakeNM is NetworkManager with one radio: Up of the setup profile turns it
// into an access point, Down drops it.
type fakeNM struct {
	dev    nmcli.Device
	signal int
	saved  []nmcli.Network
	calls  []string
}

func (f *fakeNM) Saved(context.Context, string) ([]nmcli.Network, error) { return f.saved, nil }

func (f *fakeNM) Scan(context.Context, string) ([]nmcli.Seen, error) { return nil, nil }

func (f *fakeNM) Add(_ context.Context, _, ssid, _ string, prio int) (string, error) {
	f.saved = append(f.saved, nmcli.Network{UUID: "u-" + ssid, SSID: ssid, Priority: prio})
	f.calls = append(f.calls, "add "+ssid)

	return "u-" + ssid, nil
}

func (f *fakeNM) Delete(context.Context, string) error { return nil }

func (f *fakeNM) Signal(context.Context, string) (int, error) { return f.signal, nil }

func (f *fakeNM) SetPriority(context.Context, string, int) error { return nil }

func (f *fakeNM) Up(_ context.Context, id string) error {
	f.calls = append(f.calls, "up "+id)
	f.dev = nmcli.Device{Name: "wlan0", State: "100 (connected)", Connection: id}

	return nil
}

func (f *fakeNM) Down(_ context.Context, id string) error {
	f.calls = append(f.calls, "down "+id)
	f.dev = nmcli.Device{Name: "wlan0", State: "30 (disconnected)"}

	return nil
}

func (f *fakeNM) Device(_ context.Context, iface string) (nmcli.Device, error) {
	if iface != "wlan0" {
		return nmcli.Device{Name: iface}, nil
	}

	return f.dev, nil
}

type fakeSys struct {
	stations int
	rules    []bool
	gateways []netip.Addr
}

func (f *fakeSys) TrustGateway(_ context.Context, a netip.Addr) error {
	f.gateways = append(f.gateways, a)

	return nil
}

func (f *fakeSys) Stations(context.Context, string) (int, error) { return f.stations, nil }

func (f *fakeSys) PortalRule(_ context.Context, on bool, _, _ string, _ int) error {
	f.rules = append(f.rules, on)

	return nil
}

func cfg() config.Travel {
	c := config.Default().Travel
	c.FallbackAfter = time.Minute
	c.Retry = 3 * time.Minute

	return c
}

func TestSetupNetworkComesUpAfterFallback(t *testing.T) {
	t.Parallel()

	nm := &fakeNM{dev: nmcli.Device{State: "30 (disconnected)"}}
	m := travel.New(cfg(), nm, &fakeSys{})
	start := time.Now()

	m.Step(t.Context(), start.Add(30*time.Second))

	if slices.Contains(nm.calls, "up didban-setup") {
		t.Fatal("setup network came up before FallbackAfter")
	}

	m.Step(t.Context(), start.Add(61*time.Second))

	if !slices.Contains(nm.calls, "up didban-setup") {
		t.Fatalf("setup network did not come up: %v", nm.calls)
	}

	m.Step(t.Context(), start.Add(62*time.Second))

	if s := m.State(); s.Mode != travel.ModeSetup || s.Address() != "10.82.0.1" {
		t.Errorf("state = %s at %s, want setup at 10.82.0.1", s.Mode, s.Address())
	}
}

func TestJoinedUplinkNeverFallsBack(t *testing.T) {
	t.Parallel()

	nm := &fakeNM{dev: nmcli.Device{State: "100 (connected)", Connection: "Phone", Addresses: []string{"192.168.43.5/24"}}}
	m := travel.New(cfg(), nm, &fakeSys{})

	m.Step(t.Context(), time.Now().Add(10*time.Minute))

	s := m.State()
	if s.Mode != travel.ModeUplink || len(nm.calls) != 0 || s.UplinkAddress() != "192.168.43.5" || s.Address() != "10.81.0.1" {
		t.Errorf("mode %s, calls %v, uplink %s, address %s", s.Mode, nm.calls, s.UplinkAddress(), s.Address())
	}
}

func TestSetupStepsDownOnlyWhenIdleAndSomethingIsSaved(t *testing.T) {
	t.Parallel()

	nm := &fakeNM{dev: nmcli.Device{State: "100 (connected)", Connection: "didban-setup"}}
	sys := &fakeSys{stations: 1}
	m := travel.New(cfg(), nm, sys)
	start := time.Now()

	m.Step(t.Context(), start.Add(4*time.Minute))

	if len(nm.calls) != 0 {
		t.Fatalf("stepped down with nothing saved: %v", nm.calls)
	}

	nm.saved = []nmcli.Network{{UUID: "u1", SSID: "Phone"}}
	m.Step(t.Context(), start.Add(5*time.Minute))

	if len(nm.calls) != 0 {
		t.Fatalf("stepped down with a client on it: %v", nm.calls)
	}

	sys.stations = 0
	m.Step(t.Context(), start.Add(6*time.Minute))

	if !slices.Equal(nm.calls, []string{"down didban-setup"}) {
		t.Errorf("calls = %v, want one step down", nm.calls)
	}
}

func TestAddLeavesSetupAndJoins(t *testing.T) {
	t.Parallel()

	nm := &fakeNM{dev: nmcli.Device{State: "100 (connected)", Connection: "didban-setup"}}
	m := travel.New(cfg(), nm, &fakeSys{})
	m.Step(t.Context(), time.Now())

	if err := m.Add(t.Context(), "Phone", "short", 10); err == nil {
		t.Fatal("a 5-character key was accepted")
	}

	if err := m.Add(t.Context(), " Phone ", "password1", 10); err != nil {
		t.Fatal(err)
	}

	want := []string{"add Phone", "down didban-setup", "up u-Phone"}
	if !slices.Equal(nm.calls, want) {
		t.Errorf("calls = %v, want %v", nm.calls, want)
	}
}

func TestPortalOpensOnceAndCloses(t *testing.T) {
	t.Parallel()

	sys := &fakeSys{}
	m := travel.New(cfg(), &fakeNM{}, sys)

	end, err := m.Portal(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if d := time.Until(end); d > 15*time.Minute || d < 14*time.Minute {
		t.Errorf("window = %v, want the 15-minute cap", d)
	}

	if _, err := m.Portal(t.Context(), 5*time.Minute); err != nil {
		t.Fatal(err)
	}

	if m.State().PortalUntil == nil {
		t.Fatal("no portal end in the state")
	}

	m.EndPortal(t.Context())

	if !slices.Equal(sys.rules, []bool{true, false}) || m.State().PortalUntil != nil {
		t.Errorf("rules = %v, portal = %v", sys.rules, m.State().PortalUntil)
	}
}

func TestParseLeasesKeepsLiveOnes(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_800_000_000, 0)
	data := []byte("1800003600 aa:bb:cc:dd:ee:01 10.81.0.23 laptop 01:aa:bb\n1799990000 aa:bb:cc:dd:ee:02 10.81.0.24 old *\n0 aa:bb:cc:dd:ee:03 10.81.0.25 * *\nbroken line\n")

	got := travel.ParseLeases(data, "lan", now)
	if len(got) != 2 || got[0].Name != "laptop" || got[1].IP != "10.81.0.25" || got[1].Name != "" || got[0].Network != "lan" {
		t.Errorf("got %+v", got)
	}
}

func TestWeakSignalIsReported(t *testing.T) {
	t.Parallel()

	nm := &fakeNM{dev: nmcli.Device{State: "100 (connected)", Connection: "Phone"}, signal: 25}
	m := travel.New(cfg(), nm, &fakeSys{})
	m.Step(t.Context(), time.Now())

	if s := m.State(); s.Signal != 25 || !s.Weak {
		t.Errorf("signal %d weak %v", s.Signal, s.Weak)
	}
}

func TestPickResolverPrefersDNSThenGateway(t *testing.T) {
	t.Parallel()

	for out, want := range map[string]string{
		"192.168.1.1 | 8.8.8.8\n192.168.1.254\n": "192.168.1.1",
		"fe80::1 | 10.0.0.53\n10.0.0.1\n":        "10.0.0.53",
		"\n172.20.10.1\n":                        "172.20.10.1",
	} {
		got, err := travel.PickResolver(out)
		if err != nil || got.String() != want {
			t.Errorf("PickResolver(%q) = %v, %v; want %s", out, got, err, want)
		}
	}

	if _, err := travel.PickResolver("\n\n"); err == nil {
		t.Error("no address was accepted")
	}
}

func TestTrustedUplinkLetsItsGatewayIn(t *testing.T) {
	t.Parallel()

	c := cfg()
	c.TrustFile = filepath.Join(t.TempDir(), "trusted.json")
	nm := &fakeNM{
		dev:   nmcli.Device{State: "100 (connected)", Connection: "Phone", Gateway: "172.20.10.1"},
		saved: []nmcli.Network{{UUID: "u1", SSID: "Phone", Active: true}, {UUID: "u2", SSID: "Hotel"}},
	}
	sys := &fakeSys{}
	m := travel.New(c, nm, sys)

	m.Step(t.Context(), time.Now())

	if m.State().TrustedUplink || m.TrustedGateway().IsValid() {
		t.Fatal("an unmarked uplink was trusted")
	}

	if err := m.SetTrusted(t.Context(), "u1", true); err != nil {
		t.Fatal(err)
	}

	m.Step(t.Context(), time.Now())

	if s := m.State(); !s.TrustedUplink || !s.Saved[0].Trusted || s.Saved[1].Trusted || m.TrustedGateway().String() != "172.20.10.1" {
		t.Errorf("trusted %v, saved %+v, gateway %v", s.TrustedUplink, s.Saved, m.TrustedGateway())
	}

	// The mark survives a restart through the trust file.
	again := travel.New(c, nm, &fakeSys{})
	again.Step(t.Context(), time.Now())

	if !again.State().TrustedUplink {
		t.Error("the trust file was not read")
	}

	if err := m.SetTrusted(t.Context(), "u1", false); err != nil {
		t.Fatal(err)
	}

	m.Step(t.Context(), time.Now())

	if m.TrustedGateway().IsValid() || sys.gateways[len(sys.gateways)-1].IsValid() {
		t.Errorf("the gateway stayed trusted: %v", sys.gateways)
	}
}
