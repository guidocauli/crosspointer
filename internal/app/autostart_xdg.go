//go:build !windows && !darwin

package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func autostartFile() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(h, ".config")
	}
	return filepath.Join(base, "autostart", "crosspointer.desktop"), nil
}

// desktopQuote quotes an argument for the Exec key of a .desktop file.
func desktopQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\"'\\$`<>~|&;*?#()") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\\\`, `"`, `\"`, "`", "\\`", `$`, `\$`)
	return `"` + r.Replace(s) + `"`
}

func xdgWrite(cmd []string) error {
	p, err := autostartFile()
	if err != nil {
		return err
	}
	var q []string
	for _, a := range cmd {
		q = append(q, desktopQuote(a))
	}
	body := "[Desktop Entry]\n" +
		"Type=Application\n" +
		"Name=CrossPointer\n" +
		"Comment=Shares the mouse and the keyboard with the other computers (Guido Cauli <guido.cauli@gmail.com>)\n" +
		"Exec=" + strings.Join(q, " ") + "\n" +
		"Terminal=false\n" +
		"NoDisplay=true\n" +
		"X-GNOME-Autostart-enabled=true\n" +
		"X-KDE-autostart-after=panel\n"
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(body), 0o644)
}

func xdgRemove() error {
	p, err := autostartFile()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func xdgGet() (Autostart, error) {
	p, err := autostartFile()
	if err != nil {
		return Autostart{}, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Autostart{}, nil
	}
	if err != nil {
		return Autostart{}, err
	}
	a := Autostart{Enabled: true}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "Exec="); ok {
			a.Command = splitDesktopExec(v)
		}
		if strings.TrimSpace(l) == "Hidden=true" || strings.TrimSpace(l) == "X-GNOME-Autostart-enabled=false" {
			a.Enabled = false
		}
	}
	return a, nil
}

func splitDesktopExec(s string) []string {
	var out []string
	var cur strings.Builder
	in, esc, any := false, false, false
	for _, r := range s {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && in:
			esc = true
		case r == '"':
			in, any = !in, true
		case (r == ' ' || r == '\t') && !in:
			if cur.Len() > 0 || any {
				out = append(out, cur.String())
				cur.Reset()
				any = false
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 || any {
		out = append(out, cur.String())
	}
	return out
}
