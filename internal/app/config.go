// Package app holds what the command line daemon and the GUI share
// (Guido Cauli <guido.cauli@gmail.com>): configuration, identity paths and the
// runner that starts the Source or Client role.
package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// Name and Version of the program.
const (
	Name    = "CrossPointer"
	Version = "0.1.0-dev"
	Credits = "Guido Cauli <guido.cauli@gmail.com>"
)

// Banner is the one-line program identification.
func Banner() string { return fmt.Sprintf("%s %s - %s", Name, Version, Credits) }

// Roles.
const (
	RoleSource = "source"
	RoleClient = "client"
)

// Config is the persistent configuration (config.json).
type Config struct {
	NodeID     string `json:"node_id"`
	Name       string `json:"name"`
	Role       string `json:"role"`
	Listen     string `json:"listen"`      // source: address to listen on
	SourceAddr string `json:"source_addr"` // client: host:port of the source
	PairAddr   string `json:"pair_addr"`   // address used while pairing
	Backend    string `json:"backend"`     // auto, x11, evdev, ion
	Screen     string `json:"screen"`      // WxH override for compositors without monitor info
	// Keyboard: a source shares its keyboard with the computer that has the
	// cursor; a client accepts the source's keystrokes. Off by default.
	Keyboard bool `json:"keyboard,omitempty"`
	// Front end: start hidden in the tray, begin sharing at once, desktop notifications.
	StartMinimized bool `json:"start_minimized,omitempty"`
	AutoRun        bool `json:"auto_run,omitempty"`
	NoNotify       bool `json:"no_notify,omitempty"` // notifications are on unless this is set
	// SourceID/SourceIDAddr: the one source this client is bound to, learned at
	// the first connection to SourceIDAddr; a different computer answering at
	// that address is refused. Changing source_addr rebinds.
	SourceID     string      `json:"source_id,omitempty"`
	SourceIDAddr string      `json:"source_id_addr,omitempty"`
	Layout       geom.Layout `json:"layout"`
	Hosts        []Host      `json:"hosts,omitempty"` // computers seen so far, for the enrollment list

	dir string
	mu  sync.Mutex // guards Hosts
}

// Dir returns the configuration directory, creating it if needed.
func Dir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	d := filepath.Join(base, "crosspointer")
	// il programma si chiamava MouseDesk: si porta dietro identità e computer fidati
	if _, err := os.Stat(d); errors.Is(err, os.ErrNotExist) {
		_ = os.Rename(filepath.Join(base, "mousedesk"), d)
	}
	return d, os.MkdirAll(d, 0o700)
}

// LoadConfig reads config.json from dir, filling in defaults for a first run.
func LoadConfig(dir string) (*Config, error) {
	c := &Config{dir: dir}
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err == nil {
		if err := json.Unmarshal(b, c); err != nil {
			return nil, fmt.Errorf("config.json: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if c.NodeID == "" {
		r := make([]byte, 6)
		_, _ = rand.Read(r)
		c.NodeID = hex.EncodeToString(r)
	}
	if c.Name == "" {
		c.Name, _ = os.Hostname()
		if c.Name == "" {
			c.Name = "computer-" + c.NodeID[:4]
		}
	}
	if c.Role == "" {
		c.Role = RoleClient
	}
	if c.Listen == "" {
		c.Listen = ":24800"
	}
	if c.PairAddr == "" {
		c.PairAddr = ":24801"
	}
	if c.Backend == "" {
		c.Backend = "auto"
	}
	c.dir = dir
	return c, nil
}

// Dir returns the directory the config was loaded from.
func (c *Config) Dir() string { return c.dir }

// Save writes config.json atomically.
func (c *Config) Save() error {
	c.mu.Lock()
	b, err := json.MarshalIndent(c, "", "  ")
	c.mu.Unlock()
	if err != nil {
		return err
	}
	p := filepath.Join(c.dir, "config.json")
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// ScreenMonitors converts the "WxH" override into a monitor list.
func (c *Config) ScreenMonitors() ([]geom.Monitor, error) {
	if c.Screen == "" {
		return nil, nil
	}
	w, h, ok := strings.Cut(strings.ToLower(c.Screen), "x")
	if !ok {
		return nil, fmt.Errorf("screen %q: expected WIDTHxHEIGHT", c.Screen)
	}
	wi, err1 := strconv.Atoi(w)
	hi, err2 := strconv.Atoi(h)
	if err1 != nil || err2 != nil || wi <= 0 || hi <= 0 {
		return nil, fmt.Errorf("screen %q: expected WIDTHxHEIGHT", c.Screen)
	}
	return []geom.Monitor{{Name: "screen", Rect: geom.Rect{W: wi, H: hi}, Scale: 1}}, nil
}
