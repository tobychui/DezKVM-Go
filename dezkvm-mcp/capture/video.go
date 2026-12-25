package capture

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/textproto"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// mode is a picture size and rate to ask the card for.
type mode struct{ width, height, fps int }

// The card scales the remote screen to whatever is asked for, so this is about
// what the card can do and not about the remote computer.
var modes = []mode{{1920, 1080, 30}, {1920, 1080, 25}, {1280, 720, 30}, {}}

const (
	// The MS2109 shows black for a moment after it has been opened
	warmUp = 4 * time.Second
	// A frame has to arrive within this time once the card is running
	frameTimeout = 5 * time.Second
	restartPause = 2 * time.Second
	maxFrameSize = 32 << 20
)

// Video keeps the capture card running and hands out its latest frame. Opening
// the card takes seconds, far too long to do for every screenshot.
type Video struct {
	ffmpeg FFmpeg
	device Device
	args   func(m mode) []string // makes ffmpeg turn the device into JPEGs
	stop   context.CancelFunc
	done   chan struct{}

	mu      sync.Mutex
	frame   []byte // JPEG
	taken   time.Time
	size    image.Point
	pace    time.Duration // from one frame to the next, on average
	err     error         // why there is no picture, nil while there is
	changed chan struct{} // closed and replaced whenever one of the above changes
}

// OpenVideo starts capturing in the background and keeps trying when the card
// disappears. Use Frame to find out whether it works.
func OpenVideo(ffmpeg FFmpeg, device Device) *Video {
	return openVideo(ffmpeg, device, device.videoArgs)
}

func openVideo(ffmpeg FFmpeg, device Device, args func(m mode) []string) *Video {
	ctx, stop := context.WithCancel(context.Background())
	v := &Video{ffmpeg: ffmpeg, device: device, args: args, stop: stop, done: make(chan struct{}), changed: make(chan struct{})}
	go v.run(ctx)
	return v
}

// Close stops capturing and frees the card for other programs.
func (v *Video) Close() {
	v.stop()
	<-v.done
}

// Frame returns the first frame that arrives after the given time, as JPEG.
func (v *Video) Frame(ctx context.Context, after time.Time) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, frameTimeout+warmUp)
	defer cancel()
	for {
		v.mu.Lock()
		frame, taken, err, changed := v.frame, v.taken, v.err, v.changed
		v.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if taken.After(after) {
			return frame, nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, explain(v.device.Name, "")
		}
	}
}

// Size returns the size of the latest frame, zero before the first one.
func (v *Video) Size() (width, height int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.size.X, v.size.Y
}

// Delay returns how old the picture may already be when a frame arrives. The card,
// the system and ffmpeg each hold on to a frame or so. Measured on Windows and
// macOS, that adds up to four of them at any frame rate.
func (v *Video) Delay() time.Duration {
	v.mu.Lock()
	defer v.mu.Unlock()
	return 4 * v.pace
}

func (v *Video) update(change func()) {
	v.mu.Lock()
	defer v.mu.Unlock()
	change()
	close(v.changed)
	v.changed = make(chan struct{})
}

func (v *Video) run(ctx context.Context) {
	defer close(v.done)
	for next := 0; ctx.Err() == nil; {
		started, err := v.capture(ctx, modes[next])
		if ctx.Err() != nil {
			return
		}
		if !started && next < len(modes)-1 && !hopeless(err) {
			next++ // the card may not know this mode
			continue
		}
		pause := restartPause
		if started {
			// It has worked just now, so it may work again right away. Whoever
			// waits for a frame does not need to know.
			pause = restartPause / 10
		} else {
			next = 0
			v.update(func() { v.err = err })
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// hopeless tells errors apart that no other mode would change.
func hopeless(err error) bool {
	text := err.Error()
	return strings.Contains(text, "in use") || strings.Contains(text, "plugged in")
}

func (d Device) videoArgs(m mode) []string {
	var size []string
	if m.width > 0 {
		size = []string{"-video_size", fmt.Sprintf("%dx%d", m.width, m.height), "-framerate", strconv.Itoa(m.fps)}
	}
	if runtime.GOOS == "darwin" {
		// AVFoundation only delivers decoded pictures. Up to version 9.0.1 ffmpeg
		// picks the uncompressed format of the card, which has just 5 of them a
		// second in 1080p, whatever rate it is asked for.
		//
		// Each encoder thread would hold back another frame, and without
		// passthrough ffmpeg repeats old frames to fill up the frame rate.
		return slices.Concat([]string{"-f", "avfoundation"}, size, []string{"-i", d.ID + ":none"},
			[]string{"-fps_mode", "passthrough", "-c:v", "mjpeg", "-threads", "1", "-q:v", "3", "-pix_fmt", "yuvj422p"})
	}
	// The JPEGs of the card as they are
	return slices.Concat([]string{"-f", "dshow", "-vcodec", "mjpeg", "-rtbufsize", "64M"}, size,
		[]string{"-i", "video=" + d.ID, "-c:v", "copy"})
}

// capture runs ffmpeg until it stops. started tells whether it delivered at
// least one frame.
func (v *Video) capture(ctx context.Context, m mode) (started bool, err error) {
	args := []string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-fflags", "nobuffer"}
	args = append(args, v.args(m)...)
	args = append(args, "-flush_packets", "1", "-f", "mpjpeg", "pipe:1")

	cmd := v.ffmpeg.command(args...)
	var messages tail
	cmd.Stderr = &messages
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	ended, err := start(cmd)
	if err != nil {
		return false, fmt.Errorf("cannot run %s: %w", v.ffmpeg, err)
	}
	defer ended()
	defer context.AfterFunc(ctx, func() { cmd.Process.Kill() })()
	stuck := time.AfterFunc(frameTimeout+warmUp, func() { cmd.Process.Kill() })
	defer stuck.Stop()

	opened, black := time.Now(), true
	var last time.Time
	err = readFrames(stdout, func(frame []byte) {
		now := time.Now()
		info, err := jpeg.DecodeConfig(bytes.NewReader(frame))
		if err != nil {
			return // damaged in transit, there is another one coming
		}
		stuck.Reset(frameTimeout)
		if !last.IsZero() {
			v.measure(now.Sub(last))
		}
		last = now
		if black && now.Sub(opened) < warmUp && isBlack(frame) {
			return
		}
		black = false
		started = true
		v.update(func() {
			v.frame, v.taken, v.size, v.err = frame, now, image.Pt(info.Width, info.Height), nil
		})
	})
	cmd.Process.Kill()
	cmd.Wait()
	if message := messages.String(); message != "" || err == nil || errors.Is(err, io.EOF) {
		err = explain(v.device.Name, message)
	}
	return started, err
}

// measure updates the average pace with the time between two frames.
func (v *Video) measure(gap time.Duration) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.pace == 0 {
		v.pace = gap
	}
	v.pace += (gap - v.pace) / 8
}

// readFrames splits the output of ffmpeg's mpjpeg format, which puts a small
// header with the length in front of every JPEG.
func readFrames(r io.Reader, handle func(frame []byte)) error {
	in := textproto.NewReader(bufio.NewReaderSize(r, 1<<20))
	for {
		line, err := in.ReadLine()
		if err != nil {
			return err
		}
		if line == "" || line[0] != '-' {
			continue // up to the next "--ffmpeg"
		}
		header, err := in.ReadMIMEHeader()
		if err != nil {
			return err
		}
		length, err := strconv.Atoi(header.Get("Content-Length"))
		if err != nil || length <= 0 || length > maxFrameSize {
			return fmt.Errorf("unexpected output from ffmpeg: %v", header)
		}
		frame := make([]byte, length)
		if _, err := io.ReadFull(in.R, frame); err != nil {
			return err
		}
		handle(frame)
	}
}

// isBlack looks at a grid of points, which is enough to tell a blank screen from
// one with anything on it.
func isBlack(frame []byte) bool {
	decoded, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		return true
	}
	picture, ok := decoded.(*image.YCbCr)
	if !ok {
		return false
	}
	for y := picture.Rect.Min.Y; y < picture.Rect.Max.Y; y += 4 {
		for x := picture.Rect.Min.X; x < picture.Rect.Max.X; x += 4 {
			if picture.Y[picture.YOffset(x, y)] > 24 {
				return false
			}
		}
	}
	return true
}
