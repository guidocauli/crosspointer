package app

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func envOf(cidr, ssid string) NetEnv {
	ip, n, _ := net.ParseCIDR(cidr)
	return NetEnv{Nets: []*net.IPNet{{IP: ip, Mask: n.Mask}}, SSID: ssid}
}

func TestContextsLifecycle(t *testing.T) {
	root := t.TempDir()
	c, err := LoadContexts(root)
	if err != nil || c.Active != DefaultContext || len(c.Items) != 1 {
		t.Fatalf("fresh: %+v %v", c, err)
	}
	d, _ := c.Dir(DefaultContext)
	if d != root {
		t.Fatalf("default context must be the root dir, got %s", d)
	}
	cfg, _ := LoadConfig(root)
	cfg.Role, cfg.SourceAddr, cfg.Keyboard = RoleSource, "10.0.0.1:24800", true
	cfg.SourceID = "pin"
	_ = cfg.Save()

	if err := c.Create("Ufficio", DefaultContext); err != nil {
		t.Fatal(err)
	}
	if c.Create("ufficio", "") == nil || c.Create("default", "") == nil || c.Create("../x", "") == nil {
		t.Fatal("duplicate / reserved / invalid names must be refused")
	}
	od, _ := c.Dir("Ufficio")
	if od != filepath.Join(root, "contexts", "Ufficio") {
		t.Fatal(od)
	}
	oc, _ := LoadConfig(od)
	if oc.Role != RoleSource || !oc.Keyboard || oc.SourceID != "" || oc.NodeID == cfg.NodeID {
		t.Fatalf("copy must keep settings but not identity: %+v", oc)
	}

	if err := c.Use("Ufficio"); err != nil {
		t.Fatal(err)
	}
	c2, _ := LoadContexts(root)
	if c2.Active != "Ufficio" {
		t.Fatal("active context not saved")
	}
	if c2.Remove("Ufficio") == nil || c2.Remove(DefaultContext) == nil {
		t.Fatal("active/default must not be removable")
	}
	if err := c2.Rename("Ufficio", "Casa"); err != nil || c2.Active != "Casa" {
		t.Fatalf("rename: %v %s", err, c2.Active)
	}
	if _, err := os.Stat(filepath.Join(root, "contexts", "Casa")); err != nil {
		t.Fatal(err)
	}
	_ = c2.Use(DefaultContext)
	if err := c2.Remove("Casa"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "contexts", "Casa")); !os.IsNotExist(err) {
		t.Fatal("directory should be gone")
	}
}

