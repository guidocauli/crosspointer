//go:build linux

package input

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// Niri is a PositionSource for the Niri compositor. Its IPC lists the outputs
// with their logical geometry, but offers neither the cursor position nor a
// warp, so Position is unavailable and Warp returns ErrUnsupported: the evdev
// backend then estimates the position and warps with its uinput absolute device.
type Niri struct{ sock string }

// DetectNiri returns the adapter when running inside a Niri session.
func DetectNiri() *Niri {
	p := os.Getenv("NIRI_SOCKET")
	if p == "" {
		return nil
	}
	if _, err := os.Stat(p); err != nil {
		return nil
	}
	return &Niri{sock: p}
}

// Name implements PositionSource.
func (n *Niri) Name() string { return "niri" }

// Monitors implements PositionSource.
func (n *Niri) Monitors() ([]geom.Monitor, error) {
	c, err := net.DialTimeout("unix", n.sock, time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write([]byte("\"Outputs\"\n")); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var reply struct {
		Ok *struct {
			Outputs map[string]struct {
				Logical *struct {
					X, Y          int
					Width, Height int
					Scale         float64
				} `json:"logical"`
			} `json:"Outputs"`
		} `json:"Ok"`
		Err string `json:"Err"`
	}
	if err := json.Unmarshal(line, &reply); err != nil {
		return nil, err
	}
	if reply.Err != "" {
		return nil, fmt.Errorf("niri: %s", reply.Err)
	}
	if reply.Ok == nil {
		return nil, errors.New("niri: unexpected reply")
	}
	var ms []geom.Monitor
	for name, o := range reply.Ok.Outputs {
		l := o.Logical
		if l == nil || l.Width <= 0 || l.Height <= 0 { // disabled output
			continue
		}
		sc := l.Scale
		if sc <= 0 {
			sc = 1
		}
		ms = append(ms, geom.Monitor{Name: name, Scale: sc, Rect: geom.Rect{X: l.X, Y: l.Y, W: l.Width, H: l.Height}})
	}
	if len(ms) == 0 {
		return nil, errors.New("niri: no enabled outputs")
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].Name < ms[j].Name })
	return ms, nil
}

// Position implements PositionSource: not available in Niri.
func (n *Niri) Position() (int, int, bool) { return 0, 0, false }

// Warp implements PositionSource.
func (n *Niri) Warp(int, int) error { return ErrUnsupported }
