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

// TestIONSourceKeyboard: a Core:WM (ION) source shares mouse and keyboard with
// an X11 client: the keys typed on ION while the cursor is on the client are
// typed there. Enable with CROSSPOINTER_ION_DISPLAY=:97 (nested ION running).
func TestIONSourceKeyboard(t *testing.T) {
	disp := os.Getenv("CROSSPOINTER_ION_DISPLAY")
	if disp == "" {
		t.Skip("set CROSSPOINTER_ION_DISPLAY (nested ION on Xvfb)")
	}
	startX(t, "92", "1024x768")
	bin := filepath.Join(t.TempDir(), "crosspointerd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dirS, dirC := t.TempDir(), t.TempDir()
	run(t, bin, dirS, "", "", "config", "set", "name", "ion-src")
	run(t, bin, dirS, "", "", "config", "set", "backend", "ion")
	run(t, bin, dirS, "", "", "config", "set", "keyboard", "on")
	run(t, bin, dirS, "", "", "config", "set", "listen", "127.0.0.1:24830")
	run(t, bin, dirS, "", "", "config", "set", "pair_addr", "127.0.0.1:24831")
	run(t, bin, dirC, "92", "", "config", "set", "name", "x-cli")
	run(t, bin, dirC, "92", "", "config", "set", "backend", "x11")
	run(t, bin, dirC, "92", "", "config", "set", "keyboard", "on")
	run(t, bin, dirC, "92", "", "config", "set", "port", "24830")
	run(t, bin, dirC, "92", "", "config", "set", "pair_port", "24831")
	run(t, bin, dirC, "92", "", "config", "set", "source_addr", "127.0.0.1") // the port comes from the configuration

	run(t, bin, dirS, "", "", "config", "set", "role", "source")
	listen := exec.Command(bin, "-config", dirS, "pair", "listen")
	listen.Stdin = strings.NewReader("y\n")
	var lout syncBuf
	listen.Stdout, listen.Stderr = &lout, &lout
	if err := listen.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	run(t, bin, dirC, "92", "y\n", "pair", "connect", "127.0.0.1") // default pairing port
	if err := listen.Wait(); err != nil {
		t.Fatalf("pair listen: %v\n%s", err, lout.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := exec.CommandContext(ctx, bin, "-config", dirS, "source")
	src.Env = append(os.Environ(), "WAYLAND_DISPLAY=", "DISPLAY=")
	slog := &syncBuf{}
	src.Stdout, src.Stderr = slog, slog
	if err := src.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	cl := exec.CommandContext(ctx, bin, "-config", dirC, "client")
	cl.Env = append(os.Environ(), "DISPLAY=:92", "WAYLAND_DISPLAY=")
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
	eventually(t, "client connected", func() bool { return strings.Contains(slog.String(), "peer x-cli connected") })
	if !strings.Contains(slog.String(), "keyboard: follows the cursor") {
		t.Fatalf("keyboard not following:\n%s", slog.String())
	}

	ion := input.DetectION()
	defer ion.Close()
	ms, _ := ion.Monitors()
	w := ms[0].Rect.W
	xdo := func(args ...string) {
		c := exec.Command("xdotool", args...)
		c.Env = append(os.Environ(), "DISPLAY="+disp)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("xdotool %v: %v %s", args, err, out)
		}
	}
	// the nested ION window must have the X focus to get the "physical" keys
	out, _ := func() ([]byte, error) {
		c := exec.Command("xdotool", "search", "--name", ".")
		c.Env = append(os.Environ(), "DISPLAY="+disp)
		return c.Output()
	}()
	for _, id := range strings.Fields(string(out)) {
		xdo("windowfocus", id)
	}
	_ = ion.Warp(w-1, 300)
	eventually(t, "cursor on the client", func() bool { return strings.Contains(slog.String(), "cursor -> x-cli") })

	c := openX(t, "92")
	xdo("keydown", "a")
	eventually(t, "'a' held on the client", func() bool { return c.keyDown(38) })
	xdo("keyup", "a")
	eventually(t, "'a' released on the client", func() bool { return !c.keyDown(38) })
}
