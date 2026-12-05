//go:build linux

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// syncBuf is a bytes.Buffer safe for a child process writing while the test reads.
// the end-to-end tests read the cursor crossings from the logs
func init() {
	_ = os.Setenv("CROSSPOINTER_DEBUG", "1")
	_ = os.Setenv("CROSSPOINTER_INSTANCE", "-") // source and clients on one machine
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type xdisp struct {
	c    *xgb.Conn
	root xproto.Window
}

func startX(t *testing.T, num, geom string) {
	t.Helper()
	x, err := exec.LookPath("Xvfb")
	if err != nil {
		t.Skip("Xvfb not installed")
	}
	cmd := exec.Command(x, ":"+num, "-screen", "0", geom+"x24", "-nolisten", "tcp")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() })
	for i := 0; i < 60; i++ {
		if _, err := os.Stat("/tmp/.X11-unix/X" + num); err == nil {
			time.Sleep(200 * time.Millisecond)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("Xvfb :" + num + " did not start")
}

func openX(t *testing.T, num string) *xdisp {
	t.Helper()
	c, err := xgb.NewConnDisplay(":" + num)
	if err != nil {
		t.Fatal(err)
	}
	if err := xtest.Init(c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return &xdisp{c, xproto.Setup(c).DefaultScreen(c).Root}
}

func (d *xdisp) pos() (int, int) {
	r, err := xproto.QueryPointer(d.c, d.root).Reply()
	if err != nil {
		return -1, -1
	}
	return int(r.RootX), int(r.RootY)
}

func (d *xdisp) warp(x, y int) {
	xproto.WarpPointer(d.c, xproto.WindowNone, d.root, 0, 0, 0, 0, int16(x), int16(y))
	d.c.Sync()
}

func (d *xdisp) move(dx, dy int) {
	xtest.FakeInput(d.c, xproto.MotionNotify, 1, 0, d.root, int16(dx), int16(dy), 0)
	d.c.Sync()
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func run(t *testing.T, bin, dir, display, stdin string, args ...string) {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"-config", dir}, args...)...)
	cmd.Env = append(os.Environ(), "DISPLAY=:"+display, "WAYLAND_DISPLAY=")
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

// TestEndToEndTwoDisplays runs two real daemons on two virtual X servers: it
// pairs them with the confirmation code, moves the cursor across the edge,
// forwards motion, and brings the cursor back.
func TestEndToEndTwoDisplays(t *testing.T) {
	startX(t, "95", "1280x800")
	startX(t, "96", "1024x768")

	bin := filepath.Join(t.TempDir(), "crosspointerd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dirS, dirC := t.TempDir(), t.TempDir()
	run(t, bin, dirS, "95", "", "config", "set", "name", "source-pc")
	run(t, bin, dirS, "95", "", "config", "set", "listen", "127.0.0.1:24810")
	run(t, bin, dirS, "95", "", "config", "set", "pair_addr", "127.0.0.1:24811")
	run(t, bin, dirC, "96", "", "config", "set", "name", "client-pc")
	run(t, bin, dirC, "96", "", "config", "set", "source_addr", "127.0.0.1:24810")

	// pairing, answering "y" on both sides when the codes are shown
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
	run(t, bin, dirC, "96", "y\n", "pair", "connect", "127.0.0.1:24811")
	if err := listen.Wait(); err != nil {
		t.Fatalf("pair listen: %v\n%s", err, lout.String())
	}
	if !strings.Contains(lout.String(), "paired with client-pc") {
		t.Fatalf("pairing output: %s", lout.String())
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
	slog := start(dirS, "95", "source")
	time.Sleep(700 * time.Millisecond)
	clog := start(dirC, "96", "client")
	defer func() {
		if t.Failed() {
			t.Logf("source log:\n%s\nclient log:\n%s", slog.String(), clog.String())
		}
	}()
	eventually(t, "client connected", func() bool { return strings.Contains(slog.String(), "peer client-pc connected") })

	src, cli := openX(t, "95"), openX(t, "96")

	// push the source cursor against the right edge (x=1279): it must appear on the client's left edge
	src.warp(1279, 300)
	eventually(t, "cursor on the client", func() bool { return strings.Contains(slog.String(), "cursor -> client-pc") })
	eventually(t, "client cursor at entry point", func() bool { x, y := cli.pos(); return x == 0 && y == 300 })

	// the source grabs the pointer and parks it at the center of its screen
	eventually(t, "source pointer grabbed", func() bool { x, y := src.pos(); return x == 640 && y == 400 })

	// the physical mouse (simulated through XTEST on the source) now moves the client cursor
	src.move(40, 25)
	eventually(t, "client cursor moved", func() bool { x, y := cli.pos(); return x == 40 && y == 325 })

	// moving left past the client's left edge hands the cursor back to the source
	for i := 0; i < 20; i++ {
		src.move(-10, 0)
		time.Sleep(15 * time.Millisecond)
		if strings.Contains(slog.String(), "back to this computer") {
			break
		}
	}
	eventually(t, "cursor back on the source", func() bool { return strings.Contains(slog.String(), "back to this computer") })
	eventually(t, "source cursor at its right edge", func() bool { x, y := src.pos(); return x == 1279 && y >= 300 && y <= 330 })
	// and the source mouse works normally again
	src.move(-100, 0)
	eventually(t, "source mouse released", func() bool { x, _ := src.pos(); return x < 1200 })
}
