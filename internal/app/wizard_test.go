package app

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/input"
)

func fakeEnv(mons []geom.Monitor, ips ...string) Env {
	return Env{
		NewBackend: func(input.Options) (input.Backend, error) { return input.NewFake(mons...), nil },
		Listen:     func(a string) (closer, error) { return net.Listen("tcp", "127.0.0.1:0") },
		IPs:        func() []string { return ips },
	}
}

func cfgFor(t *testing.T) *Config {
	c, err := LoadConfig(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func find(cs []Check, name string) *Check {
	for i := range cs {
		if cs[i].Name == name {
			return &cs[i]
		}
	}
	return nil
}

func TestPreflightOK(t *testing.T) {
	mon := []geom.Monitor{{Name: "a", Rect: geom.Rect{W: 1920, H: 1080}}}
	for _, role := range []string{RoleSource, RoleClient} {
		cs := Preflight(cfgFor(t), role, fakeEnv(mon, "192.168.1.5"))
		if Blocked(cs) {
			t.Fatalf("%s blocked: %+v", role, cs)
		}
		if c := find(cs, "Schermi"); c == nil || !c.OK || !strings.Contains(c.Detail, "1920×1080") {
			t.Fatalf("screens: %+v", c)
		}
	}
	// only the source needs its ports
	if find(Preflight(cfgFor(t), RoleClient, fakeEnv(mon, "10.0.0.2")), "Porta di collegamento") != nil {
		t.Fatal("client checks the listen port")
	}
}

func TestPreflightProblems(t *testing.T) {
	mon := []geom.Monitor{{Rect: geom.Rect{W: 100, H: 100}}}
	// no network
	if cs := Preflight(cfgFor(t), RoleClient, fakeEnv(mon)); !Blocked(cs) || find(cs, "Rete").OK {
		t.Fatalf("no network not blocking: %+v", cs)
	}
	// port taken
	env := fakeEnv(mon, "10.0.0.2")
	env.Listen = func(string) (closer, error) { return nil, errors.New("address already in use") }
	if cs := Preflight(cfgFor(t), RoleSource, env); !Blocked(cs) || !strings.Contains(find(cs, "Porta di collegamento").Detail, "già") && !strings.Contains(find(cs, "Porta di collegamento").Detail, "in use") {
		t.Fatalf("port: %+v", cs)
	}
	// no monitors
	if cs := Preflight(cfgFor(t), RoleClient, fakeEnv(nil, "10.0.0.2")); !Blocked(cs) || find(cs, "Schermi").OK {
		t.Fatalf("monitors: %+v", cs)
	}
	// backend cannot be created
	env = fakeEnv(mon, "10.0.0.2")
	env.NewBackend = func(input.Options) (input.Backend, error) { return nil, errors.New("no permission") }
	if cs := Preflight(cfgFor(t), RoleClient, env); !Blocked(cs) || find(cs, "Mouse") == nil {
		t.Fatalf("backend: %+v", cs)
	}
	// bad screen override
	c := cfgFor(t)
	c.Screen = "abc"
	if cs := Preflight(c, RoleClient, fakeEnv(mon, "10.0.0.2")); !Blocked(cs) {
		t.Fatalf("screen override: %+v", cs)
	}
}

func TestNormalizeAddr(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.20":       "192.168.1.20:24800",
		" 192.168.1.20:5000": "192.168.1.20:5000",
		"pc.lan":             "pc.lan:24800",
		"[::1]":              "[::1]:24800",
		"[fe80::1]:9":        "[fe80::1]:9",
	} {
		got, err := NormalizeAddr(in, "24800")
		if err != nil || got != want {
			t.Errorf("%q -> %q, %v (want %q)", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "  ", "a b", "host:99999", "host:abc", ":24800", "http://x"} {
		if _, err := NormalizeAddr(bad, "24800"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestApplyWizard(t *testing.T) {
	c := cfgFor(t)
	if err := c.ApplyWizard(RoleClient, "  portatile ", "192.168.1.20"); err != nil {
		t.Fatal(err)
	}
	if c.Role != RoleClient || c.Name != "portatile" || c.SourceAddr != "192.168.1.20:24800" {
		t.Fatalf("%+v", c)
	}
	back, err := LoadConfig(c.Dir())
	if err != nil || back.SourceAddr != "192.168.1.20:24800" {
		t.Fatalf("not saved: %v %+v", err, back)
	}
	if err := c.ApplyWizard(RoleClient, "x", "bad address"); err == nil {
		t.Fatal("bad source accepted")
	}
	if c.SourceAddr != "192.168.1.20:24800" || c.Name != "portatile" {
		t.Fatal("a failed wizard changed the configuration")
	}
	if err := c.ApplyWizard(RoleSource, "", ""); err == nil {
		t.Fatal("empty name accepted")
	}
	if err := c.ApplyWizard("boss", "x", ""); err == nil {
		t.Fatal("unknown role accepted")
	}
	if err := c.ApplyWizard(RoleSource, "scrivania", ""); err != nil || c.Role != RoleSource {
		t.Fatalf("source: %v", err)
	}
}
