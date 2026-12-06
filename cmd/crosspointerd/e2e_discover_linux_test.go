//go:build linux

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A paired client without the source address finds its source on the network.
func TestClientFindsItsSourceOnTheNetwork(t *testing.T) { discoverCase(t, false) }

// The client starts first: the source comes up a moment later.
func TestClientFindsASourceStartedLater(t *testing.T) { discoverCase(t, true) }

func discoverCase(t *testing.T, clientFirst bool) {
	startX(t, "86", "1024x768")
	startX(t, "85", "1024x768")
	bin := filepath.Join(t.TempDir(), "crosspointerd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dirS, dirC := t.TempDir(), t.TempDir()
	for _, kv := range [][]string{{"name", "desk"}, {"backend", "x11"}, {"role", "source"}, {"listen", "127.0.0.1:24850"}, {"pair_addr", "127.0.0.1:24851"}} {
		run(t, bin, dirS, "86", "", append([]string{"config", "set"}, kv...)...)
	}
	setJSON(t, dirS, `"discovery_port": 24852`)
	for _, kv := range [][]string{{"name", "laptop"}, {"backend", "x11"}, {"port", "24850"}, {"pair_port", "24851"}} {
		run(t, bin, dirC, "85", "", append([]string{"config", "set"}, kv...)...)
	}
	setJSON(t, dirC, `"discovery_port": 24852`)

	// pairing (the client is told the address once, for the pairing only)
	listen := exec.Command(bin, "-config", dirS, "pair", "listen")
	listen.Stdin = strings.NewReader("y\n")
	var lout syncBuf
	listen.Stdout, listen.Stderr = &lout, &lout
	if err := listen.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	run(t, bin, dirC, "85", "y\n", "pair", "connect", "127.0.0.1")
	if err := listen.Wait(); err != nil {
		t.Fatalf("pair listen: %v\n%s", err, lout.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slog, clog := &syncBuf{}, &syncBuf{}
	startClient := func() {
		cl := exec.CommandContext(ctx, bin, "-config", dirC, "client") // no source_addr
		cl.Env = append(os.Environ(), "DISPLAY=:85", "WAYLAND_DISPLAY=")
		cl.Stdout, cl.Stderr = clog, clog
		if err := cl.Start(); err != nil {
			t.Fatal(err)
		}
	}
	if clientFirst {
		startClient()
		time.Sleep(3 * time.Second)
	}
	src := exec.CommandContext(ctx, bin, "-config", dirS, "source")
	src.Env = append(os.Environ(), "DISPLAY=:86", "WAYLAND_DISPLAY=")
	src.Stdout, src.Stderr = slog, slog
	if err := src.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)

	// the list from the command line
	dc := exec.Command(bin, "-config", dirC, "discover")
	dc.Env = append(os.Environ(), "DISPLAY=:85", "WAYLAND_DISPLAY=")
	ob, _ := dc.CombinedOutput()
	out := string(ob)
	if !strings.Contains(out, "desk") || !strings.Contains(out, "paired") {
		t.Fatalf("discover:\n%s", out)
	}

	if !clientFirst {
		startClient()
	}
	defer func() {
		if t.Failed() {
			t.Logf("source:\n%s\nclient:\n%s", slog.String(), clog.String())
		}
	}()
	eventually(t, "client found the source", func() bool { return strings.Contains(clog.String(), "source found on the network at 127.0.0.1:24850") })
	eventually(t, "client connected", func() bool { return strings.Contains(slog.String(), "peer laptop connected") })
}

// setJSON adds a raw key to config.json (keys the CLI does not set).
func setJSON(t *testing.T, dir, kv string) {
	t.Helper()
	p := filepath.Join(dir, "config.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.TrimSpace(string(b))
	s = strings.TrimSuffix(s, "}") + ",\n  " + kv + "\n}"
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}
