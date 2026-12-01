// Package station composes the individual I²C drivers into one sensor station:
// it opens the bus, builds the enabled sensors and the LCD, reads them all
// into a sensor.Reading, and renders text to the display. Per-sensor failures
// are logged and skipped rather than failing the whole read, so one dead chip
// does not blind the others.
package station

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"periph.io/x/conn/v3/i2c"

	"github.com/1995parham-me/didban/internal/config"
	"github.com/1995parham-me/didban/internal/infra/bmp180"
	"github.com/1995parham-me/didban/internal/infra/buzzer"
	"github.com/1995parham-me/didban/internal/infra/ds18b20"
	"github.com/1995parham-me/didban/internal/infra/ds3231"
	"github.com/1995parham-me/didban/internal/infra/i2cbus"
	"github.com/1995parham-me/didban/internal/infra/joystick"
	"github.com/1995parham-me/didban/internal/infra/lcd"
	"github.com/1995parham-me/didban/internal/infra/pcf8591"
	"github.com/1995parham-me/didban/internal/sensor"
)

// Station is a live sensor HAT. Build it with New and release the bus with
// Close. It is safe for concurrent use: every bus access holds mu, so a beep
// from the web page cannot interleave with a sensor poll.
type Station struct {
	mu   sync.Mutex
	cfg  config.Config
	bus  i2c.BusCloser
	bmp  *bmp180.Sensor
	rtc  *ds3231.Clock
	adc  *pcf8591.ADC
	lcd  *lcd.Display
	buzz *buzzer.Buzzer
	// led2 is LED2's bit on the buzzer's chip, or -1 when it is off.
	led2 int
	joy  *joystick.Joystick
	loc  *time.Location

	// probes is how many DS18B20s the last read found (under mu).
	probes int
}

// New opens the bus and constructs every enabled component. A sensor that
// fails to initialize is logged and left out rather than failing New, so the
// station still serves whatever hardware is present.
func New(cfg config.Config) (*Station, error) {
	bus, err := i2cbus.Open(cfg.I2C.Bus)
	if err != nil {
		return nil, err
	}

	s := &Station{cfg: cfg, bus: bus, loc: cfg.Location(), led2: -1}
	if cfg.LED2.Enabled {
		s.led2 = cfg.LED2.Bit
	}

	if cfg.BMP180.Enabled {
		if bmp, err := bmp180.New(i2cbus.Dev(bus, cfg.BMP180.Address)); err != nil {
			slog.Warn("bmp180 unavailable", "err", err)
		} else {
			s.bmp = bmp
		}
	}

	if cfg.DS3231.Enabled {
		s.rtc = ds3231.New(i2cbus.Dev(bus, cfg.DS3231.Address))
	}

	if cfg.ADC.Enabled {
		s.adc = pcf8591.New(i2cbus.Dev(bus, cfg.ADC.Address))
	}

	if cfg.Buzzer.Enabled {
		// New leaves the buzzer silent; a failure here only costs the beep
		// feature, so log and continue.
		if bz, err := buzzer.New(i2cbus.Dev(bus, cfg.Buzzer.Address), cfg.Buzzer.Bit); err != nil {
			slog.Warn("buzzer unavailable", "err", err)
		} else {
			s.buzz = bz
		}
	}

	if cfg.Joystick.Enabled {
		// A missing centre key leaves the four directions working.
		j, err := joystick.New(i2cbus.Dev(bus, cfg.Joystick.Address), cfg.Joystick.Center)
		if err != nil {
			slog.Warn("joystick centre key unavailable", "err", err)
		}

		s.joy = j
	}

	if cfg.LCD.Enabled {
		d := lcd.New(i2cbus.Dev(bus, cfg.LCD.Address), cfg.LCD.Cols, cfg.LCD.Rows)
		d.Backlight(cfg.LCD.Backlight)
		if err := d.Init(); err != nil {
			slog.Warn("lcd unavailable", "err", err)
		} else {
			s.lcd = d
		}
	}

	return s, nil
}

// Read polls every available sensor once.
func (s *Station) Read(ctx context.Context) sensor.Reading {
	r := s.readBus(ctx)

	// The probes are on the kernel's 1-Wire bus, not I²C, and take up to
	// ~750 ms each, so they are read without holding the bus lock.
	if s.cfg.DS18B20.Enabled {
		probes, err := ds18b20.Read(s.cfg.DS18B20.Dir)
		if err != nil {
			slog.WarnContext(ctx, "ds18b20 read failed", "err", err)
		}

		r.Probes = probes

		s.mu.Lock()
		s.probes = len(probes)
		s.mu.Unlock()
	}

	return r
}

// readBus polls the I²C sensors under the bus lock.
func (s *Station) readBus(ctx context.Context) sensor.Reading {
	s.mu.Lock()
	defer s.mu.Unlock()

	r := sensor.Reading{At: time.Now()}

	if s.bmp != nil {
		if t, p, err := s.bmp.Read(); err != nil {
			slog.WarnContext(ctx, "bmp180 read failed", "err", err)
		} else {
			r.TemperatureC, r.PressurePa = &t, &p
		}
	}

	if s.rtc != nil {
		if t, err := s.rtc.Temperature(); err != nil {
			slog.WarnContext(ctx, "ds3231 temperature read failed", "err", err)
		} else {
			r.RTCTemperatureC = &t
		}

		if now, err := s.rtc.Time(s.loc); err != nil {
			slog.WarnContext(ctx, "ds3231 time read failed", "err", err)
		} else {
			r.RTCTime = &now
		}
	}

	if s.adc != nil {
		if raw, err := s.adc.Read(); err != nil {
			slog.WarnContext(ctx, "pcf8591 read failed", "err", err)
		} else {
			for i, v := range raw {
				r.ADC = append(r.ADC, sensor.ADCChannel{
					Index: i,
					Label: s.label(i),
					Raw:   v,
					Volts: float64(v) / 255.0 * s.cfg.ADC.VRef,
				})
			}
		}
	}

	return r
}

// Sensors reports which components were found and are in use, by name. The
// DS18B20 counts as found when the last read saw at least one probe.
func (s *Station) Sensors() map[string]bool {
	s.mu.Lock()
	probes := s.probes
	s.mu.Unlock()

	return map[string]bool{
		"bmp180":   s.bmp != nil,
		"ds3231":   s.rtc != nil,
		"pcf8591":  s.adc != nil,
		"buzzer":   s.buzz != nil,
		"led2":     s.HasLED2(),
		"joystick": s.joy != nil,
		"ds18b20":  probes > 0,
		"lcd":      s.lcd != nil,
	}
}

// HasJoystick reports whether the joystick is enabled.
func (s *Station) HasJoystick() bool { return s.joy != nil }

// Held returns the joystick keys pressed now.
func (s *Station) Held() ([]sensor.Key, error) {
	if s.joy == nil {
		return nil, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	held, err := s.joy.Held()
	if err != nil {
		return nil, fmt.Errorf("station: joystick: %w", err)
	}

	return held, nil
}

// HasBuzzer reports whether a usable buzzer was found.
func (s *Station) HasBuzzer() bool { return s.buzz != nil }

// HasLCD reports whether a usable LCD was found.
func (s *Station) HasLCD() bool { return s.lcd != nil }

// ShowLines writes lines to the LCD, one per row. It is a no-op when no LCD
// was found.
func (s *Station) ShowLines(lines []string) error {
	if s.lcd == nil {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.lcd.Lines(lines); err != nil {
		return fmt.Errorf("station: write lcd: %w", err)
	}

	return nil
}

// HasLED2 reports whether LED2 can be driven: it sits on the buzzer's chip.
func (s *Station) HasLED2() bool { return s.buzz != nil && s.led2 >= 0 }

// SetLED2 switches LED2. It is a no-op without the chip.
func (s *Station) SetLED2(on bool) error {
	if !s.HasLED2() {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.buzz.SetLow(s.led2, on); err != nil {
		return fmt.Errorf("station: led2: %w", err)
	}

	return nil
}

// Beep sounds the buzzer for d. It is a no-op when no buzzer is configured.
func (s *Station) Beep(d time.Duration) error {
	if s.buzz == nil {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.buzz.Beep(d); err != nil {
		return fmt.Errorf("station: beep: %w", err)
	}

	return nil
}

// SetClock writes t to the DS3231 in the configured timezone.
func (s *Station) SetClock(t time.Time) error {
	if s.rtc == nil {
		return errors.New("station: no ds3231 configured")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.rtc.SetTime(t, s.loc); err != nil {
		return fmt.Errorf("station: set clock: %w", err)
	}

	return nil
}

// Close silences the buzzer and releases the bus.
func (s *Station) Close() error {
	if s.buzz != nil {
		if err := s.buzz.Silence(); err != nil {
			slog.Warn("silencing buzzer on close", "err", err)
		}
	}

	if err := s.bus.Close(); err != nil {
		return fmt.Errorf("station: close bus: %w", err)
	}

	return nil
}

func (s *Station) label(i int) string {
	if i < len(s.cfg.ADC.Labels) {
		return s.cfg.ADC.Labels[i]
	}

	return fmt.Sprintf("ain%d", i)
}
