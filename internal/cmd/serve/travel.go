package serve

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"net"
	"net/http"
	"net/netip"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/1995parham-me/didban/internal/travel"
	"github.com/1995parham-me/didban/internal/tunnel"
)

// uuidPattern is a NetworkManager profile UUID, the only id the API accepts.
var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// networkRequest is the body of POST /api/travel/networks.
type networkRequest struct {
	SSID     string `json:"ssid"`
	PSK      string `json:"psk"`
	Priority int    `json:"priority"`
}

// priorityRequest is the body of PUT /api/travel/networks/{uuid}/priority.
type priorityRequest struct {
	Priority int `json:"priority"`
}

// portalRequest is the body of POST /api/travel/portal.
type portalRequest struct {
	Minutes int `json:"minutes"`
}

// travelRoutes adds the travel node's API to mux.
func (s *server) travelRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/travel", s.travelState)
	mux.HandleFunc("GET /api/travel/scan", s.travelScan)
	mux.HandleFunc("POST /api/travel/networks", s.travelAdd)
	mux.HandleFunc("POST /api/travel/networks/{uuid}/connect", s.travelConnect)
	mux.HandleFunc("PUT /api/travel/networks/{uuid}/priority", s.travelPriority)
	mux.HandleFunc("DELETE /api/travel/networks/{uuid}", s.travelForget)
	mux.HandleFunc("POST /api/travel/portal", s.travelPortal)
	mux.HandleFunc("DELETE /api/travel/portal", s.travelEndPortal)
	mux.HandleFunc("PUT /api/travel/networks/{uuid}/trusted", s.travelTrust)
	mux.HandleFunc("POST /api/travel/selftest", s.travelSelfTest)
}

// trustRequest is the body of PUT /api/travel/networks/{uuid}/trusted.
type trustRequest struct {
	Trusted bool `json:"trusted"`
}

// selfTestRequest is the body of POST /api/travel/selftest.
type selfTestRequest struct {
	FailClosed bool `json:"fail_closed"`
}

// selfTestTimeout bounds one travel-selftest run (the fail-closed part stops
// the tunnel and waits for it to come back).
const selfTestTimeout = 4 * time.Minute

func (s *server) travelTrust(w http.ResponseWriter, r *http.Request) {
	id, ok := profileID(w, r)
	if !ok {
		return
	}

	var req trustRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if err := s.travel.SetTrusted(r.Context(), id, req.Trusted); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// travelSelfTest runs travel-selftest and answers its output and whether
// every check passed. One run at a time.
func (s *server) travelSelfTest(w http.ResponseWriter, r *http.Request) {
	var req selfTestRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if !s.selfTest.TryLock() {
		http.Error(w, "a self-test is already running", http.StatusConflict)

		return
	}
	defer s.selfTest.Unlock()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), selfTestTimeout)
	defer cancel()

	args := []string{}
	if req.FailClosed {
		args = append(args, "--fail-closed")
	}

	out, err := exec.CommandContext(ctx, s.cfg.Travel.SelfTest, args...).CombinedOutput() //nolint:gosec // the script comes from the config file.

	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		http.Error(w, fmt.Sprintf("self-test: %v", err), http.StatusInternalServerError)

		return
	}

	writeJSON(w, map[string]any{"ok": err == nil, "output": string(out)})
}

func (s *server) travelState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.travel.State())
}

func (s *server) travelScan(w http.ResponseWriter, r *http.Request) {
	seen, err := s.travel.Scan(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)

		return
	}

	writeJSON(w, seen)
}

func (s *server) travelAdd(w http.ResponseWriter, r *http.Request) {
	var req networkRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if err := s.travel.Add(r.Context(), req.SSID, req.PSK, req.Priority); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *server) travelConnect(w http.ResponseWriter, r *http.Request) {
	id, ok := profileID(w, r)
	if !ok {
		return
	}

	if err := s.travel.Connect(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *server) travelPriority(w http.ResponseWriter, r *http.Request) {
	id, ok := profileID(w, r)
	if !ok {
		return
	}

	var req priorityRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if err := s.travel.SetPriority(r.Context(), id, req.Priority); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *server) travelForget(w http.ResponseWriter, r *http.Request) {
	id, ok := profileID(w, r)
	if !ok {
		return
	}

	if err := s.travel.Forget(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *server) travelPortal(w http.ResponseWriter, r *http.Request) {
	req := portalRequest{Minutes: 5}
	if !decodeJSON(w, r, &req) {
		return
	}

	end, err := s.travel.Portal(r.Context(), time.Duration(req.Minutes)*time.Minute)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)

		return
	}

	writeJSON(w, map[string]time.Time{"until": end})
}

func (s *server) travelEndPortal(w http.ResponseWriter, r *http.Request) {
	s.travel.EndPortal(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// profileID reads and checks the {uuid} path value.
func profileID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("uuid")
	if !uuidPattern.MatchString(id) {
		http.Error(w, "bad profile id", http.StatusBadRequest)

		return "", false
	}

	return id, true
}

// decodeJSON reads a JSON body into v. The JSON content type is required, so
// a cross-site form cannot change the node.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if !isJSON(r) {
		http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)

		return false
	}

	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(v); err != nil {
		http.Error(w, fmt.Sprintf("bad request: %v", err), http.StatusBadRequest)

		return false
	}

	return true
}

// allowOnly answers 403 to a client outside the allowed networks. On the
// travel node the uplink is someone else's network (a hotel, a café), and
// nobody there may read or change the node. The one exception is the
// gateway of a trusted uplink (the phone whose hotspot the node joined),
// which gets in with the token; gateway returns it, or the zero Addr.
func allowOnly(allow []netip.Prefix, token string, gateway func() netip.Addr, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}

		addr, err := netip.ParseAddr(host)
		if err == nil {
			addr = addr.Unmap()

			for _, p := range allow {
				if p.Contains(addr) {
					h.ServeHTTP(w, r)

					return
				}
			}

			if token != "" && gateway != nil {
				if gw := gateway(); gw.IsValid() && gw == addr && bearer(r, token) {
					h.ServeHTTP(w, r)

					return
				}
			}
		}

		http.Error(w, "forbidden", http.StatusForbidden)
	})
}

// bearer reports whether r carries "Authorization: Bearer token".
func bearer(r *http.Request, token string) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")

	return ok && subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}

// parseAllow reads the allowed networks; a bad entry is an error.
func parseAllow(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))

	for _, s := range list {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("travel.allow %q: %w", s, err)
		}

		out = append(out, p.Masked())
	}

	return out, nil
}

// travelScreen lays out the travel node's OLED screen:
//
//	18:52:07    33.8 C     clock and temperature
//	wifi Phone      72%    the uplink and its signal, inverted while it is not joined
//	web 10.81.0.1   3 dev  where the page is, and the devices on the LAN
//	hy2-home      203ms    the tunnel, inverted when it is down or in portal
func travelScreen(now time.Time, st travel.State, t *tunnel.Snapshot, temp string) *image.Gray {
	img := blankScreen()
	shift := now.Minute() % 3

	oledText(img, shift, 0, spread(now.Format("15:04:05"), temp), false)

	switch st.Mode {
	case travel.ModeUplink:
		oledText(img, shift, 1, spread("wifi "+st.Uplink.Connection, fmt.Sprintf("%d%%", st.Signal)), st.Weak)
	case travel.ModeSetup:
		oledText(img, shift, 1, "SETUP WIFI", true)
	default:
		oledText(img, shift, 1, "searching wifi", true)
	}

	oledText(img, shift, 2, spread("web "+st.Address(), fmt.Sprintf("%d dev", len(st.Clients))), false)

	switch {
	case st.PortalUntil != nil:
		left := max(time.Until(*st.PortalUntil).Round(time.Second), 0)
		oledText(img, shift, 3, fmt.Sprintf("PORTAL %s", left), true)
	case t == nil || t.At.IsZero():
		oledText(img, shift, 3, "tunnel: waiting", false)
	case !t.OK:
		oledText(img, shift, 3, "TUNNEL DOWN", true)
	case t.ExitsDown():
		oledText(img, shift, 3, "NO EXIT ANSWERS", true)
	default:
		oledText(img, shift, 3, spread(t.Exit, activeDelay(t)), false)
	}

	return img
}

// networkScreen lays out the third screen of a travel node:
//
//	up 192.168.43.12       the uplink's own address
//	gw 192.168.43.1        its gateway
//	lan 3   setup 0        devices on the LAN and on the setup network
//	led1 up  led2 joined   what the two lights show now
func networkScreen(now time.Time, st travel.State, led1, led2 string) *image.Gray {
	img := blankScreen()
	shift := now.Minute() % 3

	up := st.UplinkAddress()
	if up == "" {
		up = "none"
	}

	gw := st.Uplink.Gateway
	if gw == "" {
		gw = "none"
	}

	lan, setup := 0, 0

	for _, c := range st.Clients {
		if c.Network == "setup" {
			setup++
		} else {
			lan++
		}
	}

	oledText(img, shift, 0, "up "+up, false)
	oledText(img, shift, 1, "gw "+gw, false)
	oledText(img, shift, 2, fmt.Sprintf("lan %d  setup %d", lan, setup), false)
	oledText(img, shift, 3, spread(led1, led2), false)

	return img
}

// activeDelay is the active exit's last probe delay, or "".
func activeDelay(t *tunnel.Snapshot) string {
	for _, e := range t.Exits {
		if e.Active && e.DelayMS != nil && *e.DelayMS > 0 {
			return fmt.Sprintf("%dms", *e.DelayMS)
		}
	}

	return ""
}
