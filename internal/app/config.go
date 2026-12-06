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
	"github.com/guidocauli/crosspointer/internal/discover"
	"net"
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
	Version = "2026.12.4"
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
	// cursor; a client accepts the source's keystrokes. On by default.
	Keyboard bool `json:"keyboard"`
	// Clipboard: copy here, paste there (text, moved only when pasted). On
	// by default: only an explicit "clipboard": false turns it off.
	Clipboard bool `json:"clipboard"`
	// Front end: start hidden in the tray, begin sharing at once, desktop notifications.
	StartMinimized bool `json:"start_minimized,omitempty"`
	AutoRun        bool `json:"auto_run,omitempty"`
	NoNotify       bool `json:"no_notify,omitempty"` // notifications are on unless this is set
	// NoDiscovery: a source does not answer the clients that look for it on the
	// network, a client does not look for its source (both on by default).
	NoDiscovery bool `json:"no_discovery,omitempty"`
	// DiscoveryPort is the UDP port of the discovery (24802 if zero).
	DiscoveryPort int `json:"discovery_port,omitempty"`
	// Debug adds routine events (the cursor moving between computers) to the
	// log; the environment variable CROSSPOINTER_DEBUG=1 does the same.
	Debug bool `json:"debug,omitempty"`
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
	// the keyboard is shared by default: only an explicit "keyboard": false turns it off
	var keys struct {
		Keyboard  *bool `json:"keyboard"`
		Clipboard *bool `json:"clipboard"`
	}
	if b != nil {
		_ = json.Unmarshal(b, &keys)
	}
	c.Keyboard = keys.Keyboard == nil || *keys.Keyboard
	c.Clipboard = keys.Clipboard == nil || *keys.Clipboard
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
	// one save at a time (the GUI and the running client may save together),
	// each through its own temporary file: a rename never picks up a file
	// another save is still writing
	saveMu.Lock()
	defer saveMu.Unlock()
	c.mu.Lock()
	b, err := json.MarshalIndent(c, "", "  ")
	c.mu.Unlock()
	if err != nil {
		return err
	}
	p := filepath.Join(c.dir, "config.json")
	f, err := os.CreateTemp(c.dir, "config-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if err := f.Chmod(0o600); werr == nil {
		werr = err
	}
	if err := f.Close(); werr == nil {
		werr = err
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

var saveMu sync.Mutex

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

// Default TCP ports.
const (
	DefaultPort     = "24800"
	DefaultPairPort = "24801"
)

// ConnPort is the connection port: the one the source listens on and, unless
// the source address names another, the one a client dials.
func (c *Config) ConnPort() string { return PortOf(c.Listen, DefaultPort) }

// PairPort is the pairing port, used both to wait and to connect.
func (c *Config) PairPort() string { return PortOf(c.PairAddr, DefaultPairPort) }

// SourceDial returns the address a client dials: source_addr, with the
// connection port added when it names only the host.
func (c *Config) SourceDial() (string, error) {
	return NormalizeAddr(c.SourceAddr, c.ConnPort())
}

// PairDial returns HOST[:PORT] with the pairing port added when missing.
func (c *Config) PairDial(host string) (string, error) {
	return NormalizeAddr(host, c.PairPort())
}

// SetPort sets a port of an address like ":24800", keeping its host.
func SetPort(addr, port string) (string, error) {
	if parsePort(port) == 0 {
		return "", fmt.Errorf("port %q: expected a number from 1 to 65535", port)
	}
	h := ""
	if hh, _, err := net.SplitHostPort(addr); err == nil {
		h = hh
	}
	return net.JoinHostPort(h, port), nil
}

// DebugOn reports whether routine events go to the log.
func (c *Config) DebugOn() bool { return c.Debug || os.Getenv("CROSSPOINTER_DEBUG") != "" }

// DiscoveryUDP returns the UDP port of the discovery.
func (c *Config) DiscoveryUDP() int {
	if c.DiscoveryPort > 0 && c.DiscoveryPort < 65536 {
		return c.DiscoveryPort
	}
	return discover.DefaultPort
}
