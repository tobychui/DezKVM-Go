// Package ch9329 drives the CH9329 chip of the KVM, which turns serial commands
// into a USB keyboard and mouse on the remote computer.
//
// Every command and every reply is one frame:
//
//	57 AB [address] [command] [length] [data...] [sum]
//
// Each keyboard or mouse frame carries the complete state of that device, so
// "release" is simply a frame with nothing pressed.
package ch9329

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

/* Commands */
const (
	cmdGetInfo       = 0x01
	cmdKeyboard      = 0x02
	cmdMouseAbsolute = 0x04
	cmdMouseRelative = 0x05
	cmdReset         = 0x0F
)

/* Mouse buttons, as reported over USB */
const (
	ButtonLeft   = 0x01
	ButtonRight  = 0x02
	ButtonMiddle = 0x04
)

// MaxPointer is the largest absolute mouse coordinate, at the right and the
// bottom edge of the screen.
const MaxPointer = 4095

// BaudRates are the speeds a DezKVM is found at: 115200 when it has been
// configured, 9600 as the chip leaves the factory.
var BaudRates = []int{115200, 9600}

const (
	replyTimeout = 500 * time.Millisecond
	bootTime     = 1500 * time.Millisecond // until USB is back after a reset

	maxData = 64 // longest reply according to the data sheet
)

// ErrNoReply means the port works but nothing on it speaks CH9329.
var ErrNoReply = errors.New("no reply from the CH9329")

// port is an open serial port. Read returns 0 bytes when nothing arrives for a
// short while.
type port interface {
	io.ReadWriteCloser
	discard() error // drops input nobody has read yet
}

// Device is an open CH9329. It is safe for use by several goroutines.
type Device struct {
	open func() (port, error)

	mu   sync.Mutex
	port port // nil after a failure, the next command opens it again
}

// Info is what the chip knows about itself and the remote computer.
type Info struct {
	Version    string
	Connected  bool // the remote computer has recognised the USB device
	NumLock    bool
	CapsLock   bool
	ScrollLock bool
}

// Open opens a serial port and checks that a CH9329 answers on it.
func Open(name string, baud int) (*Device, Info, error) {
	d := &Device{open: func() (port, error) { return openPort(name, baud) }}
	info, err := d.Info()
	if err != nil {
		d.Close()
		return nil, Info{}, err
	}
	return d, info, nil
}

// Find opens a serial port at whichever speed the chip answers.
func Find(name string) (d *Device, info Info, baud int, err error) {
	for _, baud = range BaudRates {
		if d, info, err = Open(name, baud); !errors.Is(err, ErrNoReply) {
			return d, info, baud, err
		}
	}
	return nil, Info{}, 0, err
}

func (d *Device) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.drop()
}

func (d *Device) drop() error {
	if d.port == nil {
		return nil
	}
	err := d.port.Close()
	d.port = nil
	return err
}

// Info asks the chip for its status. It does not touch the remote computer.
func (d *Device) Info() (Info, error) {
	reply, err := d.command(cmdGetInfo, nil, 2)
	if err != nil {
		return Info{}, err
	}
	if len(reply) < 3 {
		return Info{}, fmt.Errorf("unexpected status % X from the CH9329", reply)
	}
	return Info{
		Version:    fmt.Sprintf("%d.%d", reply[0]>>4, reply[0]&0x0F),
		Connected:  reply[1] == 0x01,
		NumLock:    reply[2]&0x01 != 0,
		CapsLock:   reply[2]&0x02 != 0,
		ScrollLock: reply[2]&0x04 != 0,
	}, nil
}

// Keyboard holds down exactly these modifiers and keys (USB usage IDs, at most
// six) and releases everything else.
func (d *Device) Keyboard(modifiers byte, keys ...byte) error {
	if len(keys) > 6 {
		return errors.New("a USB keyboard cannot report more than 6 keys at once")
	}
	data := make([]byte, 8)
	data[0] = modifiers
	copy(data[2:], keys)
	return d.report(cmdKeyboard, data, 2)
}

// MouseAbsolute places the pointer, from 0 to MaxPointer in both directions,
// and holds down exactly these buttons.
func (d *Device) MouseAbsolute(x, y int, buttons byte) error {
	x, y = min(max(x, 0), MaxPointer), min(max(y, 0), MaxPointer)
	return d.report(cmdMouseAbsolute, []byte{0x02, buttons, byte(x), byte(x >> 8), byte(y), byte(y >> 8), 0}, 2)
}

