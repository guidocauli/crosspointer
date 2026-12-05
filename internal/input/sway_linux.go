//go:build linux

package input

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// Sway is a PositionSource for Sway (and compatible wlroots compositors that
// speak the i3 IPC): exact monitors in logical pixels and an absolute warp. Sway
// does not expose the cursor position, so Position is not available and the
// evdev backend keeps estimating it (resynchronised on every warp).
type Sway struct{ sock string }

// DetectSway returns the adapter when running inside a Sway session.
func DetectSway() *Sway {
	p := os.Getenv("SWAYSOCK")
	if p == "" {
		return nil
	}
	if _, err := os.Stat(p); err != nil {
		return nil
	}
	return &Sway{sock: p}
}

// Name implements PositionSource.
func (s *Sway) Name() string { return "sway" }

// i3 IPC message types used here.
const (
	swayRunCommand = 0
	swayGetOutputs = 3
)

func (s *Sway) request(typ uint32, payload string) ([]byte, error) {
	c, err := net.DialTimeout("unix", s.sock, time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	hdr := make([]byte, 14)
	copy(hdr, "i3-ipc")
	binary.LittleEndian.PutUint32(hdr[6:], uint32(len(payload)))
	binary.LittleEndian.PutUint32(hdr[10:], typ)
	if _, err := c.Write(append(hdr, payload...)); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(c, hdr); err != nil {
		return nil, err
	}
	if string(hdr[:6]) != "i3-ipc" {
		return nil, errors.New("sway: bad IPC reply")
	}
	n := binary.LittleEndian.Uint32(hdr[6:])
	if n > 1<<20 {
		return nil, errors.New("sway: reply too large")
	}
	body := make([]byte, n)
	_, err = io.ReadFull(c, body)
	return body, err
}

// Monitors implements PositionSource (rect is already in logical pixels).
func (s *Sway) Monitors() ([]geom.Monitor, error) {
	b, err := s.request(swayGetOutputs, "")
	if err != nil {
		return nil, err
	}
	var outs []struct {
		Name   string  `json:"name"`
		Active bool    `json:"active"`
		Scale  float64 `json:"scale"`
		Rect   struct{ X, Y, Width, Height int }
	}
	if err := json.Unmarshal(b, &outs); err != nil {
		return nil, err
	}
	var ms []geom.Monitor
	for _, o := range outs {
		if !o.Active || o.Rect.Width <= 0 || o.Rect.Height <= 0 {
			continue
		}
		sc := o.Scale
		if sc <= 0 {
			sc = 1
		}
		ms = append(ms, geom.Monitor{Name: o.Name, Scale: sc,
			Rect: geom.Rect{X: o.Rect.X, Y: o.Rect.Y, W: o.Rect.Width, H: o.Rect.Height}})
	}
	if len(ms) == 0 {
		return nil, errors.New("sway: no active outputs")
	}
	return ms, nil
}

// Position implements PositionSource: not available in Sway.
func (s *Sway) Position() (int, int, bool) { return 0, 0, false }

// Warp implements PositionSource.
func (s *Sway) Warp(x, y int) error {
	b, err := s.request(swayRunCommand, fmt.Sprintf("seat - cursor set %d %d", x, y))
	if err != nil {
		return err
	}
	var rs []struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(b, &rs); err != nil {
		return err
	}
	for _, r := range rs {
		if !r.Success {
			return fmt.Errorf("sway: %s", r.Error)
		}
	}
	return nil
}
