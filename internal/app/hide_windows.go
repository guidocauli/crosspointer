//go:build windows

package app

import (
	"os/exec"
	"syscall"
)

// hideConsole starts a console program without a window: from the GUI (a
// windowsgui program) each run would otherwise open a console for a moment,
// take the focus and pause full-screen games.
func hideConsole(cmd *exec.Cmd) {
	const createNoWindow = 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
