package app

// Contexts (Guido Cauli <guido.cauli@gmail.com>): independent network scenarios
// of one computer. A context is a directory with its own config.json, identity
// (certificate), trusted computers and layout; only one is active at a time.
// The context "default" is the configuration directory itself, so an existing
// installation keeps working unchanged; the others live in contexts/NAME.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultContext is the name of the context kept in the configuration directory itself.
const DefaultContext = "default"

var contextName = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,31}$`)

// Context describes one scenario and when it applies by itself.
type Context struct {
	Name  string   `json:"name"`
	Nets  []string `json:"nets,omitempty"`  // CIDR blocks: it applies when this computer has an address in one
	SSIDs []string `json:"ssids,omitempty"` // Wi-Fi networks: it applies when connected to one
}

// Contexts is the list of contexts and which one is active (contexts.json).
type Contexts struct {
	Active string    `json:"active"`
	NoAuto bool      `json:"no_auto,omitempty"` // do not switch by itself when the network changes
	Items  []Context `json:"items,omitempty"`   // the default context is implicit

	root string
	mu   sync.Mutex
}

// LoadContexts reads contexts.json from the configuration directory root.
func LoadContexts(root string) (*Contexts, error) {
	c := &Contexts{root: root}
	b, err := os.ReadFile(filepath.Join(root, "contexts.json"))
	if err == nil {
		if err := json.Unmarshal(b, c); err != nil {
			return nil, fmt.Errorf("contexts.json: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	c.normalize()
	return c, nil
}

func (c *Contexts) normalize() {
	var items []Context
	seen := map[string]bool{DefaultContext: true}
	var def Context
	def.Name = DefaultContext
	for _, it := range c.Items {
		if it.Name == DefaultContext {
			def = it
			continue
		}
		if contextName.MatchString(it.Name) && !seen[it.Name] {
			seen[it.Name] = true
			items = append(items, it)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	c.Items = append([]Context{def}, items...)
	if c.Find(c.Active) == nil {
		c.Active = DefaultContext
	}
}

// Root returns the configuration directory the contexts live in.
func (c *Contexts) Root() string { return c.root }

// Save writes contexts.json atomically.
func (c *Contexts) Save() error {
	c.mu.Lock()
	b, err := json.MarshalIndent(c, "", "  ")
	c.mu.Unlock()
	if err != nil {
		return err
	}
	p := filepath.Join(c.root, "contexts.json")
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// Names lists the contexts, default first.
func (c *Contexts) Names() []string {
	var out []string
	for _, it := range c.Items {
		out = append(out, it.Name)
	}
	return out
}

// Find returns the context with that name, or nil.
func (c *Contexts) Find(name string) *Context {
	for i := range c.Items {
		if c.Items[i].Name == name {
			return &c.Items[i]
		}
	}
	return nil
}

// Dir returns the directory of a context (created when needed).
func (c *Contexts) Dir(name string) (string, error) {
	if c.Find(name) == nil {
		return "", fmt.Errorf("no context named %q", name)
	}
	d := c.root
	if name != DefaultContext {
		d = filepath.Join(c.root, "contexts", name)
	}
	return d, os.MkdirAll(d, 0o700)
}

// Create adds a context. With from set, it starts with that context's settings
// (role, ports, keyboard, backend...) but its own identity, computers and layout.
func (c *Contexts) Create(name, from string) error {
	name = strings.TrimSpace(name)
	if !contextName.MatchString(name) {
		return fmt.Errorf("invalid context name %q (letters, digits, space . _ -, up to 32)", name)
	}
	if strings.EqualFold(name, DefaultContext) || c.Find(name) != nil {
		return fmt.Errorf("context %q already exists", name)
	}
	for _, it := range c.Items {
		if strings.EqualFold(it.Name, name) {
			return fmt.Errorf("context %q already exists (as %q)", name, it.Name)
		}
	}
	c.Items = append(c.Items, Context{Name: name})
	d, err := c.Dir(name)
	if err != nil {
		return err
	}
	if from != "" {
		if err := c.copySettings(from, d); err != nil {
			return err
		}
	}
	c.normalize()
	return c.Save()
}

func (c *Contexts) copySettings(from, dstDir string) error {
	sd, err := c.Dir(from)
	if err != nil {
		return err
	}
	src, err := LoadConfig(sd)
	if err != nil {
		return err
	}
	dst := &Config{dir: dstDir}
	*dst = Config{
		Role: src.Role, Listen: src.Listen, SourceAddr: src.SourceAddr, PairAddr: src.PairAddr, Backend: src.Backend,
		Screen: src.Screen, Keyboard: src.Keyboard, Clipboard: src.Clipboard, StartMinimized: src.StartMinimized, AutoRun: src.AutoRun, NoNotify: src.NoNotify,
		Name: src.Name, dir: dstDir,
	}
	return dst.Save()
}

// Rename changes a context's name (not the default one).
func (c *Contexts) Rename(old, name string) error {
	name = strings.TrimSpace(name)
	if old == DefaultContext || c.Find(old) == nil {
		return fmt.Errorf("context %q cannot be renamed", old)
	}
	if !contextName.MatchString(name) || strings.EqualFold(name, DefaultContext) || c.Find(name) != nil {
		return fmt.Errorf("invalid or already used name %q", name)
	}
	od, _ := c.Dir(old)
	nd := filepath.Join(c.root, "contexts", name)
	if err := os.MkdirAll(filepath.Dir(nd), 0o700); err != nil {
		return err
	}
	if err := os.Rename(od, nd); err != nil {
		return err
	}
	c.Find(old).Name = name
	if c.Active == old {
		c.Active = name
	}
	c.normalize()
	return c.Save()
}

// Remove deletes a context with its identity, trusted computers and layout.
// The default and the active context cannot be removed.
func (c *Contexts) Remove(name string) error {
	if name == DefaultContext {
		return errors.New("the default context cannot be removed")
	}
	if name == c.Active {
		return errors.New("the active context cannot be removed: switch to another one first")
	}
	d, err := c.Dir(name)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(d); err != nil {
		return err
	}
	var keep []Context
	for _, it := range c.Items {
		if it.Name != name {
			keep = append(keep, it)
		}
	}
	c.Items = keep
	return c.Save()
}

// SetRule sets when a context applies by itself: CIDR blocks and Wi-Fi names.
func (c *Contexts) SetRule(name string, nets, ssids []string) error {
	it := c.Find(name)
	if it == nil {
		return fmt.Errorf("no context named %q", name)
	}
	var cl []string
	for _, n := range nets {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(n); err != nil {
			return fmt.Errorf("network %q: expected CIDR such as 192.168.1.0/24", n)
		}
		cl = append(cl, n)
	}
	var sl []string
	for _, s := range ssids {
		if s = strings.TrimSpace(s); s != "" {
			sl = append(sl, s)
		}
	}
	it.Nets, it.SSIDs = cl, sl
	return c.Save()
}

// Use makes a context the active one.
func (c *Contexts) Use(name string) error {
	if c.Find(name) == nil {
		return fmt.Errorf("no context named %q", name)
	}
	c.Active = name
	return c.Save()
}

// NetEnv is what identifies the network this computer is on.
type NetEnv struct {
	Nets []*net.IPNet // networks of the up interfaces
	SSID string       // connected Wi-Fi network, if known
}

// Signature is a string that changes when the network changes.
func (e NetEnv) Signature() string {
	var s []string
	for _, n := range e.Nets {
		s = append(s, n.String())
	}
	sort.Strings(s)
	return strings.Join(s, ",") + "|" + e.SSID
}

// Match returns the first context (default last) whose rule fits env, or "".
func (c *Contexts) Match(env NetEnv) string {
	for i := len(c.Items) - 1; i >= 0; i-- { // named contexts before the default one
		it := c.Items[i]
		for _, s := range it.SSIDs {
			if env.SSID != "" && strings.EqualFold(s, env.SSID) {
				return it.Name
			}
		}
		for _, cidr := range it.Nets {
			if _, n, err := net.ParseCIDR(cidr); err == nil {
				for _, have := range env.Nets {
					if n.Contains(have.IP) {
						return it.Name
					}
				}
			}
		}
	}
	return ""
}

// Resolve picks the context to start with: the pinned one if given, else the one
// that fits the network (when automatic switching is on), else the active one.
func (c *Contexts) Resolve(pinned string, env NetEnv) (string, error) {
	if pinned != "" {
		if c.Find(pinned) == nil {
			return "", fmt.Errorf("no context named %q (crosspointerd context list)", pinned)
		}
		return pinned, nil
	}
	if !c.NoAuto {
		if m := c.Match(env); m != "" && m != c.Active {
			c.Active = m
			_ = c.Save()
		}
	}
	return c.Active, nil
}

// CurrentNet reads the networks of the running interfaces and the Wi-Fi name
// (to show it or to make a rule out of it).
func CurrentNet() NetEnv {
	e := currentIfaces()
	e.SSID = readSSID()
	return e
}

// NetFor reads what the rules of c need: the interfaces always (cheap), the
// Wi-Fi name only if a context has a Wi-Fi rule, since reading it runs an
// external program (netsh on Windows, nmcli on Linux).
func (c *Contexts) NetFor() NetEnv {
	e := currentIfaces()
	for _, it := range c.Items {
		if len(it.SSIDs) > 0 {
			e.SSID = cachedSSID()
			break
		}
	}
	return e
}

// readSSID runs the external program that tells the Wi-Fi name (replaceable in tests).
var readSSID = currentSSID

var ssidCache struct {
	sync.Mutex
	at   time.Time
	ssid string
}

// cachedSSID reads the Wi-Fi name at most every 30 seconds.
func cachedSSID() string {
	ssidCache.Lock()
	defer ssidCache.Unlock()
	if time.Since(ssidCache.at) > 30*time.Second {
		ssidCache.ssid, ssidCache.at = readSSID(), time.Now()
	}
	return ssidCache.ssid
}

func currentIfaces() NetEnv {
	var e NetEnv
	if ifs, err := net.Interfaces(); err == nil {
		for _, ifc := range ifs {
			if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, _ := ifc.Addrs()
			for _, a := range addrs {
				if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
					e.Nets = append(e.Nets, &net.IPNet{IP: n.IP, Mask: n.Mask})
				}
			}
		}
	}
	return e
}

// NetBlocks returns the CIDR blocks of the current networks, for filling a rule.
func (e NetEnv) NetBlocks() []string {
	var out []string
	for _, n := range e.Nets {
		out = append(out, (&net.IPNet{IP: n.IP.Mask(n.Mask), Mask: n.Mask}).String())
	}
	return out
}

func run(timeout time.Duration, name string, args ...string) string {
	if _, err := exec.LookPath(name); err != nil {
		return ""
	}
	cmd := exec.Command(name, args...)
	hideConsole(cmd) // on Windows a console program would flash a window and steal the focus
	done := make(chan []byte, 1)
	go func() { b, _ := cmd.Output(); done <- b }()
	select {
	case b := <-done:
		return string(b)
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		return ""
	}
}

func currentSSID() string {
	switch runtime.GOOS {
	case "linux":
		if s := parseNmcliSSID(run(2*time.Second, "nmcli", "-t", "-f", "active,ssid", "dev", "wifi")); s != "" {
			return s
		}
		return strings.TrimSpace(run(2*time.Second, "iwgetid", "-r"))
	case "darwin":
		return parseMacSSID(run(2*time.Second, "networksetup", "-getairportnetwork", "en0"))
	case "windows":
		return parseNetshSSID(run(3*time.Second, "netsh", "wlan", "show", "interfaces"))
	}
	return ""
}

func parseNmcliSSID(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), "yes:"); ok {
			return strings.ReplaceAll(rest, `\:`, ":")
		}
	}
	return ""
}

func parseMacSSID(out string) string {
	if _, rest, ok := strings.Cut(strings.TrimSpace(out), "Network: "); ok {
		return strings.TrimSpace(rest)
	}
	return ""
}

func parseNetshSSID(out string) string {
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), ":")
		if ok && strings.TrimSpace(k) == "SSID" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// WatchContexts polls until the context to run is no longer name: another
// process changed contexts.json, or the network changed and another context
// fits it. It returns the new name, or "" when ctx ended. pinned (non-empty)
// disables every switch. Env is injectable for tests.
func WatchContexts(stop <-chan struct{}, root, pinned, name string, every time.Duration, env func() NetEnv) string {
	if pinned != "" {
		<-stop
		return ""
	}
	if env == nil {
		env = func() NetEnv {
			c, err := LoadContexts(root)
			if err != nil {
				return currentIfaces()
			}
			return c.NetFor()
		}
	}
	last := env().Signature()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return ""
		case <-t.C:
		}
		c, err := LoadContexts(root)
		if err != nil {
			continue
		}
		if c.Active != name {
			return c.Active
		}
		if c.NoAuto {
			continue
		}
		e := env()
		if sig := e.Signature(); sig != last {
			last = sig
			if m := c.Match(e); m != "" && m != name {
				if c.Use(m) == nil {
					return m
				}
			}
		}
	}
}
