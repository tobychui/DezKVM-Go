package capture

import (
	"os/exec"
	"syscall"
)

// detach keeps Ctrl+C from reaching ffmpeg, which would stop on its own before
// this program has let go of the remote keyboard.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
