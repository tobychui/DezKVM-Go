package ch9329

import (
	"bytes"
	"errors"
	"slices"
	"testing"
)

// fakePort is a serial port with a CH9329 on it.
type fakePort struct {
	sent   [][]byte
	answer func(frame []byte) ([]byte, error)
	unread []byte
	closed bool
}

func (p *fakePort) Write(b []byte) (int, error) {
	p.sent = append(p.sent, bytes.Clone(b))
	reply, err := p.answer(b)
	p.unread = append(p.unread, reply...)
	return len(b), err
}

func (p *fakePort) Read(b []byte) (int, error) {
	n := copy(b[:min(len(b), 3)], p.unread) // in small pieces, like a real one
	p.unread = p.unread[n:]
	return n, nil
}

func (p *fakePort) discard() error { p.unread = nil; return nil }
func (p *fakePort) Close() error   { p.closed = true; return nil }

func accept(frame []byte) ([]byte, error) { return encode(frame[3]|0x80, []byte{0}), nil }

func device(ports ...*fakePort) *Device {
	return &Device{open: func() (port, error) {
		if len(ports) == 0 {
			return nil, errors.New("unplugged")
		}
		next := ports[0]
		ports = ports[1:]
		return next, nil
	}}
}

func TestFrames(t *testing.T) {
	p := &fakePort{answer: accept}
	d := device(p)
	d.Keyboard(0x02, 0x04)
	d.MouseAbsolute(0x0123, 9999, ButtonRight)
	d.MouseRelative(-1, 2, ButtonLeft, -3)
	want := [][]byte{
		{0x57, 0xAB, 0, 0x02, 8, 0x02, 0, 0x04, 0, 0, 0, 0, 0, 0x12},
		{0x57, 0xAB, 0, 0x04, 7, 0x02, 0x02, 0x23, 0x01, 0xFF, 0x0F, 0, 0x43},
		{0x57, 0xAB, 0, 0x05, 5, 0x01, 0x01, 0xFF, 0x02, 0xFD, 0x0C},
	}
	if !slices.EqualFunc(p.sent, want, bytes.Equal) {
		t.Errorf("sent\n% X\nwant\n% X", p.sent, want)
	}
	if d.Keyboard(0, 1, 2, 3, 4, 5, 6, 7) == nil {
		t.Error("accepts 7 keys")
	}
}

func TestInfo(t *testing.T) {
	d := device(&fakePort{answer: func([]byte) ([]byte, error) {
		// Noise and a late reply come first
		noise := append([]byte{0x00, 0x57, 0xAB, 0x57}, encode(0x82, []byte{0})...)
		return append(noise, encode(0x81, []byte{0x31, 0x01, 0x02, 0, 0, 0, 0, 0})...), nil
	}})
	info, err := d.Info()
	if want := (Info{Version: "3.1", Connected: true, CapsLock: true}); err != nil || info != want {
		t.Errorf("%+v, %v", info, err)
	}
}

func TestRefusedCommand(t *testing.T) {
	for name, reply := range map[string][]byte{"error reply": encode(0xC2, []byte{0xE4}), "error status": encode(0x82, []byte{0xE4})} {
		p := &fakePort{answer: func([]byte) ([]byte, error) { return reply, nil }}
		if err := device(p).Keyboard(0); !errors.As(err, new(refusal)) || p.closed {
			t.Errorf("%s: %v, port closed: %t", name, err, p.closed)
		}
	}
}

func TestSilence(t *testing.T) {
	p := &fakePort{answer: func([]byte) ([]byte, error) { return nil, nil }}
	if err := device(p).MouseRelative(5, 0, 0, 0); !errors.Is(err, ErrNoReply) || len(p.sent) != 1 {
		t.Errorf("a relative movement was sent %d times: %v", len(p.sent), err)
	}
	p.sent = nil
	if err := device(p).Keyboard(0); !errors.Is(err, ErrNoReply) || len(p.sent) != 2 {
		t.Errorf("a keyboard report was sent %d times: %v", len(p.sent), err)
	}
}

func TestReconnect(t *testing.T) {
	broken := &fakePort{answer: func([]byte) ([]byte, error) { return nil, errors.New("gone") }}
	d := device(broken, &fakePort{answer: accept})
	if err := d.Keyboard(0); err != nil || !broken.closed {
		t.Errorf("did not recover: %v", err)
	}
}
