package capture

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"time"
)

// SampleRate of the recordings. Speech models want 16 kHz mono, and more would
// only make the answer larger.
const SampleRate = 16000

// Audio records from the capture card's sound input.
type Audio struct {
	FFmpeg FFmpeg
	Device Device
}

// Record returns the sound of the next few seconds as 16 bit mono samples.
func (a *Audio) Record(ctx context.Context, duration time.Duration) ([]int16, error) {
	input := []string{"-f", "dshow", "-i", "audio=" + a.Device.ID}
	if runtime.GOOS == "darwin" {
		input = []string{"-f", "avfoundation", "-i", "none:" + a.Device.ID}
	}
	args := append([]string{"-hide_banner", "-loglevel", "warning", "-nostdin"}, input...)
	args = append(args, "-t", strconv.FormatFloat(duration.Seconds(), 'f', 2, 64),
		"-vn", "-ac", "1", "-ar", strconv.Itoa(SampleRate), "-f", "s16le", "pipe:1")

	cmd := a.FFmpeg.command(args...)
	var out bytes.Buffer
	var messages tail
	cmd.Stdout, cmd.Stderr = &out, &messages
	ended, err := start(cmd)
	if err != nil {
		return nil, fmt.Errorf("cannot run %s: %w", a.FFmpeg, err)
	}
	defer ended()
	// Opening the device takes a moment too
	limit, cancel := context.WithTimeout(ctx, duration+8*time.Second)
	defer cancel()
	defer context.AfterFunc(limit, func() { cmd.Process.Kill() })()
	cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	samples := make([]int16, out.Len()/2)
	if len(samples) == 0 {
		return nil, explain(a.Device.Name, messages.String())
	}
	binary.Decode(out.Bytes(), binary.LittleEndian, samples)
	return samples, nil
}

// Loudness returns the average level in dBFS: 0 is as loud as it gets, and
// below about -60 nothing is audible.
func Loudness(samples []int16) float64 {
	var energy float64
	for _, s := range samples {
		energy += float64(s) * float64(s)
	}
	return 10 * math.Log10(energy/float64(max(len(samples), 1))/(32768*32768)+1e-10)
}

// WAV wraps samples into a file any program can play.
func WAV(samples []int16) []byte {
	size := uint32(len(samples) * 2)
	var out bytes.Buffer
	out.WriteString("RIFF")
	binary.Write(&out, binary.LittleEndian, 36+size)
	out.WriteString("WAVEfmt ")
	binary.Write(&out, binary.LittleEndian, struct {
		Size             uint32
		Format, Channels uint16
		Rate, ByteRate   uint32
		Align, Bits      uint16
	}{16, 1, 1, SampleRate, SampleRate * 2, 2, 16})
	out.WriteString("data")
	binary.Write(&out, binary.LittleEndian, size)
	binary.Write(&out, binary.LittleEndian, samples)
	return out.Bytes()
}