// MouseRelative moves the pointer by up to 127 steps and turns the wheel,
// positive is up. It is sent only once: unlike the other reports, a second one
// would add to the first.
func (d *Device) MouseRelative(dx, dy int8, buttons byte, wheel int8) error {
	return d.report(cmdMouseRelative, []byte{0x01, buttons, byte(dx), byte(dy), byte(wheel)}, 1)
}

// ReleaseAll lets go of every key and mouse button.
func (d *Device) ReleaseAll() error {
	return errors.Join(d.Keyboard(0), d.MouseRelative(0, 0, 0, 0))
}

// Reset restarts the chip, which unplugs and replugs the keyboard and mouse as
// far as the remote computer is concerned.
func (d *Device) Reset() error {
	if err := d.report(cmdReset, nil, 2); err != nil {
		return err
	}
	time.Sleep(bootTime)
	return d.ReleaseAll()
}

// report sends a command that is answered with a status byte.
func (d *Device) report(cmd byte, data []byte, attempts int) error {
	reply, err := d.command(cmd, data, attempts)
	if err != nil {
		return err
	}
	if len(reply) > 0 && reply[0] != 0 {
		return statusError(reply[0])
	}
	return nil
}

// refusal is an answer from the chip, as opposed to a problem with the port.
type refusal struct{ error }

func statusError(code byte) error {
	reason := map[byte]string{
		0xE1: "it did not receive the whole command in time",
		0xE2: "wrong header",
		0xE3: "unknown command",
		0xE4: "wrong checksum",
		0xE5: "invalid parameter",
		0xE6: "it could not carry out the command, the remote computer may be off or its USB cable disconnected",
	}[code]
	if reason == "" {
		reason = "unknown reason"
	}
	return refusal{fmt.Errorf("the CH9329 refused the command: %s (%02X)", reason, code)}
}

// command sends a frame and returns the data of the reply.
func (d *Device) command(cmd byte, data []byte, attempts int) (reply []byte, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for ; attempts > 0; attempts-- {
		if reply, err = d.exchange(cmd, data); err == nil {
			return reply, nil
		}
		if !errors.Is(err, ErrNoReply) && !errors.As(err, new(refusal)) {
			d.drop() // the adapter has been unplugged, or never opened
		}
	}
	return nil, err
}

func (d *Device) exchange(cmd byte, data []byte) ([]byte, error) {
	if d.port == nil {
		opened, err := d.open()
		if err != nil {
			return nil, err
		}
		d.port = opened
	}
	if err := d.port.discard(); err != nil {
		return nil, err
	}
	if _, err := d.port.Write(encode(cmd, data)); err != nil {
		return nil, err
	}

	var received []byte
	buffer := make([]byte, 256)
	for deadline := time.Now().Add(replyTimeout); time.Now().Before(deadline); {
		n, err := d.port.Read(buffer)
		if err != nil {
			return nil, err
		}
		received = append(received, buffer[:n]...)
		for {
			got, payload, rest, ok := decode(received)
			if !ok {
				break
			}
			received = rest
			switch got {
			case cmd | 0x80:
				return payload, nil
			case cmd | 0xC0:
				if len(payload) == 0 {
					payload = []byte{0}
				}
				return nil, statusError(payload[0])
			}
			// Anything else is a late reply to an earlier command
		}
	}
	return nil, ErrNoReply
}

func encode(cmd byte, data []byte) []byte {
	frame := append([]byte{0x57, 0xAB, 0x00, cmd, byte(len(data))}, data...)
	return append(frame, sum(frame))
}

// decode takes the first complete frame out of received.
func decode(received []byte) (cmd byte, data, rest []byte, ok bool) {
	for {
		start := bytes.Index(received, []byte{0x57, 0xAB})
		if start < 0 || len(received) < start+6 {
			return 0, nil, nil, false
		}
		frame := received[start:]
		end := 5 + int(frame[4])
		if frame[2] != 0 || frame[4] > maxData {
			received = frame[2:] // noise, do not wait for the rest of it
			continue
		}
		if len(frame) <= end {
			return 0, nil, nil, false
		}
		if sum(frame[:end]) == frame[end] {
			return frame[3], frame[5:end], frame[end+1:], true
		}
		received = frame[2:] // not a frame after all, look further
	}
}

func sum(b []byte) (total byte) {
	for _, v := range b {
		total += v
	}
	return total
}
