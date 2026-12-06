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

// xapp opens a clipboard user on display num: it copies and pastes like an
// application of that computer.
func xapp(t *testing.T, num string) *input.X11 {
	t.Helper()
	old := os.Getenv("DISPLAY")
	os.Setenv("DISPLAY", ":"+num)
	defer os.Setenv("DISPLAY", old)
	b, err := input.NewX11()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

func TestEndToEndClipboard(t *testing.T) {
	startX(t, "89", "1280x800")
	startX(t, "90", "1024x768")
	bin := filepath.Join(t.TempDir(), "crosspointerd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dirS, dirC := t.TempDir(), t.TempDir()
	run(t, bin, dirS, "89", "", "config", "set", "name", "source-pc")
	run(t, bin, dirS, "89", "", "config", "set", "listen", "127.0.0.1:24830")
	run(t, bin, dirS, "89", "", "config", "set", "pair_addr", "127.0.0.1:24831")
	run(t, bin, dirC, "90", "", "config", "set", "name", "client-pc")
	run(t, bin, dirC, "90", "", "config", "set", "source_addr", "127.0.0.1:24830")
	run(t, bin, dirS, "", "", "config", "set", "role", "source")
	listen := exec.Command(bin, "-config", dirS, "pair", "listen")
	listen.Env = append(os.Environ(), "DISPLAY=:89", "WAYLAND_DISPLAY=")
	listen.Stdin = strings.NewReader("y\n")
	var lout syncBuf
	listen.Stdout, listen.Stderr = &lout, &lout
	if err := listen.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	run(t, bin, dirC, "90", "y\n", "pair", "connect", "127.0.0.1:24831")
	if err := listen.Wait(); err != nil {
		t.Fatalf("pair listen: %v\n%s", err, lout.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := func(dir, display, role string) *syncBuf {
		cmd := exec.CommandContext(ctx, bin, "-config", dir, role)
		cmd.Env = append(os.Environ(), "DISPLAY=:"+display, "WAYLAND_DISPLAY=", "CROSSPOINTER_DEBUG=1")
		b := &syncBuf{}
		cmd.Stdout, cmd.Stderr = b, b
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return b
	}
	slog := start(dirS, "89", "source")
	time.Sleep(700 * time.Millisecond)
	clog := start(dirC, "90", "client")
	defer func() {
		if t.Failed() {
			t.Logf("source log:\n%s\nclient log:\n%s", slog.String(), clog.String())
		}
	}()
	eventually(t, "client connected", func() bool { return strings.Contains(slog.String(), "peer client-pc connected") })
	src := openX(t, "89")
	appS, appC := xapp(t, "89"), xapp(t, "90")

	// copied on the source, pasted on the client
	const one, two = "copiato sulla sorgente ✓", "copiato sul client ✓"
	if err := appS.OfferClipboard(func() (string, error) { return one, nil }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	src.warp(1279, 300)
	eventually(t, "cursor on the client", func() bool { return strings.Contains(slog.String(), "cursor -> client-pc") })
	eventually(t, "paste on the client", func() bool { s, err := appC.ReadClipboard(); return err == nil && s == one })

	// copied on the client, pasted on the source
	if err := appC.OfferClipboard(func() (string, error) { return two, nil }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	src.move(60, 0)
	time.Sleep(100 * time.Millisecond)
	for i := 0; i < 30 && !strings.Contains(slog.String(), "back to this computer"); i++ {
		src.move(-10, 0)
		time.Sleep(15 * time.Millisecond)
	}
	eventually(t, "cursor back on the source", func() bool { return strings.Contains(slog.String(), "back to this computer") })
	eventually(t, "paste on the source", func() bool { s, err := appS.ReadClipboard(); return err == nil && s == two })

	for _, l := range []string{slog.String(), clog.String()} {
		if strings.Contains(l, "copiato") {
			t.Fatal("the clipboard text reached a log")
		}
	}
}
