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

	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

func (d *xdisp) key(code byte, down bool) {
	typ := byte(xproto.KeyRelease)
	if down {
		typ = xproto.KeyPress
	}
	xtest.FakeInput(d.c, typ, code, 0, d.root, 0, 0, 0)
	d.c.Sync()
}

func (d *xdisp) keyDown(code byte) bool {
	r, err := xproto.QueryKeymap(d.c).Reply()
	return err == nil && r.Keys[code/8]&(1<<(code%8)) != 0
}

// TestEndToEndKeyboard: with the keyboard option on at both ends, the keys typed
// on the source follow the mouse to the client and come back with it.
func TestEndToEndKeyboard(t *testing.T) {
	startX(t, "93", "1280x800")
	startX(t, "94", "1024x768")
	bin := filepath.Join(t.TempDir(), "crosspointerd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dirS, dirC := t.TempDir(), t.TempDir()
	run(t, bin, dirS, "93", "", "config", "set", "name", "source-pc")
	run(t, bin, dirS, "93", "", "config", "set", "listen", "127.0.0.1:24820")
	run(t, bin, dirS, "93", "", "config", "set", "pair_addr", "127.0.0.1:24821")
	run(t, bin, dirS, "93", "", "config", "set", "keyboard", "on")
	run(t, bin, dirC, "94", "", "config", "set", "name", "client-pc")
	run(t, bin, dirC, "94", "", "config", "set", "source_addr", "127.0.0.1:24820")
	run(t, bin, dirC, "94", "", "config", "set", "keyboard", "on")

	run(t, bin, dirS, "", "", "config", "set", "role", "source")
	listen := exec.Command(bin, "-config", dirS, "pair", "listen")
	listen.Env = append(os.Environ(), "DISPLAY=:93", "WAYLAND_DISPLAY=")
	listen.Stdin = strings.NewReader("y\n")
	var lout syncBuf
	listen.Stdout, listen.Stderr = &lout, &lout
	if err := listen.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	run(t, bin, dirC, "94", "y\n", "pair", "connect", "127.0.0.1:24821")
	if err := listen.Wait(); err != nil {
		t.Fatalf("pair listen: %v\n%s", err, lout.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := func(dir, display, role string) *syncBuf {
		cmd := exec.CommandContext(ctx, bin, "-config", dir, role)
		cmd.Env = append(os.Environ(), "DISPLAY=:"+display, "WAYLAND_DISPLAY=")
		b := &syncBuf{}
		cmd.Stdout, cmd.Stderr = b, b
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return b
	}
	slog := start(dirS, "93", "source")
	time.Sleep(700 * time.Millisecond)
	clog := start(dirC, "94", "client")
	defer func() {
		if t.Failed() {
			t.Logf("source log:\n%s\nclient log:\n%s", slog.String(), clog.String())
		}
	}()
	eventually(t, "client connected", func() bool { return strings.Contains(slog.String(), "peer client-pc connected") })
	src, cli := openX(t, "93"), openX(t, "94")

	const a = 38 // X keycode of the A key (evdev 30 + 8)

	// the cursor is local: a key typed now is typed here, not forwarded
	src.key(a, true)
	time.Sleep(150 * time.Millisecond)
	if cli.keyDown(a) {
		t.Fatal("a key reached the client while the cursor was on the source")
	}
	src.key(a, false)

	src.warp(1279, 300)
	eventually(t, "cursor on the client", func() bool { return strings.Contains(slog.String(), "cursor -> client-pc") })
	eventually(t, "source pointer grabbed", func() bool { x, y := src.pos(); return x == 640 && y == 400 })

	// the key typed on the source arrives on the client, and is released with the physical key
	src.key(a, true)
	eventually(t, "key down on the client", func() bool { return cli.keyDown(a) })
	src.key(a, false)
	eventually(t, "key up on the client", func() bool { return !cli.keyDown(a) })

	// a key still held when the cursor leaves is released on the client
	src.key(a, true)
	eventually(t, "key held on the client", func() bool { return cli.keyDown(a) })
	src.move(60, 0) // away from the edge first: the push back must be deliberate
	time.Sleep(100 * time.Millisecond)
	for i := 0; i < 30; i++ {
		src.move(-10, 0)
		time.Sleep(15 * time.Millisecond)
		if strings.Contains(slog.String(), "back to this computer") {
			break
		}
	}
	eventually(t, "cursor back on the source", func() bool { return strings.Contains(slog.String(), "back to this computer") })
	eventually(t, "held key released on the client", func() bool { return !cli.keyDown(a) })
	src.key(a, false)

	// and the keyboard is local again
	src.key(a, true)
	time.Sleep(150 * time.Millisecond)
	if cli.keyDown(a) {
		t.Fatal("a key reached the client after the cursor came back")
	}
	src.key(a, false)
}
