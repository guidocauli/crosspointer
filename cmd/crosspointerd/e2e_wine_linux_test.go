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

// wineRun runs the Windows build of the daemon under Wine with a minimal
// environment (Wine aborts on some glibc tunables set by sandboxes).
func wineCmd(ctx context.Context, exe, prefix, display, stdin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "wine", append([]string{exe}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "WINEPREFIX=" + prefix, "DISPLAY=:" + display, "WINEDEBUG=-all", "CROSSPOINTER_DEBUG=1", "CROSSPOINTER_INSTANCE=-"}
	cmd.Stdin = strings.NewReader(stdin)
	return cmd
}

// TestWineClient pairs and connects the Windows daemon (under Wine) as a
// client of a Linux source, then crosses the edge and returns. Enabled with
// CROSSPOINTER_WINE=1.
func TestWineClient(t *testing.T) {
	if os.Getenv("CROSSPOINTER_WINE") == "" {
		t.Skip("set CROSSPOINTER_WINE=1 (needs wine and Xvfb)")
	}
	startX(t, "95", "1280x800")
	startX(t, "93", "1024x768")
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "crosspointerd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	exe := filepath.Join(tmp, "crosspointerd.exe")
	b := exec.Command("go", "build", "-o", exe, ".")
	b.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build exe: %v\n%s", err, out)
	}
	prefix := filepath.Join(tmp, "pfx")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if out, err := wineCmd(ctx, "wineboot", prefix, "93", "", "-u").CombinedOutput(); err != nil {
		t.Fatalf("wineboot: %v\n%s", err, out)
	}
	dirS := filepath.Join(tmp, "s")
	dirC := filepath.Join(tmp, "c")
	zC := `Z:` + strings.ReplaceAll(dirC, "/", `\`)
	run(t, bin, dirS, "95", "", "config", "set", "name", "source-pc")
	run(t, bin, dirS, "95", "", "config", "set", "listen", "127.0.0.1:24810")
	run(t, bin, dirS, "95", "", "config", "set", "pair_addr", "127.0.0.1:24811")
	wrun := func(stdin string, args ...string) string {
		out, err := wineCmd(ctx, exe, prefix, "93", stdin, append([]string{"-config", zC}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run(t, bin, dirS, "95", "", "config", "set", "keyboard", "on")
	wrun("", "config", "set", "keyboard", "on")
	wrun("", "config", "set", "name", "win-pc")
	wrun("", "config", "set", "source_addr", "127.0.0.1:24810")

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
	pout := wrun("y\n", "pair", "connect", "127.0.0.1:24811")
	if err := listen.Wait(); err != nil {
		t.Fatalf("pair listen: %v\n%s\nclient:\n%s", err, lout.String(), pout)
	}
	if !strings.Contains(lout.String(), "paired with win-pc") {
		t.Fatalf("pairing output: %s", lout.String())
	}

	src := exec.CommandContext(ctx, bin, "-config", dirS, "source")
	src.Env = append(os.Environ(), "DISPLAY=:95", "WAYLAND_DISPLAY=")
	slog := &syncBuf{}
	src.Stdout, src.Stderr = slog, slog
	if err := src.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	cl := wineCmd(ctx, exe, prefix, "93", "", "-config", zC, "client")
	clog := &syncBuf{}
	cl.Stdout, cl.Stderr = clog, clog
	if err := cl.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() {
			t.Logf("source log:\n%s\nclient log:\n%s", slog.String(), clog.String())
		}
	}()
	eventually(t, "windows client connected", func() bool { return strings.Contains(slog.String(), "peer win-pc connected") })

	s, c := openX(t, "95"), openX(t, "93")
	s.warp(1279, 300)
	eventually(t, "cursor on the windows client", func() bool { return strings.Contains(slog.String(), "cursor -> win-pc") })
	eventually(t, "wine cursor at entry", func() bool { x, y := c.pos(); return x <= 2 && y >= 295 && y <= 305 })
	eventually(t, "source grabbed", func() bool { x, y := s.pos(); return x == 640 && y == 400 })
	s.move(40, 25)
	eventually(t, "wine cursor moved", func() bool { x, y := c.pos(); return x >= 38 && x <= 42 && y >= 322 && y <= 328 })
	// keys typed on the Linux source are sent to the Windows client: SendInput must accept them
	// (Wine keeps injected input to itself, so only the absence of errors can be checked here)
	s.key(38, true)
	s.key(38, false)
	s.key(105+8, true) // right arrow (extended key)
	s.key(105+8, false)
	time.Sleep(500 * time.Millisecond)
	if strings.Contains(clog.String(), "key 30:") || strings.Contains(clog.String(), "key 105:") {
		t.Fatalf("the Windows client could not inject keys:\n%s", clog.String())
	}
	if strings.Contains(slog.String(), "keyboard: cannot capture") {
		t.Fatalf("source could not capture the keyboard:\n%s", slog.String())
	}
	for i := 0; i < 20; i++ {
		s.move(-10, 0)
		time.Sleep(15 * time.Millisecond)
		if strings.Contains(slog.String(), "back to this computer") {
			break
		}
	}
	eventually(t, "back on the source", func() bool { return strings.Contains(slog.String(), "back to this computer") })
}

// TestWineSource runs the Windows daemon under Wine as the source (low-level
// mouse hook) and a Linux daemon as the client on its right.
func TestWineSource(t *testing.T) {
	if os.Getenv("CROSSPOINTER_WINE") == "" {
		t.Skip("set CROSSPOINTER_WINE=1 (needs wine and Xvfb)")
	}
	startX(t, "93", "1024x768")
	startX(t, "96", "1280x800")
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "crosspointerd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	exe := filepath.Join(tmp, "crosspointerd.exe")
	b := exec.Command("go", "build", "-o", exe, ".")
	b.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build exe: %v\n%s", err, out)
	}
	prefix := filepath.Join(tmp, "pfx")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if out, err := wineCmd(ctx, "wineboot", prefix, "93", "", "-u").CombinedOutput(); err != nil {
		t.Fatalf("wineboot: %v\n%s", err, out)
	}
	dirS := filepath.Join(tmp, "s")
	dirC := filepath.Join(tmp, "c")
	zS := `Z:` + strings.ReplaceAll(dirS, "/", `\`)
	wrun := func(stdin string, args ...string) string {
		out, err := wineCmd(ctx, exe, prefix, "93", stdin, append([]string{"-config", zS}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	wrun("", "config", "set", "name", "win-source")
	wrun("", "config", "set", "listen", "127.0.0.1:24810")
	wrun("", "config", "set", "pair_addr", "127.0.0.1:24811")
	wrun("", "config", "set", "keyboard", "on")
	run(t, bin, dirC, "96", "", "config", "set", "keyboard", "on")
	run(t, bin, dirC, "96", "", "config", "set", "name", "linux-client")
	run(t, bin, dirC, "96", "", "config", "set", "source_addr", "127.0.0.1:24810")

	wrun("", "config", "set", "role", "source")
	listen := wineCmd(ctx, exe, prefix, "93", "y\n", "-config", zS, "pair", "listen")
	var lout syncBuf
	listen.Stdout, listen.Stderr = &lout, &lout
	if err := listen.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	run(t, bin, dirC, "96", "y\n", "pair", "connect", "127.0.0.1:24811")
	if err := listen.Wait(); err != nil {
		t.Fatalf("pair listen: %v\n%s", err, lout.String())
	}
	if !strings.Contains(lout.String(), "paired with linux-client") {
		t.Fatalf("pairing output: %s", lout.String())
	}

	src := wineCmd(ctx, exe, prefix, "93", "", "-config", zS, "source")
	slog := &syncBuf{}
	src.Stdout, src.Stderr = slog, slog
	if err := src.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	cl := exec.CommandContext(ctx, bin, "-config", dirC, "client")
	cl.Env = append(os.Environ(), "DISPLAY=:96", "WAYLAND_DISPLAY=")
	clog := &syncBuf{}
	cl.Stdout, cl.Stderr = clog, clog
	if err := cl.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() {
			t.Logf("source log:\n%s\nclient log:\n%s", slog.String(), clog.String())
		}
	}()
	eventually(t, "linux client connected", func() bool { return strings.Contains(slog.String(), "peer linux-client connected") })

	s, c := openX(t, "93"), openX(t, "96")
	s.warp(1023, 300)
	eventually(t, "cursor on the linux client", func() bool { return strings.Contains(slog.String(), "cursor -> linux-client") })
	eventually(t, "client cursor at entry", func() bool { x, y := c.pos(); return x == 0 && y >= 295 && y <= 305 })
	time.Sleep(500 * time.Millisecond)
	s.move(40, 25)
	eventually(t, "client cursor moved", func() bool { x, y := c.pos(); return x >= 38 && x <= 42 && y >= 322 && y <= 328 })
	// the keyboard of the Windows source (low level keyboard hook) types on the Linux client
	s.key(38, true)
	eventually(t, "key down on the linux client", func() bool { return c.keyDown(38) })
	s.key(38, false)
	eventually(t, "key up on the linux client", func() bool { return !c.keyDown(38) })
	for i := 0; i < 20; i++ {
		s.move(-10, 0)
		time.Sleep(30 * time.Millisecond)
		if strings.Contains(slog.String(), "back to this computer") {
			break
		}
	}
	eventually(t, "back on the windows source", func() bool { return strings.Contains(slog.String(), "back to this computer") })
}
