// Package capture gets the picture and the sound out of the KVM's capture card.
//
// It runs ffmpeg for that, which offers the same interface to DirectShow on
// Windows and AVFoundation on macOS.
package capture

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
)

// Device is a camera or microphone, which is what capture cards look like.
type Device struct {
	ID     string // what ffmpeg opens, and what gets remembered
	Name   string
	Likely bool // looks like the capture card of a DezKVM
}

// FFmpeg is the path of the ffmpeg program.
type FFmpeg string

// FindFFmpeg looks for ffmpeg next to this program, in the PATH and in the usual
// places. Programs started from the desktop on macOS do not get the PATH
// Homebrew sets up for the terminal.
func FindFFmpeg() (FFmpeg, error) {
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name = "ffmpeg.exe"
	}
	if self, err := os.Executable(); err == nil {
		if path := filepath.Join(filepath.Dir(self), name); isFile(path) {
			return FFmpeg(path), nil
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		return FFmpeg(path), nil
	}
	for _, path := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg", "/opt/local/bin/ffmpeg", `C:\ffmpeg\bin\ffmpeg.exe`} {
		if isFile(path) {
			return FFmpeg(path), nil
		}
	}
	return "", errors.New("ffmpeg is not installed")
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Devices lists the video and audio inputs of this computer.
func (f FFmpeg) Devices() (video, audio []Device, err error) {
	args := []string{"-hide_banner", "-list_devices", "true", "-f", "dshow", "-i", "dummy"}
	parse := parseDirectShow
	if runtime.GOOS == "darwin" {
		args = []string{"-hide_banner", "-list_devices", "true", "-f", "avfoundation", "-i", ""}
		parse = parseAVFoundation
	}

	// ffmpeg always fails here, because the list is all it was asked for
	output, err := f.command(args...).CombinedOutput()
	if failed := new(exec.ExitError); err != nil && !errors.As(err, &failed) {
		return nil, nil, fmt.Errorf("cannot run %s: %w", f, err)
	}
	video, audio = parse(string(output))
	if len(video)+len(audio) == 0 && bytes.Contains(output, []byte("Unknown input format")) {
		return nil, nil, fmt.Errorf("%s was built without support for capture devices, install another build", f)
	}
	return video, audio, nil
}

func (f FFmpeg) command(args ...string) *exec.Cmd {
	cmd := exec.Command(string(f), args...)
	detach(cmd)
	return cmd
}

// running is every ffmpeg that captures at the moment.
var running = struct {
	sync.Mutex
	processes map[*os.Process]bool
}{processes: map[*os.Process]bool{}}

// start runs a command until it ends or KillAll is called. Call ended after
// waiting for it.
func start(cmd *exec.Cmd) (ended func(), err error) {
	running.Lock()
	defer running.Unlock()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	running.processes[cmd.Process] = true
	return func() {
		running.Lock()
		defer running.Unlock()
		delete(running.processes, cmd.Process)
	}, nil
}

// KillAll ends every ffmpeg right before this program exits. They do not notice
// that on their own as long as the device delivers nothing, and keep it open.
func KillAll() {
	running.Lock() // never unlocked, nothing may start after this
	for process := range running.processes {
		process.Kill()
	}
}

var (
	logPrefix    = regexp.MustCompile(`^\[[^\]]* @ [^\]]*\] ?`)
	quotedName   = regexp.MustCompile(`^\s*"(.*)"(?: \((.*)\))?\s*$`)
	alternative  = regexp.MustCompile(`^\s*Alternative name "(.*)"\s*$`)
	indexedName  = regexp.MustCompile(`^\[(\d+)\] (.*)$`)
	captureCards = regexp.MustCompile(`(?i)vid_(534d|345f)&pid_2109`)
)