func TestContextRulesAndResolve(t *testing.T) {
	root := t.TempDir()
	c, _ := LoadContexts(root)
	_ = c.Create("Lab", "")
	_ = c.Create("Casa", "")
	if err := c.SetRule("Lab", []string{"10.1.0.0/16"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.SetRule("Casa", nil, []string{"MiaWiFi"}); err != nil {
		t.Fatal(err)
	}
	if c.SetRule("Lab", []string{"nonsense"}, nil) == nil {
		t.Fatal("bad CIDR accepted")
	}
	if got := c.Match(envOf("10.1.4.7/24", "")); got != "Lab" {
		t.Fatalf("lab: %q", got)
	}
	if got := c.Match(envOf("192.168.0.5/24", "miawifi")); got != "Casa" {
		t.Fatalf("casa: %q", got)
	}
	if got := c.Match(envOf("172.16.0.2/24", "")); got != "" {
		t.Fatalf("no match expected: %q", got)
	}
	name, err := c.Resolve("", envOf("10.1.4.7/24", ""))
	if err != nil || name != "Lab" {
		t.Fatalf("resolve by network: %q %v", name, err)
	}
	if name, _ = c.Resolve("Casa", envOf("10.1.4.7/24", "")); name != "Casa" {
		t.Fatal("pinned context must win")
	}
	if _, err := c.Resolve("nope", NetEnv{}); err == nil {
		t.Fatal("unknown pinned context accepted")
	}
	c.NoAuto = true
	c.Active = "Casa"
	if name, _ = c.Resolve("", envOf("10.1.4.7/24", "")); name != "Casa" {
		t.Fatal("auto switching is off")
	}
}

func TestWatchContexts(t *testing.T) {
	root := t.TempDir()
	c, _ := LoadContexts(root)
	_ = c.Create("Lab", "")
	_ = c.SetRule("Lab", []string{"10.1.0.0/16"}, nil)

	// 1) another process changes the active context
	stop := make(chan struct{})
	res := make(chan string, 1)
	go func() {
		res <- WatchContexts(stop, root, "", DefaultContext, 10*time.Millisecond, func() NetEnv { return NetEnv{} })
	}()
	time.Sleep(30 * time.Millisecond)
	c2, _ := LoadContexts(root)
	_ = c2.Use("Lab")
	select {
	case n := <-res:
		if n != "Lab" {
			t.Fatalf("got %q", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no switch")
	}

	// 2) the network changes to one that fits another context
	c3, _ := LoadContexts(root)
	_ = c3.Use(DefaultContext)
	var cur NetEnv = envOf("192.168.1.9/24", "")
	var mu = make(chan NetEnv, 1)
	mu <- cur
	get := func() NetEnv {
		select {
		case e := <-mu:
			mu <- e
			return e
		}
	}
	go func() { res <- WatchContexts(stop, root, "", DefaultContext, 10*time.Millisecond, get) }()
	time.Sleep(30 * time.Millisecond)
	<-mu
	mu <- envOf("10.1.9.9/24", "")
	select {
	case n := <-res:
		if n != "Lab" {
			t.Fatalf("network switch got %q", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no switch on network change")
	}

	// 3) pinned: never switches
	go func() { res <- WatchContexts(stop, root, "Lab", "Lab", 10*time.Millisecond, nil) }()
	time.Sleep(50 * time.Millisecond)
	close(stop)
	if n := <-res; n != "" {
		t.Fatalf("pinned watcher returned %q", n)
	}
}

func TestSSIDParsers(t *testing.T) {
	if parseNmcliSSID("no:Other\nyes:Casa\\:5G\n") != "Casa:5G" {
		t.Fatal("nmcli")
	}
	if parseMacSSID("Current Wi-Fi Network: Lab") != "Lab" {
		t.Fatal("mac")
	}
	if parseNetshSSID("    Name : Wi-Fi\n    SSID                   : Ufficio\n    BSSID : aa") != "Ufficio" {
		t.Fatal("netsh")
	}
}

func TestDefaultPorts(t *testing.T) {
	cfg, _ := LoadConfig(t.TempDir())
	cfg.SourceAddr = "192.168.1.20"
	if a, err := cfg.SourceDial(); err != nil || a != "192.168.1.20:24800" {
		t.Fatalf("%q %v", a, err)
	}
	cfg.Listen, _ = SetPort(cfg.Listen, "25000")
	if a, _ := cfg.SourceDial(); a != "192.168.1.20:25000" || cfg.Listen != ":25000" {
		t.Fatalf("configured port not used: %q %q", a, cfg.Listen)
	}
	cfg.SourceAddr = "pc.lan:26000"
	if a, _ := cfg.SourceDial(); a != "pc.lan:26000" {
		t.Fatalf("explicit port must win: %q", a)
	}
	if a, _ := cfg.PairDial("10.0.0.5"); a != "10.0.0.5:24801" {
		t.Fatalf("pair: %q", a)
	}
	if _, err := SetPort(":1", "99999"); err == nil {
		t.Fatal("bad port accepted")
	}
}

func TestKeyboardSharedByDefault(t *testing.T) {
	d := t.TempDir()
	c, _ := LoadConfig(d)
	if !c.Keyboard {
		t.Fatal("a new configuration must share the keyboard")
	}
	_ = os.WriteFile(filepath.Join(d, "config.json"), []byte(`{"role":"client","name":"old"}`), 0o600)
	if c, _ = LoadConfig(d); !c.Keyboard {
		t.Fatal("an older configuration without the field must share it too")
	}
	c.Keyboard = false
	_ = c.Save()
	if c, _ = LoadConfig(d); c.Keyboard {
		t.Fatal("an explicit off must stay off")
	}
}

func TestClipboardSharedByDefault(t *testing.T) {
	d := t.TempDir()
	c, _ := LoadConfig(d)
	if !c.Clipboard {
		t.Fatal("a new configuration must share the clipboard")
	}
	_ = os.WriteFile(filepath.Join(d, "config.json"), []byte(`{"role":"client","name":"old","keyboard":false}`), 0o600)
	if c, _ = LoadConfig(d); !c.Clipboard || c.Keyboard {
		t.Fatalf("older configuration: clipboard %v keyboard %v", c.Clipboard, c.Keyboard)
	}
	c.Clipboard = false
	_ = c.Save()
	if c, _ = LoadConfig(d); c.Clipboard {
		t.Fatal("an explicit off must stay off")
	}
}

func TestNetworkWatchRunsNoProgramWithoutWiFiRules(t *testing.T) {
	calls := 0
	old := readSSID
	readSSID = func() string { calls++; return "Lab" }
	defer func() { readSSID = old }()
	ssidCache.at = time.Time{}

	c, _ := LoadContexts(t.TempDir())
	_ = c.Create("Ufficio", "")
	_ = c.SetRule("Ufficio", []string{"10.0.0.0/8"}, nil)
	for i := 0; i < 20; i++ { // a minute of checks every 3 seconds
		_ = c.NetFor()
	}
	if calls != 0 {
		t.Fatalf("without Wi-Fi rules the Wi-Fi name was read %d times (a window flashes on Windows each time)", calls)
	}
	_ = c.SetRule("Ufficio", nil, []string{"Lab"})
	for i := 0; i < 20; i++ {
		if e := c.NetFor(); e.SSID != "Lab" {
			t.Fatal("the Wi-Fi rule needs the name")
		}
	}
	if calls != 1 {
		t.Fatalf("with a Wi-Fi rule the name must be read at most every 30 s, read %d times", calls)
	}
}

func TestConcurrentSavesKeepTheConfigValid(t *testing.T) {
	d := t.TempDir()
	a, _ := LoadConfig(d)
	b, _ := LoadConfig(d)
	done := make(chan bool)
	for _, c := range []*Config{a, b} {
		go func(c *Config) {
			for i := 0; i < 200; i++ {
				c.Name = strings.Repeat("x", i%50+1)
				_ = c.Save()
			}
			done <- true
		}(c)
	}
	<-done
	<-done
	if _, err := LoadConfig(d); err != nil {
		t.Fatalf("config.json damaged by concurrent saves: %v", err)
	}
	left, _ := filepath.Glob(filepath.Join(d, "*.tmp"))
	if len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}
