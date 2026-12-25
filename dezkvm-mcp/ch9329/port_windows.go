package ch9329

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type windowsPort struct{ handle windows.Handle }

func openPort(name string, baud int) (port, error) {
	// The prefix is required from COM10 on and harmless below
	path, err := windows.UTF16PtrFromString(`\\.\` + strings.TrimPrefix(name, `\\.\`))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	switch {
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return nil, fmt.Errorf("%s is in use by another program. Close the DezKVM page in your browser, or whatever else has it open", name)
	case errors.Is(err, windows.ERROR_FILE_NOT_FOUND):
		return nil, fmt.Errorf("%s does not exist, is the KVM still plugged in?", name)
	case err != nil:
		return nil, fmt.Errorf("cannot open %s: %w", name, err)
	}

	p := &windowsPort{handle}
	if err := p.configure(baud); err != nil {
		p.Close()
		return nil, fmt.Errorf("cannot set up %s: %w", name, err)
	}
	return p, nil
}

func (p *windowsPort) configure(baud int) error {
	state := windows.DCB{}
	state.DCBlength = uint32(unsafe.Sizeof(state))
	if err := windows.GetCommState(p.handle, &state); err != nil {
		return err
	}
	const binary = 0x01 // every flow control option stays off
	state.Flags = binary
	state.BaudRate = uint32(baud)
	state.ByteSize = 8
	state.Parity = windows.NOPARITY
	state.StopBits = windows.ONESTOPBIT
	if err := windows.SetCommState(p.handle, &state); err != nil {
		return err
	}

	// Return as soon as there is anything to read, or after 50 ms without
	const forever = 0xFFFFFFFF
	return windows.SetCommTimeouts(p.handle, &windows.CommTimeouts{
		ReadIntervalTimeout:        forever,
		ReadTotalTimeoutMultiplier: forever,
		ReadTotalTimeoutConstant:   uint32((50 * time.Millisecond).Milliseconds()),
		WriteTotalTimeoutConstant:  1000,
	})
}

func (p *windowsPort) Read(b []byte) (int, error) {
	var n uint32
	err := windows.ReadFile(p.handle, b, &n, nil)
	return int(n), err
}

func (p *windowsPort) Write(b []byte) (int, error) {
	var n uint32
	if err := windows.WriteFile(p.handle, b, &n, nil); err != nil {
		return int(n), err
	}
	if int(n) != len(b) {
		return int(n), errors.New("the serial port does not accept data")
	}
	return int(n), nil
}

func (p *windowsPort) discard() error {
	return windows.PurgeComm(p.handle, windows.PURGE_RXCLEAR)
}

func (p *windowsPort) Close() error { return windows.CloseHandle(p.handle) }

// Ports lists the serial ports that are present right now.
func Ports() ([]Port, error) {
	// {4d36e978-e325-11ce-bfc1-08002be10318} is the device class "Ports"
	class := windows.GUID{Data1: 0x4d36e978, Data2: 0xe325, Data3: 0x11ce, Data4: [8]byte{0xbf, 0xc1, 0x08, 0x00, 0x2b, 0xe1, 0x03, 0x18}}
	devices, err := windows.SetupDiGetClassDevsEx(&class, "", 0, windows.DIGCF_PRESENT, 0, "")
	if err != nil {
		return nil, fmt.Errorf("cannot list the serial ports: %w", err)
	}
	defer devices.Close()

	var ports []Port
	for i := 0; ; i++ {
		device, err := devices.EnumDeviceInfo(i)
		if err != nil {
			return ports, nil // no more
		}
		key, err := devices.OpenDevRegKey(device, windows.DICS_FLAG_GLOBAL, 0, windows.DIREG_DEV, windows.KEY_READ)
		if err != nil {
			continue
		}
		name, _, err := registry.Key(key).GetStringValue("PortName")
		registry.Key(key).Close()
		if err != nil || !strings.HasPrefix(name, "COM") {
			continue // a printer port
		}

		label := name
		if value, err := devices.DeviceRegistryProperty(device, windows.SPDRP_FRIENDLYNAME); err == nil {
			if friendly, ok := value.(string); ok && friendly != "" {
				label = friendly
			}
		}
		id, _ := devices.DeviceInstanceID(device)
		ports = append(ports, Port{
			Name:   name,
			Label:  label,
			Likely: strings.Contains(strings.ToUpper(id), "VID_1A86&PID_7523"),
		})
	}
}
