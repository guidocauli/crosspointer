//go:build linux

package input

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// TestSwayLive runs against a real Sway (headless: WLR_BACKENDS=headless sway)
// when SWAYSOCK is set.
func TestSwayLive(t *testing.T) {
	s := DetectSway()
	if s == nil {
		t.Skip("no Sway session (SWAYSOCK)")
	}
	ms, err := s.Monitors()
	if err != nil || len(ms) == 0 {
		t.Fatalf("monitors: %v %v", ms, err)
	}
	for _, m := range ms {
		if m.Rect.W <= 0 || m.Rect.H <= 0 || m.Scale <= 0 {
			t.Errorf("bad monitor %+v", m)
		}
	}
	if err := s.Warp(ms[0].Rect.X+10, ms[0].Rect.Y+10); err != nil {
		t.Errorf("warp: %v", err)
	}
	if _, _, ok := s.Position(); ok {
		t.Error("sway cannot report the position")
	}
}

type fakeSrc struct {
	warps [][2]int
}

func (f *fakeSrc) Name() string                      { return "fake" }
func (f *fakeSrc) Monitors() ([]geom.Monitor, error) { return nil, nil }
func (f *fakeSrc) Position() (int, int, bool)        { return 0, 0, false }
func (f *fakeSrc) Warp(x, y int) error               { f.warps = append(f.warps, [2]int{x, y}); return nil }

// A source that cannot read the position (Sway) must still leave the evdev
// estimate where the compositor put the cursor.
func TestEvdevWarpResyncsEstimate(t *testing.T) {
	src := &fakeSrc{}
	e := &Evdev{src: src, mons: []geom.Monitor{{Rect: geom.Rect{W: 1920, H: 1080}}}, events: make(chan Event, 1)}
	if err := e.Warp(700, 300); err != nil {
		t.Fatal(err)
	}
	if x, y, ok := e.Position(); !ok || x != 700 || y != 300 {
		t.Fatalf("position after warp: %d,%d %v", x, y, ok)
	}
}

func TestNiriOutputs(t *testing.T) {
	dir, err := os.MkdirTemp("", "niri")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "niri.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var got string
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		got, _ = bufio.NewReader(c).ReadString('\n')
		_, _ = c.Write([]byte(`{"Ok":{"Outputs":{` +
			`"eDP-1":{"name":"eDP-1","logical":{"x":0,"y":0,"width":1440,"height":900,"scale":2.0,"transform":"Normal"}},` +
			`"DP-2":{"name":"DP-2","logical":{"x":1440,"y":-100,"width":2560,"height":1440,"scale":1.0,"transform":"Normal"}},` +
			`"HDMI-A-1":{"name":"HDMI-A-1","logical":null}}}}` + "\n"))
	}()
	n := &Niri{sock: sock}
	ms, err := n.Monitors()
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if got != "\"Outputs\"\n" {
		t.Errorf("request: %q", got)
	}
	if len(ms) != 2 || ms[0].Name != "DP-2" || ms[0].Rect != (geom.Rect{X: 1440, Y: -100, W: 2560, H: 1440}) || ms[1].Scale != 2 {
		t.Fatalf("monitors: %+v", ms)
	}
	if err := n.Warp(1, 1); err != ErrUnsupported {
		t.Errorf("warp: %v", err)
	}
}
