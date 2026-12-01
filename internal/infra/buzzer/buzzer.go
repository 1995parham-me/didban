// Package buzzer drives the active-low buzzer on the HAT's PCF8574 I/O
// expander (address 0x20). The expander idles at 0xff (all pins high) =
// silent; pulling the buzzer's pin low sounds it. The same chip carries LED2
// (also active-low), so the driver keeps one port value: LEDs set with SetLow
// stay as they are through every beep, and every other pin stays high (the
// joystick's inputs need that).
package buzzer

import (
	"fmt"
	"sync"
	"time"

	"periph.io/x/conn/v3/i2c"
)

// Addr is the PCF8574's I²C address on this HAT.
const Addr uint16 = 0x20

// silent is the idle port value: every pin high.
const silent = 0xff

// Buzzer is the HAT buzzer behind a PCF8574.
type Buzzer struct {
	dev *i2c.Dev
	// bit is the buzzer's pin mask.
	bit byte

	mu sync.Mutex
	// base is the port value while silent: every pin high except the LEDs
	// switched on with SetLow.
	base byte
}

// New returns a buzzer whose element is on the given PCF8574 bit (0–7) and
// leaves it silent.
func New(dev *i2c.Dev, bit int) (*Buzzer, error) {
	b := &Buzzer{dev: dev, bit: 1 << bit, base: silent}
	if err := b.Silence(); err != nil {
		return nil, err
	}

	return b, nil
}

// Silence writes the idle port value, stopping any sound.
func (b *Buzzer) Silence() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.write(b.base)
}

// Beep sounds the buzzer for d, then silences it.
func (b *Buzzer) Beep(d time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.write(b.base &^ b.bit); err != nil {
		return fmt.Errorf("buzzer: on: %w", err)
	}

	time.Sleep(d)

	return b.write(b.base)
}

// SetLow switches another active-low pin of the chip (LED2 is bit 4): on pulls
// it low. It never touches the buzzer's own pin.
func (b *Buzzer) SetLow(bit int, on bool) error {
	mask := byte(1) << bit
	if mask == b.bit {
		return fmt.Errorf("buzzer: bit %d is the buzzer", bit)
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	next := b.base | mask
	if on {
		next = b.base &^ mask
	}

	if next == b.base {
		return nil
	}

	b.base = next

	return b.write(next)
}

func (b *Buzzer) write(v byte) error {
	if err := b.dev.Tx([]byte{v}, nil); err != nil {
		return fmt.Errorf("buzzer: write port: %w", err)
	}

	return nil
}

// Pattern sounds count beeps of length on, separated by gaps of length off.
func (b *Buzzer) Pattern(count int, on, off time.Duration) error {
	for i := range count {
		if err := b.Beep(on); err != nil {
			return err
		}

		if i < count-1 {
			time.Sleep(off)
		}
	}

	return nil
}
