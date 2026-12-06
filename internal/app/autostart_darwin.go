//go:build darwin

package app

import (
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const agentLabel = "io.github.guidocauli.crosspointer"

func agentFile() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "Library", "LaunchAgents", agentLabel+".plist"), nil
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func writeAutostart(cmd []string) error {
	p, err := agentFile()
	if err != nil {
		return err
	}
	var args strings.Builder
	for _, a := range cmd {
		args.WriteString("\t\t<string>" + xmlEscape(a) + "</string>\n")
	}
	body := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- CrossPointer - Guido Cauli <guido.cauli@gmail.com> -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + agentLabel + `</string>
	<key>ProgramArguments</key>
	<array>
` + args.String() + `	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>LimitLoadToSessionType</key>
	<string>Aqua</string>
	<key>ProcessType</key>
	<string>Interactive</string>
</dict>
</plist>
`
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(body), 0o644)
}

func removeAutostart() error {
	p, err := agentFile()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func getAutostart() (Autostart, error) {
	p, err := agentFile()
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
	s := string(b)
	if i := strings.Index(s, "<array>"); i >= 0 {
		if j := strings.Index(s[i:], "</array>"); j >= 0 {
			for _, part := range strings.Split(s[i:i+j], "<string>")[1:] {
				v, _, _ := strings.Cut(part, "</string>")
				v = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'", "&amp;", "&").Replace(v)
				a.Command = append(a.Command, v)
			}
		}
	}
	return a, nil
}
