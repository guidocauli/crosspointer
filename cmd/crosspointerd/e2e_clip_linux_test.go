//go:build linux

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/wlclip"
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

// clipApp copies and pastes like an application of one computer.
type clipApp interface {
	OfferClipboard(fetch func() (string, error)) error
	ReadClipboard() (string, error)
}

type wlApp struct{ k *wlclip.Clipboard }

func (w wlApp) OfferClipboard(f func() (string, error)) error { return w.k.Offer(f) }
func (w wlApp) ReadClipboard() (string, error)                { return w.k.Read() }

func TestEndToEndClipboard(t *testing.T) {
	startX(t, "89", "1280x800")
	startX(t, "90", "1024x768")
	clipCase(t, "24830", "90", "", func() clipApp { return xapp(t, "90") })
}

// TestIONClipboard: the same between an X11 source and a nested ION client
// (data-control protocol). Enable with CROSSPOINTER_ION_DISPLAY like TestIONClient.
func TestIONClipboard(t *testing.T) {
	if os.Getenv("CROSSPOINTER_ION_DISPLAY") == "" {
		t.Skip("set CROSSPOINTER_ION_DISPLAY (nested ION on Xvfb)")
	}
	startX(t, "89", "1280x800")
	clipCase(t, "24840", "", "ion", func() clipApp {
		k, err := wlclip.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k.Close)
		return wlApp{k}
	})
}

func clipCase(t *testing.T, port, cdisp, cbackend string, clientApp func() clipApp) {
	p2 := fmt.Sprint(atoi(port) + 1)
	bin := filepath.Join(t.TempDir(), "crosspointerd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dirS, dirC := t.TempDir(), t.TempDir()
	run(t, bin, dirS, "89", "", "config", "set", "name", "source-pc")
	run(t, bin, dirS, "89", "", "config", "set", "listen", "127.0.0.1:"+port)
	run(t, bin, dirS, "89", "", "config", "set", "pair_addr", "127.0.0.1:"+p2)
	run(t, bin, dirC, cdisp, "", "config", "set", "name", "client-pc")
	run(t, bin, dirC, cdisp, "", "config", "set", "source_addr", "127.0.0.1:"+port)
	if cbackend != "" {
		run(t, bin, dirC, cdisp, "", "config", "set", "backend", cbackend)
	}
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
	run(t, bin, dirC, cdisp, "y\n", "pair", "connect", "127.0.0.1:"+p2)
	if err := listen.Wait(); err != nil {
		t.Fatalf("pair listen: %v\n%s", err, lout.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := func(dir, display, role string) *syncBuf {
		cmd := exec.CommandContext(ctx, bin, "-config", dir, role)
		cmd.Env = append(os.Environ(), "CROSSPOINTER_DEBUG=1")
		if display != "" {
			cmd.Env = append(cmd.Env, "DISPLAY=:"+display, "WAYLAND_DISPLAY=")
		}
		b := &syncBuf{}
		cmd.Stdout, cmd.Stderr = b, b
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return b
	}
	slog := start(dirS, "89", "source")
	time.Sleep(700 * time.Millisecond)
	clog := start(dirC, cdisp, "client")
	defer func() {
		if t.Failed() {
			t.Logf("source log:\n%s\nclient log:\n%s", slog.String(), clog.String())
		}
	}()
	eventually(t, "client connected", func() bool { return strings.Contains(slog.String(), "peer client-pc connected") })
	src := openX(t, "89")
	appS, appC := xapp(t, "89"), clientApp()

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

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }
