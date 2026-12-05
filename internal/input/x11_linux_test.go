//go:build linux

package input

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// startXvfb launches a private X server; the test is skipped when Xvfb is absent.
func startXvfb(t *testing.T) {
	t.Helper()
	path, err := exec.LookPath("Xvfb")
	if err != nil {
		t.Skip("Xvfb not installed")
	}
	cmd := exec.Command(path, ":97", "-screen", "0", "1280x800x24", "-nolisten", "tcp")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() })
	t.Setenv("DISPLAY", ":97")
	for i := 0; i < 50; i++ {
		if _, err := os.Stat("/tmp/.X11-unix/X97"); err == nil {
			time.Sleep(200 * time.Millisecond)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("Xvfb did not start")
}

func TestX11InjectAndPosition(t *testing.T) {
	startXvfb(t)
	b, err := NewX11()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	mons, _ := b.Monitors()
	if len(mons) == 0 || mons[0].Rect.W != 1280 || mons[0].Rect.H != 800 {
		t.Fatalf("monitors: %+v", mons)
	}
	if err := b.Warp(100, 200); err != nil {
		t.Fatal(err)
	}
	if x, y, ok := b.Position(); !ok || x != 100 || y != 200 {
		t.Fatalf("position after warp: %d,%d %v", x, y, ok)
	}
	b.Move(15, -20)
	time.Sleep(50 * time.Millisecond)
	if x, y, _ := b.Position(); x != 115 || y != 180 {
		t.Fatalf("position after move: %d,%d", x, y)
	}
	b.Move(5000, 5000) // clamped to the screen
	time.Sleep(50 * time.Millisecond)
	if x, y, _ := b.Position(); x != 1279 || y != 799 {
		t.Fatalf("clamp: %d,%d", x, y)
	}
}

func TestX11GrabCapturesInjectedInput(t *testing.T) {
	startXvfb(t)
	cap, err := NewX11()
	if err != nil {
		t.Fatal(err)
	}
	defer cap.Close()
	inj, err := NewX11() // a second client plays the role of the physical mouse
	if err != nil {
		t.Fatal(err)
	}
	defer inj.Close()
	cap.Start()
	cap.Warp(1279, 400)
	if err := cap.SetGrab(true); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)

	inj.Move(7, 3) // from the grab center
	inj.Press(Left, true)
	inj.Press(Left, false)
	inj.Wheel(0, 120)

	var gotMove, gotDown, gotUp, gotWheel bool
	deadline := time.After(2 * time.Second)
	for !(gotMove && gotDown && gotUp && gotWheel) {
		select {
		case e := <-cap.Events():
			switch {
			case e.Kind == Motion && e.DX == 7 && e.DY == 3:
				gotMove = true
			case e.Kind == ButtonEvent && e.Button == Left && e.Down:
				gotDown = true
			case e.Kind == ButtonEvent && e.Button == Left && !e.Down:
				gotUp = true
			case e.Kind == Scroll && e.DY == 120:
				gotWheel = true
			}
		case <-deadline:
			t.Fatalf("missing events: move=%v down=%v up=%v wheel=%v", gotMove, gotDown, gotUp, gotWheel)
		}
	}
	if err := cap.SetGrab(false); err != nil {
		t.Fatal(err)
	}
}
