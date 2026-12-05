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

	"github.com/guidocauli/crosspointer/internal/input"
)

// TestIONClient: a Linux X11 source shares its mouse with a nested ION
// compositor through the native "ion" backend. Enable with
// CROSSPOINTER_ION_DISPLAY=:97 (nested ION running, XDG_RUNTIME_DIR set).
func TestIONClient(t *testing.T) {
	if os.Getenv("CROSSPOINTER_ION_DISPLAY") == "" {
		t.Skip("set CROSSPOINTER_ION_DISPLAY (nested ION on Xvfb)")
	}
	startX(t, "95", "1280x800")
	bin := filepath.Join(t.TempDir(), "crosspointerd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dirS, dirC := t.TempDir(), t.TempDir()
	run(t, bin, dirS, "95", "", "config", "set", "name", "source-pc")
	run(t, bin, dirS, "95", "", "config", "set", "listen", "127.0.0.1:24810")
	run(t, bin, dirS, "95", "", "config", "set", "pair_addr", "127.0.0.1:24811")
	run(t, bin, dirC, "", "", "config", "set", "name", "ion-pc")
	run(t, bin, dirC, "", "", "config", "set", "backend", "ion")
	run(t, bin, dirC, "", "", "config", "set", "source_addr", "127.0.0.1:24810")

	run(t, bin, dirS, "", "", "config", "set", "role", "source")
	listen := exec.Command(bin, "-config", dirS, "pair", "listen")
	listen.Env = append(os.Environ(), "DISPLAY=:95", "WAYLAND_DISPLAY=")
	listen.Stdin = strings.NewReader("y\n")
	var lout syncBuf
	listen.Stdout, listen.Stderr = &lout, &lout
	if err := listen.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	run(t, bin, dirC, "", "y\n", "pair", "connect", "127.0.0.1:24811")
	if err := listen.Wait(); err != nil {
		t.Fatalf("pair listen: %v\n%s", err, lout.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := exec.CommandContext(ctx, bin, "-config", dirS, "source")
	src.Env = append(os.Environ(), "DISPLAY=:95", "WAYLAND_DISPLAY=")
	slog := &syncBuf{}
	src.Stdout, src.Stderr = slog, slog
	if err := src.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	cl := exec.CommandContext(ctx, bin, "-config", dirC, "client")
	clog := &syncBuf{}
	cl.Stdout, cl.Stderr = clog, clog
	if err := cl.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() {
			t.Logf("source:\n%s\nclient:\n%s", slog.String(), clog.String())
		}
	}()
	eventually(t, "ion client connected", func() bool { return strings.Contains(slog.String(), "peer ion-pc connected") })
	if !strings.Contains(clog.String(), "input backend: ion") {
		t.Fatalf("client did not use the ion backend:\n%s", clog.String())
	}
	probe := input.DetectION()
	defer probe.Close()

	s := openX(t, "95")
	s.warp(1279, 300)
	eventually(t, "cursor on ION", func() bool { return strings.Contains(slog.String(), "cursor -> ion-pc") })
	eventually(t, "ION cursor at entry", func() bool { x, y, _ := probe.Position(); return x <= 1 && y >= 295 && y <= 305 })
	eventually(t, "source grabbed", func() bool { x, y := s.pos(); return x == 640 && y == 400 })
	s.move(40, 25)
	eventually(t, "ION cursor moved", func() bool { x, y, _ := probe.Position(); return x >= 38 && x <= 42 && y >= 322 && y <= 328 })
	for i := 0; i < 20; i++ {
		s.move(-10, 0)
		time.Sleep(15 * time.Millisecond)
		if strings.Contains(slog.String(), "back to this computer") {
			break
		}
	}
	eventually(t, "back on the source", func() bool { return strings.Contains(slog.String(), "back to this computer") })
}
