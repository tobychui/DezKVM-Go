package capture

import (
	"os/exec"
	"syscall"
)

// detach keeps Ctrl+C from reaching ffmpeg, which would stop on its own before
// this program has let go of the remote keyboard.
func detach(cmd *exec.Cmd) {
	const createNewProcessGroup, createNoWindow = 0x00000200, 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup | createNoWindow}
}
