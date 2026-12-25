package main

/*
	Finds the parts of the KVM and lets the user confirm or correct them in the
	terminal. The answers are remembered, so this happens only once.
*/

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"dezkvm-mcp/capture"
	"dezkvm-mcp/ch9329"
)

const noAudio = "none"

// config is what is remembered between two runs.
type config struct {
	Video  string `json:"video"`
	Audio  string `json:"audio"` // or noAudio
	Serial string `json:"serial"`
	Token  string `json:"token"` // so that agents stay connected
}

func defaultConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "dezkvm-mcp", "config.json")
}

func loadConfig(path string) (c config, err error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil // the first run
	}
	if err != nil {
		return config{}, fmt.Errorf("cannot read the settings: %w. Delete %s to start over", err, path)
	}
	if c.Token == "" {
		c.Token = rand.Text()
	}
	return c, nil
}

func (c config) save(path string) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600) // the token is a secret
}

// option is one line of a list to choose from.
type option struct {
	id     string
	label  string
	likely bool
}

// terminal talks to the user.
type terminal struct {
	in          *bufio.Reader
	out         io.Writer
	interactive bool // false when nobody is there to answer
}

func newTerminal(force bool) *terminal {
	info, err := os.Stdin.Stat()
	return &terminal{
		in:          bufio.NewReader(os.Stdin),
		out:         os.Stdout,
		interactive: force || err == nil && info.Mode()&os.ModeCharDevice != 0,
	}
}

func (t *terminal) say(format string, args ...any) { fmt.Fprintf(t.out, format+"\n", args...) }

// ask returns false when nobody is there to answer after all.
func (t *terminal) ask(prompt string) (answer string, ok bool) {
	fmt.Fprint(t.out, prompt)
	answer, err := t.in.ReadString('\n')
	if err != nil && answer == "" {
		t.say("")
		t.interactive = false
		return "", false
	}
	return strings.TrimSpace(answer), true
}

// part is one of the devices to set up.
type part struct {
	name     string // for messages, such as "video"
	question string
	hint     string // what to check when it is missing or fails
	optional bool   // can be left out, stored as noAudio
	list     func() ([]option, error)
	try      func(id string) (status string, err error)
}

// choose settles on a device that works. It only asks if the remembered one is
// gone, there is no obvious candidate or the user wants to be asked.
func (t *terminal) choose(p part, remembered string, ask bool) (string, error) {
	for failed := false; ; {
		options, err := p.list()
		if err != nil {
			return "", err
		}
		best := preselect(options, remembered)
		if p.optional && remembered == noAudio {
			best = len(options)
		}
		if p.optional {
			options = append(options, option{id: noAudio, label: "None"})
			if best < 0 {
				best = len(options) - 1
			}
		}

		picked := best
		if t.interactive && (ask || best < 0) {
			if picked = t.pick(p, options, best, failed); picked < 0 {
				continue // look again, or go on without asking
			}
		}
		if picked < 0 {
			return "", fmt.Errorf("cannot tell which device is the %s. %s Then run dezkvm-mcp in a terminal to choose it", p.name, p.hint)
		}

		chosen := options[picked]
		if chosen.id == noAudio {
			t.say("  %-9s not used", p.name)
			return noAudio, nil
		}
		status, err := p.try(chosen.id)
		if err == nil {
			t.say("  %-9s %s, %s", p.name, chosen.label, status)
			return chosen.id, nil
		}
		t.say("  %-9s %v.", p.name, err)
		if !t.interactive {
			return "", fmt.Errorf("the %s does not work", p.name)
		}
		t.say("  %s", p.hint)
		remembered, ask, failed = chosen.id, true, true
	}
}

// preselect returns the index of the remembered option, or of the only one that
// looks like the KVM, or -1.
func preselect(options []option, remembered string) int {
	found := -1
	for i, o := range options {
		if o.id == remembered {
			return i
		}
		if o.likely && found == -1 {
			found = i
		} else if o.likely {
			found = -2
		}
	}
	return max(found, -1)
}