// parseDirectShow reads both layouts of the list: old versions put the devices
// under a heading for each kind, newer ones add the kind to every line.
func parseDirectShow(output string) (video, audio []Device) {
	var list *[]Device
	heading := &video
	for _, line := range strings.Split(output, "\n") {
		line = logPrefix.ReplaceAllString(strings.TrimRight(line, "\r"), "")
		switch {
		case strings.HasPrefix(line, "DirectShow video devices"):
			heading = &video
		case strings.HasPrefix(line, "DirectShow audio devices"):
			heading = &audio
		}
		if match := quotedName.FindStringSubmatch(line); match != nil {
			list = heading
			switch {
			case strings.Contains(match[2], "video"):
				list = &video
			case strings.Contains(match[2], "audio"):
				list = &audio
			case match[2] != "": // "none", nothing to capture from it
				list = nil
				continue
			}
			*list = append(*list, Device{ID: match[1], Name: match[1], Likely: isCaptureCard(match[1])})
		} else if match := alternative.FindStringSubmatch(line); match != nil && list != nil {
			// Unlike the name this is unique, and it has the USB IDs in it
			device := &(*list)[len(*list)-1]
			device.ID = match[1]
			device.Likely = captureCards.MatchString(match[1]) || list == &audio && device.Likely
		}
	}
	return video, audio
}

func parseAVFoundation(output string) (video, audio []Device) {
	list := &video
	for _, line := range strings.Split(output, "\n") {
		line = logPrefix.ReplaceAllString(strings.TrimRight(line, "\r"), "")
		switch {
		case strings.HasPrefix(line, "AVFoundation video devices"):
			list = &video
		case strings.HasPrefix(line, "AVFoundation audio devices"):
			list = &audio
		}
		if match := indexedName.FindStringSubmatch(line); match != nil && !strings.HasPrefix(match[2], "Capture screen") {
			// The number changes with every device that comes and goes, so the
			// name is what gets remembered
			*list = append(*list, Device{ID: match[2], Name: match[2], Likely: isCaptureCard(match[2])})
		}
	}
	return video, audio
}

// isCaptureCard recognises the names the MS2109 goes by when the USB IDs are not
// available: "USB Video" and "USB Digital Audio", possibly translated.
func isCaptureCard(name string) bool {
	name = strings.ToLower(name)
	return strings.Contains(name, "usb video") || strings.Contains(name, "usb digital audio") || strings.Contains(name, "ms2109")
}

// tail keeps the last few lines a program wrote, to explain why it stopped.
type tail struct{ lines []string }

func (t *tail) Write(b []byte) (int, error) {
	for _, line := range strings.Split(string(b), "\n") {
		if line = strings.TrimSpace(logPrefix.ReplaceAllString(line, "")); line != "" {
			t.lines = append(t.lines, line)
		}
	}
	if extra := len(t.lines) - 4; extra > 0 {
		t.lines = t.lines[extra:]
	}
	return len(b), nil
}

func (t *tail) String() string { return strings.Join(t.lines, " / ") }

// explain turns the most common ffmpeg messages into advice.
func explain(name, message string) error {
	switch {
	case strings.Contains(message, "already in use"):
		return fmt.Errorf("%s is in use by another program. Close the DezKVM page in your browser, or whatever else shows its picture", name)
	case strings.Contains(message, "Could not find video device"), strings.Contains(message, "Could not find audio only device"),
		strings.Contains(message, "Video device not found"), strings.Contains(message, "Audio device not found"):
		return fmt.Errorf("%s is not there, is the KVM still plugged in?", name)
	case strings.Contains(message, "not authorized"), strings.Contains(message, "Cannot use "), strings.Contains(message, "access denied"):
		return fmt.Errorf("the system does not allow access to %s. Allow it for your terminal in the privacy settings (%s)", name, message)
	case message == "" && runtime.GOOS == "darwin":
		// Without permission ffmpeg waits forever and says nothing
		return fmt.Errorf("%s delivers nothing. If macOS asks whether your terminal may use the camera or microphone, allow it. "+
			"Otherwise check System Settings > Privacy & Security", name)
	case message == "":
		return fmt.Errorf("%s delivers nothing", name)
	}
	return fmt.Errorf("cannot capture from %s: %s", name, message)
}
