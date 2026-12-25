package ch9329

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

type darwinPort struct{ fd int }

func openPort(name string, baud int) (port, error) {
	// Without O_NONBLOCK the open call can wait for a modem carrier signal
	fd, err := unix.Open(name, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.EBUSY):
		return nil, busyError(name)
	case errors.Is(err, unix.ENOENT):
		return nil, fmt.Errorf("%s does not exist, is the KVM still plugged in?", name)
	case err != nil:
		return nil, fmt.Errorf("cannot open %s: %w", name, err)
	}

	p := &darwinPort{fd}
	if err := p.configure(baud); err != nil {
		p.Close()
		if errors.Is(err, unix.EBUSY) {
			return nil, busyError(name)
		}
		return nil, fmt.Errorf("cannot set up %s: %w", name, err)
	}
	return p, nil
}

func busyError(name string) error {
	return fmt.Errorf("%s is in use by another program. Close the DezKVM page in your browser, or whatever else has it open", name)
}

func (p *darwinPort) configure(baud int) error {
	// Keep others out, like Windows does. Two programs reading from the same
	// port would steal each other's replies.
	if err := unix.IoctlSetInt(p.fd, unix.TIOCEXCL, 0); err != nil {
		return err
	}
	state, err := unix.IoctlGetTermios(p.fd, unix.TIOCGETA)
	if err != nil {
		return err
	}
	// Raw bytes, 8 data bits, no parity, 1 stop bit, no flow control
	state.Iflag = 0
	state.Oflag = 0
	state.Lflag = 0
	state.Cflag = unix.CS8 | unix.CREAD | unix.CLOCAL
	state.Ispeed = uint64(baud)
	state.Ospeed = uint64(baud)
	// Return as soon as there is anything to read, or after 100 ms without
	state.Cc[unix.VMIN] = 0
	state.Cc[unix.VTIME] = 1
	if err := unix.IoctlSetTermios(p.fd, unix.TIOCSETA, state); err != nil {
		return err
	}
	return unix.SetNonblock(p.fd, false)
}

func (p *darwinPort) Read(b []byte) (int, error) {
	for {
		n, err := unix.Read(p.fd, b)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return max(n, 0), err
	}
}

func (p *darwinPort) Write(b []byte) (int, error) {
	written := 0
	for written < len(b) {
		n, err := unix.Write(p.fd, b[written:])
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return written, err
		}
		written += n
	}
	return written, nil
}

func (p *darwinPort) discard() error {
	return unix.IoctlSetPointerInt(p.fd, unix.TIOCFLUSH, 1) // FREAD, input only
}

func (p *darwinPort) Close() error { return unix.Close(p.fd) }

// Ports lists the serial ports that are present right now.
func Ports() ([]Port, error) {
	paths, err := filepath.Glob("/dev/cu.*")
	if err != nil {
		return nil, err
	}
	var ports []Port
	for _, path := range paths {
		name := strings.ToLower(strings.TrimPrefix(path, "/dev/cu."))
		if strings.HasPrefix(name, "bluetooth") || strings.HasPrefix(name, "debug-") || strings.HasPrefix(name, "wlan-") {
			continue // built in, never a KVM
		}
		ports = append(ports, Port{
			Name:  path,
			Label: path,
			// usbserial-10 with Apple's CH340 driver, wchusbserial10 with WCH's
			Likely: strings.Contains(name, "usbserial"),
		})
	}
	return ports, nil
}