// pick asks for a number. It returns -1 to have the list made again.
func (t *terminal) pick(p part, options []option, best int, failed bool) int {
	t.say("\n%s", p.question)
	for i, o := range options {
		mark := ""
		if o.likely {
			mark = "   <- looks like the KVM"
		}
		t.say("  %d) %s%s", i+1, o.label, mark)
	}
	if len(options) == 0 {
		t.say("  Nothing found. %s", p.hint)
	}
	prompt := "Number, or Enter to look again: "
	if best >= 0 && failed {
		prompt = fmt.Sprintf("Enter to try %d again, or another number: ", best+1)
	} else if best >= 0 {
		prompt = fmt.Sprintf("Number, or Enter for %d: ", best+1)
	}
	for {
		answer, ok := t.ask(prompt)
		if !ok {
			return -1
		}
		if answer == "" {
			return best
		}
		if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(options) {
			return n - 1
		}
		t.say("Please enter one of the numbers above.")
	}
}

// kvm is everything that got opened during the setup.
type kvm struct {
	video *capture.Video
	audio *capture.Audio // nil if not used
	input *ch9329.Device
}

func (k *kvm) close() {
	if k.video != nil {
		k.video.Close()
	}
	if k.input != nil {
		k.input.Close()
	}
}

// setUp opens the KVM and updates c with what it ended up using.
func (t *terminal) setUp(ffmpeg capture.FFmpeg, c *config, ask bool) (_ *kvm, err error) {
	ctx := context.Background()
	k := &kvm{}
	defer func() {
		if err != nil {
			k.close()
		}
	}()

	devices := func(audio bool) ([]option, error) {
		video, sound, err := ffmpeg.Devices()
		if err != nil {
			return nil, err
		}
		if audio {
			video = sound
		}
		options := make([]option, len(video))
		for i, d := range video {
			options[i] = option{d.ID, d.Name, d.Likely}
		}
		return options, nil
	}
	find := func(id string, audio bool) capture.Device {
		options, _ := devices(audio)
		for _, o := range options {
			if o.id == id {
				return capture.Device{ID: o.id, Name: o.label}
			}
		}
		return capture.Device{ID: id, Name: id}
	}

	c.Video, err = t.choose(part{
		name:     "Video",
		question: "Which one is the video of the KVM?",
		hint:     "Check that the KVM is plugged in and that no browser or other program shows its picture.",
		list:     func() ([]option, error) { return devices(false) },
		try: func(id string) (string, error) {
			video := capture.OpenVideo(ffmpeg, find(id, false))
			if _, err := video.Frame(ctx, time.Time{}); err != nil {
				video.Close()
				return "", err
			}
			k.video = video
			width, height := video.Size()
			return fmt.Sprintf("%dx%d", width, height), nil
		},
	}, c.Video, ask)
	if err != nil {
		return nil, err
	}

	c.Audio, err = t.choose(part{
		name:     "Audio",
		question: "Which one is the sound of the KVM? It is optional, few agents can use it.",
		hint:     "Choose None if you do not need sound.",
		optional: true,
		list:     func() ([]option, error) { return devices(true) },
		try: func(id string) (string, error) {
			audio := &capture.Audio{FFmpeg: ffmpeg, Device: find(id, true)}
			if _, err := audio.Record(ctx, 300*time.Millisecond); err != nil {
				return "", err
			}
			k.audio = audio
			return "OK", nil
		},
	}, c.Audio, ask)
	if err != nil {
		return nil, err
	}

	c.Serial, err = t.choose(part{
		name:     "Keyboard",
		question: "Which serial port are the keyboard and mouse of the KVM on?",
		hint:     "Check that the KVM is plugged in and that the DezKVM page in the browser is closed.",
		list: func() ([]option, error) {
			ports, err := ch9329.Ports()
			options := make([]option, len(ports))
			for i, p := range ports {
				options[i] = option{p.Name, p.Label, p.Likely}
			}
			return options, err
		},
		try: func(id string) (string, error) {
			input, info, baud, err := ch9329.Find(id)
			if errors.Is(err, ch9329.ErrNoReply) {
				return "", fmt.Errorf("%s does not answer like a DezKVM", id)
			}
			if err != nil {
				return "", err
			}
			k.input = input
			status := fmt.Sprintf("CH9329 at %d baud", baud)
			if !info.Connected {
				status += ". The remote computer does not see the keyboard yet: it may be off, or the USB cable to it is not plugged in"
			}
			return status, nil
		},
	}, c.Serial, ask)
	if err != nil {
		return nil, err
	}
	return k, nil
}
