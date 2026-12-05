//go:build linux

package input

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// Hyprland is a PositionSource that talks to the Hyprland IPC socket. It gives
// exact cursor positions and an absolute warp, which plain evdev cannot.
type Hyprland struct{ sock string }

// DetectHyprland returns the adapter when running inside a Hyprland session.
func DetectHyprland() *Hyprland {
	sig := os.Getenv("HYPRLAND_INSTANCE_SIGNATURE")
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if sig == "" || rt == "" {
		return nil
	}
	p := filepath.Join(rt, "hypr", sig, ".socket.sock")
	if _, err := os.Stat(p); err != nil {
		return nil
	}
	return &Hyprland{sock: p}
}

// Name implements PositionSource.
func (h *Hyprland) Name() string { return "hyprland" }

func (h *Hyprland) request(cmd string) ([]byte, error) {
	c, err := net.DialTimeout("unix", h.sock, time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	if _, err := c.Write([]byte(cmd)); err != nil {
		return nil, err
	}
	return io.ReadAll(c)
}

// Position implements PositionSource.
func (h *Hyprland) Position() (int, int, bool) {
	b, err := h.request("j/cursorpos")
	if err != nil {
		return 0, 0, false
	}
	var p struct{ X, Y float64 }
	if json.Unmarshal(b, &p) != nil {
		return 0, 0, false
	}
	return int(p.X), int(p.Y), true
}

// Monitors implements PositionSource (logical pixels, i.e. divided by the scale).
func (h *Hyprland) Monitors() ([]geom.Monitor, error) {
	b, err := h.request("j/monitors")
	if err != nil {
		return nil, err
	}
	var ms []struct {
		Name      string
		Width     int
		Height    int
		X         int
		Y         int
		Scale     float64
		Transform int
	}
	if err := json.Unmarshal(b, &ms); err != nil {
		return nil, err
	}
	var out []geom.Monitor
	for _, m := range ms {
		w, ht := float64(m.Width), float64(m.Height)
		if m.Transform%2 == 1 { // rotated by 90/270 degrees
			w, ht = ht, w
		}
		s := m.Scale
		if s <= 0 {
			s = 1
		}
		out = append(out, geom.Monitor{Name: m.Name, Scale: s,
			Rect: geom.Rect{X: m.X, Y: m.Y, W: int(w/s + 0.5), H: int(ht/s + 0.5)}})
	}
	if len(out) == 0 {
		return nil, errors.New("hyprland: no monitors")
	}
	return out, nil
}

// Warp implements PositionSource.
func (h *Hyprland) Warp(x, y int) error {
	b, err := h.request(fmt.Sprintf("dispatch movecursor %d %d", x, y))
	if err != nil {
		return err
	}
	if string(b) != "ok" {
		return fmt.Errorf("hyprland: %s", b)
	}
	return nil
}
