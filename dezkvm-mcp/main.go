// dezkvm-mcp lets an AI agent on this computer control another computer through
// a DezKVM-Go plugged into USB. It serves the KVM's screen, keyboard and mouse
// as tools over the Model Context Protocol.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"dezkvm-mcp/capture"
	"dezkvm-mcp/ch9329"
	"dezkvm-mcp/mcp"
)

func main() {
	log.SetFlags(log.Ltime)
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "\n%v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		setup   = flag.Bool("setup", false, "choose the video, audio and serial device again")
		list    = flag.Bool("list", false, "list the devices of this computer and exit")
		video   = flag.String("video", "", "`name` of the video device, skips the question")
		audio   = flag.String("audio", "", "`name` of the audio device, or none")
		serial  = flag.String("serial", "", "serial `port` of the keyboard and mouse, such as COM3 or /dev/cu.usbserial-10")
		listen  = flag.String("listen", "127.0.0.1:9329", "`address` to serve on. Other computers can only connect if it is not 127.0.0.1")
		ffmpeg  = flag.String("ffmpeg", "", "`path` of the ffmpeg program, if it is not found by itself")
		path    = flag.String("config", defaultConfigPath(), "`file` the settings are stored in")
		renew   = flag.Bool("new-token", false, "create a new access token, all agents have to be connected again")
		version = flag.Bool("version", false, "show the version and exit")
	)
	flag.Parse()
	if flag.NArg() > 0 {
		return fmt.Errorf("unknown argument %q, see dezkvm-mcp -help", flag.Arg(0))
	}
	if *version {
		fmt.Println("dezkvm-mcp", mcp.Version)
		return nil
	}

	program := capture.FFmpeg(*ffmpeg)
	if program == "" {
		var err error
		if program, err = capture.FindFFmpeg(); err != nil {
			return fmt.Errorf("%w, dezkvm-mcp needs it to read the KVM's video. Install it, open a new terminal and try again:\n\n  %s", err, installHint())
		}
	}
	if *list {
		return listDevices(program)
	}

	settings, err := loadConfig(*path)
	if err != nil {
		return err
	}
	if *renew {
		settings.Token = ""
		if err := settings.save(*path); err != nil {
			return err
		}
		if settings, err = loadConfig(*path); err != nil {
			return err
		}
	}

	// First, because it fails when dezkvm-mcp is running already
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("cannot serve on %s, is dezkvm-mcp already running? Use -listen to choose another port (%w)", *listen, err)
	}
	defer listener.Close()

	fmt.Println("DezKVM MCP server", mcp.Version)
	firstRun := settings.Serial == ""
	if err := applyFlags(&settings, program, *video, *audio, *serial); err != nil {
		return err
	}

	// Ctrl+C has to work while there are questions, but it does not reach ffmpeg
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
	go func() {
		if _, ok := <-interrupted; ok {
			capture.KillAll()
			fmt.Println()
			os.Exit(1)
		}
	}()

	answered := *video != "" && *serial != ""
	hardware, err := newTerminal(*setup).setUp(program, &settings, *setup || firstRun && !answered)
	if err != nil {
		return err
	}
	defer hardware.close()
	if err := settings.save(*path); err != nil {
		log.Printf("The settings could not be saved, you will be asked again next time: %v", err)
	}

	// From here on, Ctrl+C lets go of the remote keyboard first
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	signal.Stop(interrupted)
	close(interrupted)

	var sound mcp.Sound
	if hardware.audio != nil {
		sound = hardware.audio
	}
	server := mcp.New(hardware.video, hardware.input, sound, settings.Token)
	base := baseURL(listener.Addr())
	fmt.Print("\nConnect your AI agent. This is only needed once.\n", guide(base, mcp.Path, settings.Token))
	fmt.Printf("\nReady. Agents can control the remote computer until you press Ctrl+C.\nWatch it here: %s\n\n", base+server.ViewPath())

	web := &http.Server{Handler: server.Handler(), ReadHeaderTimeout: 10 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- web.Serve(listener) }()
	select {
	case err = <-failed:
	case <-ctx.Done():
		stop() // a second Ctrl+C ends the program at once
		fmt.Println("Stopping, releasing the remote keyboard and mouse.")
	}
	server.Close()
	web.Close()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

func installHint() string {
	if runtime.GOOS == "darwin" {
		return "brew install ffmpeg        (Homebrew itself: https://brew.sh)"
	}
	return "winget install Gyan.FFmpeg"
}

// applyFlags replaces remembered devices with those from the command line, which
// can be given by any part of their name.
func applyFlags(c *config, ffmpeg capture.FFmpeg, video, audio, serial string) error {
	if serial != "" {
		c.Serial = serial
	}
	if strings.EqualFold(audio, noAudio) {
		c.Audio, audio = noAudio, ""
	}
	if video == "" && audio == "" {
		return nil
	}
	videos, audios, err := ffmpeg.Devices()
	if err != nil {
		return err
	}
	match := func(kind, name string, devices []capture.Device, into *string) error {
		if name == "" {
			return nil
		}
		for _, d := range devices {
			if d.ID == name || strings.Contains(strings.ToLower(d.Name), strings.ToLower(name)) {
				*into = d.ID
				return nil
			}
		}
		return fmt.Errorf("there is no %s device called %q, see dezkvm-mcp -list", kind, name)
	}
	return errors.Join(match("video", video, videos, &c.Video), match("audio", audio, audios, &c.Audio))
}

func listDevices(ffmpeg capture.FFmpeg) error {
	videos, audios, err := ffmpeg.Devices()
	if err != nil {
		return err
	}
	ports, err := ch9329.Ports()
	if err != nil {
		return err
	}
	show := func(title string, lines []string) {
		fmt.Println(title)
		if len(lines) == 0 {
			lines = []string{"none found"}
		}
		for _, line := range lines {
			fmt.Println("  " + line)
		}
	}
	names := func(devices []capture.Device) (lines []string) {
		for _, d := range devices {
			lines = append(lines, mark(d.Name, d.Likely))
		}
		return lines
	}
	show("Video", names(videos))
	show("Audio", names(audios))
	var serial []string
	for _, p := range ports {
		serial = append(serial, mark(p.Label, p.Likely))
	}
	show("Serial ports", serial)
	fmt.Println("\nffmpeg:", ffmpeg)
	return nil
}

func mark(name string, likely bool) string {
	if likely {
		return name + "   <- looks like the KVM"
	}
	return name
}
