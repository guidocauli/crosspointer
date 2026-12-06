package app

// Start at login (Guido Cauli <guido.cauli@gmail.com>): CrossPointer moves the
// pointer and types in the user's graphical session, which exists only after
// the login; so "at startup" means when the user's session starts, on every
// system: an XDG autostart entry on Linux and the BSDs (GNOME, KDE, XFCE,
// Cinnamon, Core:WM, Niri through systemd), the user's Run key on Windows, a
// LaunchAgent on macOS.

// Autostart describes the entry: whether it exists and the command it runs.
type Autostart struct {
	Enabled bool
	Command []string
}

// GetAutostart reads the current entry.
func GetAutostart() (Autostart, error) { return getAutostart() }

// SetAutostart creates (on) or removes (off) the entry; cmd is the program and
// its arguments, the program as an absolute path.
func SetAutostart(on bool, cmd []string) error {
	if !on {
		return removeAutostart()
	}
	return writeAutostart(cmd)
}
