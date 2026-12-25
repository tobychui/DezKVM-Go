package ch9329

// Port is a serial port of this computer.
type Port struct {
	Name   string // what Open takes, such as COM3 or /dev/cu.usbserial-10
	Label  string // what to show to the user
	Likely bool   // looks like the CH340 of a DezKVM
}
