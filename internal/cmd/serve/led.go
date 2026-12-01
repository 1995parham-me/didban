package serve

import (
	"context"
	"log/slog"
	"time"

	"github.com/1995parham-me/didban/internal/infra/led"
	"github.com/1995parham-me/didban/internal/travel"
	"github.com/1995parham-me/didban/internal/tunnel"
)

// ledTick is the LEDs' time step; every pattern is a sequence of ticks.
const ledTick = 100 * time.Millisecond

// LED1 shows the tunnel, LED2 the travel node's uplink. Each pattern is one
// bit per tick, oldest first, repeated.
const (
	patternOff       = "off"
	patternUp        = "up"         // LED1 steady: the tunnel carries traffic
	patternBusy      = "busy"       // LED1 on, flickering faster the more data moves
	patternFailOpen  = "fail-open"  // LED1 slow blink: the selector is on direct
	patternDown      = "api-down"   // LED1 double flash: the tunnel's API does not answer
	patternExitsDown = "exits-down" // LED1 fast blink: the API answers, but no exit passes its probe
	patternPortal    = "portal"     // LED1 triple flash: the portal window lets the LAN out directly

	patternJoined    = "joined"    // LED2 steady: on a saved network with a good signal
	patternWeak      = "weak"      // LED2 slow blink: on a saved network, weak signal
	patternSetup     = "setup"     // LED2 double flash: the setup network is up
	patternSearching = "searching" // LED2 fast blink: looking for a saved network
)

var ledPatterns = map[string][]bool{
	patternOff:       {false},
	patternUp:        {true},
	patternFailOpen:  blink(10, 10),
	patternDown:      {true, false, true, false, false, false, false, false, false, false},
	patternExitsDown: blink(2, 2),
	patternPortal:    {true, false, true, false, true, false, false, false, false, false, false, false},
	patternJoined:    {true},
	patternWeak:      blink(10, 10),
	patternSetup:     {true, false, true, false, false, false, false, false, false, false},
	patternSearching: blink(2, 2),
}

// blink is on for on ticks, then off for off ticks.
func blink(on, off int) []bool {
	p := make([]bool, on+off)
	for i := range on {
		p[i] = true
	}

	return p
}

// ledPattern picks LED1's pattern from the tunnel and, on a travel node, the
// portal window, which wins: while it is open the LAN does not use the tunnel.
func ledPattern(t *tunnel.Snapshot, st *travel.State) (string, []bool) {
	switch {
	case st != nil && st.PortalUntil != nil:
		return patternPortal, ledPatterns[patternPortal]
	case t == nil || t.At.IsZero():
		return patternOff, ledPatterns[patternOff]
	case !t.OK:
		return patternDown, ledPatterns[patternDown]
	case t.FailOpen():
		return patternFailOpen, ledPatterns[patternFailOpen]
	case t.ExitsDown():
		return patternExitsDown, ledPatterns[patternExitsDown]
	}

	// Like a network card's light: off for one tick every n.
	n := 0

	switch rate := t.DownBps + t.UpBps; {
	case rate >= 1e6:
		n = 2
	case rate >= 1e5:
		n = 3
	case rate >= 1e3:
		n = 6
	}

	if n == 0 {
		return patternUp, ledPatterns[patternUp]
	}

	p := make([]bool, n)
	for i := 1; i < n; i++ {
		p[i] = true
	}

	return patternBusy, p
}

// led2Pattern picks LED2's pattern from the travel node's uplink; it is off
// on a node that is not a travel node.
func led2Pattern(st *travel.State) (string, []bool) {
	switch {
	case st == nil || st.At.IsZero():
		return patternOff, ledPatterns[patternOff]
	case st.Mode == travel.ModeSetup:
		return patternSetup, ledPatterns[patternSetup]
	case st.Mode == travel.ModeSearching:
		return patternSearching, ledPatterns[patternSearching]
	case st.Weak:
		return patternWeak, ledPatterns[patternWeak]
	}

	return patternJoined, ledPatterns[patternJoined]
}

// driveLEDs shows the tunnel on LED1 and the uplink on LED2 until ctx is
// done, then turns both off. Either may be missing.
func (s *server) driveLEDs(ctx context.Context, l *led.LED) {
	ticker := time.NewTicker(ledTick)
	defer ticker.Stop()

	defer func() {
		if l != nil {
			if err := l.Set(false); err != nil {
				slog.Warn("turning led1 off", "err", err)
			}
		}

		if err := s.st.SetLED2(false); err != nil {
			slog.Warn("turning led2 off", "err", err)
		}
	}()

	failing, failing2 := false, false
	last2 := -1

	for i := 0; ; i++ {
		var (
			snap *tunnel.Snapshot
			st   *travel.State
		)

		if s.tunnel != nil {
			t := s.tunnel.Snapshot()
			snap = &t
		}

		if s.travel != nil {
			t := s.travel.State()
			st = &t
		}

		if l != nil {
			name, p := ledPattern(snap, st)
			s.ledState.Store(name)

			err := l.Set(p[i%len(p)])
			failing = logOnce(ctx, failing, err, "led1 update failed")
		}

		if s.st.HasLED2() {
			name, p := led2Pattern(st)
			s.led2State.Store(name)

			// LED2 is an I²C write shared with the buzzer and the joystick:
			// write only when it changes.
			if on := p[i%len(p)]; last2 != boolInt(on) {
				err := s.st.SetLED2(on)
				failing2 = logOnce(ctx, failing2, err, "led2 update failed")

				if err == nil {
					last2 = boolInt(on)
				}
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// logOnce logs err the first time it appears after a success and returns
// whether the LED is failing now.
func logOnce(ctx context.Context, failing bool, err error, msg string) bool {
	if err != nil && !failing {
		slog.WarnContext(ctx, msg, "err", err)
	}

	return err != nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}

	return 0
}
