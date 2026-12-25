package capture

import (
	"bytes"
	"context"
	"image/jpeg"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	directShowOld = `[dshow @ 00000121ef7cce00] DirectShow video devices (some may be both video and audio devices)
[dshow @ 00000121ef7cce00]  "USB Video"
[dshow @ 00000121ef7cce00]     Alternative name "@device_pnp_\\?\usb#vid_534d&pid_2109&mi_00#8&2ea53ffa&0&0000#{65e8773d}\global"
[dshow @ 00000121ef7cce00]  "OBS Virtual Camera"
[dshow @ 00000121ef7cce00]     Alternative name "@device_sw_{860BB310}\{A3FCE0F5}"
[dshow @ 00000121ef7cce00] DirectShow audio devices
[dshow @ 00000121ef7cce00]  "數位音效介面 (USB Digital Audio)"
[dshow @ 00000121ef7cce00]     Alternative name "@device_cm_{33D9A762}\wave_{CC6B9DB3}"
dummy: Immediate exit requested
`
	directShowNew = `[dshow @ 000001] "USB Video" (video)
[dshow @ 000001]   Alternative name "@device_pnp_\\?\usb#vid_534d&pid_2109&mi_00#8&2ea53ffa&0&0000#{65e8773d}\global"
[dshow @ 000001] "OBS Virtual Camera" (none)
[dshow @ 000001]   Alternative name "@device_sw_{860BB310}\{A3FCE0F5}"
[dshow @ 000001] "數位音效介面 (USB Digital Audio)" (audio)
[dshow @ 000001]   Alternative name "@device_cm_{33D9A762}\wave_{CC6B9DB3}"
[in#0 @ 000002] Error opening input: Immediate exit requested
`
	avFoundation = `[AVFoundation indev @ 0x14f704ea0] AVFoundation video devices:
[AVFoundation indev @ 0x14f704ea0] [0] FaceTime HD Camera
[AVFoundation indev @ 0x14f704ea0] [1] USB Video
[AVFoundation indev @ 0x14f704ea0] [2] Capture screen 0
[AVFoundation indev @ 0x14f704ea0] AVFoundation audio devices:
[AVFoundation indev @ 0x14f704ea0] [0] MacBook Pro Microphone
[AVFoundation indev @ 0x14f704ea0] [1] USB Digital Audio
: Input/output error
`
)

func TestDeviceLists(t *testing.T) {
	const card = `@device_pnp_\\?\usb#vid_534d&pid_2109&mi_00#8&2ea53ffa&0&0000#{65e8773d}\global`
	const sound = `@device_cm_{33D9A762}\wave_{CC6B9DB3}`
	obs := Device{ID: `@device_sw_{860BB310}\{A3FCE0F5}`, Name: "OBS Virtual Camera"}
	usbVideo := Device{ID: card, Name: "USB Video", Likely: true}
	usbAudio := Device{ID: sound, Name: "數位音效介面 (USB Digital Audio)", Likely: true}
	for name, test := range map[string]struct {
		parse        func(string) (video, audio []Device)
		output       string
		video, audio []Device
	}{
		"DirectShow, old ffmpeg": {parseDirectShow, directShowOld, []Device{usbVideo, obs}, []Device{usbAudio}},
		"DirectShow, new ffmpeg": {parseDirectShow, directShowNew, []Device{usbVideo}, []Device{usbAudio}},
		"AVFoundation": {parseAVFoundation, avFoundation,
			[]Device{{"FaceTime HD Camera", "FaceTime HD Camera", false}, {"USB Video", "USB Video", true}},
			[]Device{{"MacBook Pro Microphone", "MacBook Pro Microphone", false}, {"USB Digital Audio", "USB Digital Audio", true}}},
	} {
		for _, ending := range []string{"\n", "\r\n"} {
			video, audio := test.parse(strings.ReplaceAll(test.output, "\n", ending))
			if !slices.Equal(video, test.video) || !slices.Equal(audio, test.audio) {
				t.Errorf("%s: got %+v and %+v", name, video, audio)
			}
		}
	}
}

// video plays one of ffmpeg's test pictures instead of a capture card.
func video(t *testing.T, source func(m mode) string) *Video {
	t.Helper()
	ffmpeg, err := FindFFmpeg()
	if err != nil {
		t.Skip(err)
	}
	v := openVideo(ffmpeg, Device{Name: "test"}, func(m mode) []string {
		return []string{"-re", "-f", "lavfi", "-i", source(m) + ",format=yuvj422p", "-c:v", "mjpeg"}
	})
	t.Cleanup(v.Close)
	return v
}

func TestVideo(t *testing.T) {
	t.Parallel()
	v := video(t, func(m mode) string {
		if m.width == 1920 { // a card without 1080p
			return "nonsense"
		}
		return "testsrc=size=1280x720:rate=10"
	})
	first, err := v.Frame(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(first)); err != nil {
		t.Error(err)
	}
	if width, height := v.Size(); width != 1280 || height != 720 {
		t.Errorf("%dx%d", width, height)
	}
	after := time.Now()
	second, err := v.Frame(context.Background(), after)
	if err != nil || bytes.Equal(first, second) || time.Since(after) > time.Second {
		t.Errorf("no new frame: %v after %s", err, time.Since(after))
	}
}

func TestVideoDelay(t *testing.T) {
	t.Parallel()
	v := video(t, func(m mode) string { return "testsrc=size=320x240:rate=5" })
	if delay := v.Delay(); delay != 0 {
		t.Errorf("%s without a frame", delay)
	}
	for range 20 { // the first few arrive all at once
		if _, err := v.Frame(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// Four times 200 ms
	if delay := v.Delay(); delay < 600*time.Millisecond || delay > time.Second {
		t.Errorf("%s at 5 frames per second", delay)
	}
}

func TestVideoSkipsBlackStart(t *testing.T) {
	t.Parallel()
	v := video(t, func(m mode) string {
		return "color=black:size=640x480:rate=10,drawbox=color=white:t=fill:x=100:y=100:w=200:h=200:enable='gte(t,1)'"
	})
	frame, err := v.Frame(context.Background(), time.Time{})
	if err != nil || isBlack(frame) {
		t.Errorf("got a black frame, %v", err)
	}
}

func TestVideoRecovers(t *testing.T) {
	t.Parallel()
	v := video(t, func(m mode) string { return "testsrc=size=320x240:rate=10:duration=1" }) // ends every second
	for i, end := 0, time.Now().Add(4*time.Second); time.Now().Before(end); i++ {
		if _, err := v.Frame(context.Background(), time.Now()); err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
	}
}

func TestVideoFailure(t *testing.T) {
	t.Parallel()
	v := video(t, func(m mode) string { return "nonsense" })
	if _, err := v.Frame(context.Background(), time.Time{}); err == nil || !strings.Contains(err.Error(), "test") {
		t.Errorf("got %v", err)
	}
}

func TestSound(t *testing.T) {
	loud, quiet := make([]int16, 1000), make([]int16, 1000)
	for i := range loud {
		loud[i] = 16384
	}
	if level := Loudness(loud); level < -6.1 || level > -5.9 {
		t.Errorf("half scale is %g dBFS", level)
	}
	if level := Loudness(quiet); level > -90 {
		t.Errorf("silence is %g dBFS", level)
	}
	if file := WAV(loud); len(file) != 44+2000 || string(file[:4]) != "RIFF" || string(file[36:40]) != "data" {
		t.Errorf("not a WAV file: % X", file[:44])
	}
}
