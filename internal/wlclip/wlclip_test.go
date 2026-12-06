//go:build linux

package wlclip

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// startSway runs a headless Sway; the test is skipped without it.
// CROSSPOINTER_WAYLAND_TEST=1 uses the compositor of the environment instead
// (e.g. a nested ION).
func startSway(t *testing.T) {
	t.Helper()
	if os.Getenv("CROSSPOINTER_WAYLAND_TEST") != "" {
		return
	}
	path, err := exec.LookPath("sway")
	if err != nil {
		t.Skip("sway not installed")
	}
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	cfg := filepath.Join(dir, "config")
	_ = os.WriteFile(cfg, nil, 0o600)
	cmd := exec.Command(path, "-c", cfg)
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+dir, "WLR_BACKENDS=headless", "WLR_LIBINPUT_NO_DEVICES=1",
		"WLR_RENDERER=pixman", "WAYLAND_DISPLAY=", "DISPLAY=")
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() })
	t.Setenv("XDG_RUNTIME_DIR", dir)
	for i := 0; i < 100; i++ {
		m, _ := filepath.Glob(filepath.Join(dir, "wayland-*"))
		for _, s := range m {
			if !strings.HasSuffix(s, ".lock") {
				t.Setenv("WAYLAND_DISPLAY", filepath.Base(s))
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Skipf("sway did not start:\n%s", out.String())
}

func waitFor(t *testing.T, ok func() bool, msg string) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestDataControlLazyOffer(t *testing.T) {
	startSway(t)
	a, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	t.Logf("protocol: %s", a.Protocol())
	var aSeen, bSeen atomic.Int32
	a.Watch(func() { aSeen.Add(1) })
	b.Watch(func() { bSeen.Add(1) })

	for _, want := range []string{"città ✓", strings.Repeat("grande ", 300000)} {
		var fetched atomic.Int32
		if err := a.Offer(func() (string, error) { fetched.Add(1); return want, nil }); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return bSeen.Load() > 0 }, "b did not see the copy")
		if fetched.Load() != 0 {
			t.Fatal("fetched before paste")
		}
		for i := 0; i < 2; i++ {
			got, err := b.Read()
			if err != nil || got != want {
				t.Fatalf("read %d bytes, %v", len(got), err)
			}
		}
		if fetched.Load() != 1 {
			t.Fatalf("fetched %d times", fetched.Load())
		}
		if _, err := a.Read(); err == nil {
			t.Fatal("own remote text read as local")
		}
		bSeen.Store(0)
	}
	time.Sleep(100 * time.Millisecond)
	if aSeen.Load() != 0 {
		t.Fatalf("own offers seen as copies: %d", aSeen.Load())
	}
	if err := b.Offer(func() (string, error) { return "da b", nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return aSeen.Load() > 0 }, "a did not see b's copy")
	if got, err := a.Read(); err != nil || got != "da b" {
		t.Fatalf("a read %q, %v", got, err)
	}
	// a failed fetch: the paste ends quickly with nothing
	if err := a.Offer(func() (string, error) { return "", os.ErrNotExist }); err != nil {
		t.Fatal(err)
	}
	bSeen.Store(0)
	waitFor(t, func() bool { return bSeen.Load() > 0 }, "b did not see the copy")
	if got, err := b.Read(); err != nil || got != "" {
		t.Fatalf("failed fetch: %q, %v", got, err)
	}
}
