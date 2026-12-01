package serve

import (
	"testing"
	"time"

	"github.com/1995parham-me/didban/internal/travel"
	"github.com/1995parham-me/didban/internal/tunnel"
)

func TestLED1ShowsPortalAndDeadExits(t *testing.T) {
	t.Parallel()

	now := time.Now()
	zero, ok := 0, 180
	dead := &tunnel.Snapshot{At: now, OK: true, Exits: []tunnel.Exit{{Name: "hy2-home", DelayMS: &zero}, {Name: "trojan-arvan"}}}
	live := &tunnel.Snapshot{At: now, OK: true, Exits: []tunnel.Exit{{Name: "hy2-home", DelayMS: &zero}, {Name: "trojan-arvan", DelayMS: &ok, Active: true}}}
	end := now.Add(time.Minute)

	for name, c := range map[string]struct {
		snap *tunnel.Snapshot
		st   *travel.State
		want string
	}{
		"every exit fails":      {dead, nil, patternExitsDown},
		"one exit answers":      {live, nil, patternUp},
		"portal wins":           {live, &travel.State{PortalUntil: &end}, patternPortal},
		"portal over dead exit": {dead, &travel.State{PortalUntil: &end}, patternPortal},
	} {
		if got, p := ledPattern(c.snap, c.st); got != c.want || len(p) == 0 {
			t.Errorf("%s: got %s, want %s", name, got, c.want)
		}
	}
}

func TestLED2ShowsTheUplink(t *testing.T) {
	t.Parallel()

	now := time.Now()

	for name, c := range map[string]struct {
		st   *travel.State
		want string
	}{
		"not a travel node": {nil, patternOff},
		"joined":            {&travel.State{At: now, Mode: travel.ModeUplink, Signal: 80}, patternJoined},
		"weak":              {&travel.State{At: now, Mode: travel.ModeUplink, Signal: 20, Weak: true}, patternWeak},
		"setup":             {&travel.State{At: now, Mode: travel.ModeSetup}, patternSetup},
		"searching":         {&travel.State{At: now, Mode: travel.ModeSearching}, patternSearching},
	} {
		if got, p := led2Pattern(c.st); got != c.want || len(p) == 0 {
			t.Errorf("%s: got %s, want %s", name, got, c.want)
		}
	}
}

func TestNetworkScreenIsDrawn(t *testing.T) {
	t.Parallel()

	st := travel.State{Clients: []travel.Client{{Network: "lan"}, {Network: "setup"}}}
	if lightUp(t, networkScreen(time.Now(), st, "led1 up", "led2 joined")) == 0 {
		t.Error("the network screen is empty")
	}
}
