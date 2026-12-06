package app

// On Linux the session start goes through systemd (Guido Cauli
// <guido.cauli@gmail.com>): a user unit wanted by default.target starts at the
// login. The graphical session (Core:WM, Niri, GNOME, KDE...) hands its
// WAYLAND_DISPLAY / DISPLAY to systemd a moment later: until then the program
// exits with ExitNoDisplay and systemd tries again every 5 seconds. Without
// systemd the XDG autostart entry is used.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// UnitName is the systemd user unit that starts CrossPointer at the login.
const UnitName = "crosspointer-autostart.service"

// ExitNoDisplay is the exit code of a copy started before the graphical
// session handed over its display: systemd tries again.
const ExitNoDisplay = 4

// HasDisplay reports whether a graphical session is reachable.
func HasDisplay() bool { return os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != "" }

func systemdUser() bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	return systemctl("show-environment") == nil
}

func systemctl(args ...string) error {
	cmd := exec.Command("systemctl", append([]string{"--user"}, args...)...)
	done := make(chan error, 1)
	var out []byte
	go func() {
		var err error
		out, err = cmd.CombinedOutput()
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("systemctl --user %s: %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		return fmt.Errorf("systemctl --user %s: no answer", strings.Join(args, " "))
	}
}

func unitFile() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(h, ".config")
	}
	return filepath.Join(base, "systemd", "user", UnitName), nil
}

// systemdQuote quotes an argument for ExecStart.
func systemdQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`)
	return `"` + r.Replace(s) + `"`
}

func unitText(cmd []string) string {
	var q []string
	for _, a := range cmd {
		q = append(q, systemdQuote(a))
	}
	return fmt.Sprintf(`# CrossPointer - Guido Cauli <guido.cauli@gmail.com>
# Starts CrossPointer at the login, in the background.
[Unit]
Description=CrossPointer (mouse and keyboard shared with the other computers)
After=graphical-session.target
StartLimitIntervalSec=0

[Service]
ExecStart=%s
# %d: the graphical session has not handed over its display yet;
# 3: another CrossPointer already runs (the window opened by hand)
Restart=on-failure
RestartSec=5
RestartPreventExitStatus=3

[Install]
WantedBy=default.target
`, strings.Join(q, " "), ExitNoDisplay)
}

func writeAutostart(cmd []string) error {
	if !systemdUser() {
		return xdgWrite(cmd)
	}
	p, err := unitFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(unitText(cmd)), 0o644); err != nil {
		return err
	}
	_ = xdgRemove() // one way only
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	return systemctl("enable", UnitName)
}

func removeAutostart() error {
	_ = xdgRemove()
	p, err := unitFile()
	if err != nil {
		return err
	}
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if systemdUser() {
		_ = systemctl("disable", UnitName)
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if systemdUser() {
		_ = systemctl("daemon-reload")
	}
	return nil
}

func getAutostart() (Autostart, error) {
	p, err := unitFile()
	if err != nil {
		return Autostart{}, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return xdgGet()
	}
	if err != nil {
		return Autostart{}, err
	}
	a := Autostart{Enabled: true}
	if systemdUser() {
		a.Enabled = systemctl("is-enabled", "--quiet", UnitName) == nil
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "ExecStart="); ok {
			for _, f := range splitDesktopExec(v) {
				a.Command = append(a.Command, strings.NewReplacer("%%", "%", "$$", "$").Replace(f))
			}
		}
	}
	return a, nil
}
