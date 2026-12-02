package serve

import (
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/1995parham-me/didban/internal/infra/nmcli"
	"github.com/1995parham-me/didban/internal/travel"
	"github.com/1995parham-me/didban/internal/tunnel"
)

func TestAllowOnlyLetsTheLANInAndKeepsTheUplinkOut(t *testing.T) {
	t.Parallel()

	allow, err := parseAllow([]string{"127.0.0.0/8", "10.81.0.0/24", "10.82.0.0/24"})
	if err != nil {
		t.Fatal(err)
	}

	h := allowOnly(allow, "", nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))

	for addr, want := range map[string]int{
		"10.81.0.23:51000":     http.StatusNoContent,
		"10.82.0.5:51000":      http.StatusNoContent,
		"127.0.0.1:51000":      http.StatusNoContent,
		"[::ffff:10.81.0.9]:1": http.StatusNoContent,
		"192.168.43.7:51000":   http.StatusForbidden,
		"[fe80::1]:51000":      http.StatusForbidden,
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/travel", nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()

		h.ServeHTTP(w, r)

		if w.Code != want {
			t.Errorf("%s: got %d, want %d", addr, w.Code, want)
		}
	}
}

func TestParseAllowRefusesABadEntry(t *testing.T) {
	t.Parallel()

	if _, err := parseAllow([]string{"10.81.0.0"}); err == nil {
		t.Error("a bare address was accepted as a network")
	}
}

func TestProfileIDAcceptsOnlyAUUID(t *testing.T) {
	t.Parallel()

	for id, ok := range map[string]bool{
		"3b1f0c4e-0d2a-4a4e-9c55-1a2b3c4d5e6f": true,
		"--help":                               false,
		"Phone":                                false,
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/", nil)
		r.SetPathValue("uuid", id)

		if _, got := profileID(httptest.NewRecorder(), r); got != ok {
			t.Errorf("%q: got %v, want %v", id, got, ok)
		}
	}
}

func lightUp(t *testing.T, img *image.Gray) int {
	t.Helper()

	if path := os.Getenv("OLED_PREVIEW"); path != "" {
		f, err := os.Create(path + "-" + t.Name() + ".png")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()

		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
	}

	n := 0

	for _, v := range img.Pix {
		if v != 0 {
			n++
		}
	}

	return n
}

func TestTravelScreenInvertsSetupAndPortal(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 1, 18, 52, 7, 0, time.UTC)
	delay := 180
	up := &tunnel.Snapshot{At: now, OK: true, Exit: "hy2-home", Exits: []tunnel.Exit{{Name: "hy2-home", Active: true, DelayMS: &delay}}}

	joined := travel.State{Mode: travel.ModeUplink, Uplink: nmcli.Device{Connection: "Phone"}, LANAddr: "10.81.0.1", SetupAddr: "10.82.0.1"}
	setup := joined
	setup.Mode = travel.ModeSetup

	end := time.Now().Add(5 * time.Minute)
	portal := joined
	portal.PortalUntil = &end

	normal := lightUp(t, travelScreen(now, joined, up, "21.5 C"))
	if lightUp(t, travelScreen(now, setup, up, "21.5 C")) <= normal {
		t.Error("the setup row is not inverted")
	}

	if lightUp(t, travelScreen(now, portal, up, "21.5 C")) <= normal {
		t.Error("the portal row is not inverted")
	}

	if lightUp(t, travelScreen(now, joined, &tunnel.Snapshot{At: now}, "")) <= normal-200 {
		t.Error("a dead tunnel is not shown")
	}
}

func TestTrustedGatewayNeedsTheToken(t *testing.T) {
	t.Parallel()

	allow, err := parseAllow([]string{"10.81.0.0/24"})
	if err != nil {
		t.Fatal(err)
	}

	phone := netip.MustParseAddr("172.20.10.1")
	h := allowOnly(allow, "s3cret-token", func() netip.Addr { return phone }, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))

	for _, tc := range []struct {
		addr, auth string
		want       int
	}{
		{"172.20.10.1:4000", "Bearer s3cret-token", http.StatusNoContent},
		{"172.20.10.1:4000", "Bearer wrong", http.StatusForbidden},
		{"172.20.10.1:4000", "", http.StatusForbidden},
		{"172.20.10.5:4000", "Bearer s3cret-token", http.StatusForbidden},
		{"10.81.0.9:4000", "", http.StatusNoContent},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/travel", nil)
		r.RemoteAddr = tc.addr
		r.Header.Set("Authorization", tc.auth)
		w := httptest.NewRecorder()

		h.ServeHTTP(w, r)

		if w.Code != tc.want {
			t.Errorf("%s %q: got %d, want %d", tc.addr, tc.auth, w.Code, tc.want)
		}
	}
}
