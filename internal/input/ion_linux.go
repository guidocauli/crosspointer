//go:build linux

package input

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// ION is the native adapter for ION, the Core:WM compositor. The compositor is
// the only component that sees and moves the pointer, so everything goes through
// its IPC socket ("share-*" commands): exact cursor position, absolute warp,
// synthetic input, and a grab that diverts the physical mouse to an event
// stream. No /dev/input or /dev/uinput permissions are needed.
type ION struct {
	sock string

	mu      sync.Mutex // serializes requests on c
	c       net.Conn
	rd      *bufio.Reader
	ev      chan Event
	sm      sync.Mutex
	strm    net.Conn
	live    bool        // the event stream is connected
	grabbed atomic.Bool // this backend asked for the grab
	kgrab   atomic.Bool // ... and for the keyboard grab

	pm     sync.Mutex
	px, py int
	pAt    time.Time // when px,py were learned
	done   chan struct{}
	once   sync.Once
}

// DetectION returns the adapter when an ION compositor answers on its socket.
// Any ION in the runtime directory will do.
func DetectION() *ION { return detectION(false) }

// DetectIONSession is stricter, for automatic selection: only the ION this
// session runs in (COREWM_SOCK, or the socket named after WAYLAND_DISPLAY), so a
// program on another desktop never grabs the mouse of a compositor next to it.
func DetectIONSession() *ION { return detectION(true) }

func detectION(session bool) *ION {
	var cands []string
	if s := os.Getenv("COREWM_SOCK"); s != "" {
		cands = append(cands, s)
	}
	if rt, wd := os.Getenv("XDG_RUNTIME_DIR"), os.Getenv("WAYLAND_DISPLAY"); rt != "" {
		if session {
			if wd != "" {
				cands = append(cands, filepath.Join(rt, "corewm-"+wd+".sock"))
			}
		} else {
			m, _ := filepath.Glob(filepath.Join(rt, "corewm-*.sock"))
			cands = append(cands, m...)
		}
	}
	for _, p := range cands {
		i := &ION{sock: p, ev: make(chan Event, 256), done: make(chan struct{})}
		var v struct {
			Program string `json:"program"`
		}
		if i.call(map[string]any{"cmd": "version"}, &v) == nil && v.Program == "corewm-ion" {
			return i
		}
		i.Close()
	}
	return nil
}

// Name implements Backend.
func (i *ION) Name() string { return "ion" }

func (i *ION) dial() (net.Conn, error) { return net.DialTimeout("unix", i.sock, time.Second) }

// call sends one request and decodes the response into out.
func (i *ION) call(req map[string]any, out any) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if i.c == nil {
			c, err := i.dial()
			if err != nil {
				return err
			}
			i.c, i.rd = c, bufio.NewReader(c)
		}
		_ = i.c.SetDeadline(time.Now().Add(2 * time.Second))
		b, _ := json.Marshal(req)
		if _, err := i.c.Write(append(b, '\n')); err == nil {
			line, err := i.rd.ReadBytes('\n')
			if err == nil {
				var base struct {
					OK    bool   `json:"ok"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal(line, &base); err != nil {
					return err
				}
				if !base.OK {
					return fmt.Errorf("ion: %s", base.Error)
				}
				if out != nil {
					return json.Unmarshal(line, out)
				}
				return nil
			}
		}
		// the compositor closed the connection (restart): reconnect once
		i.c.Close()
		i.c, i.rd = nil, nil
	}
	return errors.New("ion: no answer from the compositor")
}

// Monitors implements Backend.
func (i *ION) Monitors() ([]geom.Monitor, error) {
	var r struct {
		Monitor struct {
			List []struct {
				Name     string  `json:"name"`
				Active   bool    `json:"active"`
				Logical  [2]int  `json:"logical"`
				Position [2]int  `json:"position"`
				Scale    float64 `json:"scale"`
			} `json:"list"`
		} `json:"monitor"`
	}
	if err := i.call(map[string]any{"cmd": "outputs"}, &r); err != nil {
		return nil, err
	}
	var out []geom.Monitor
	for _, m := range r.Monitor.List {
		if !m.Active || m.Logical[0] <= 0 || m.Logical[1] <= 0 {
			continue
		}
		s := m.Scale
		if s <= 0 {
			s = 1
		}
		out = append(out, geom.Monitor{Name: m.Name, Scale: s,
			Rect: geom.Rect{X: m.Position[0], Y: m.Position[1], W: m.Logical[0], H: m.Logical[1]}})
	}
	if len(out) == 0 {
		return nil, errors.New("ion: no active monitors")
	}
	return out, nil
}

// Position implements Backend: the compositor knows the exact position.
func (i *ION) Position() (int, int, bool) {
	// right after a motion or a warp the compositor already told where the
	// cursor went: no second round trip (it answers once per frame)
	i.pm.Lock()
	if time.Since(i.pAt) < 40*time.Millisecond {
		x, y := i.px, i.py
		i.pm.Unlock()
		return x, y, true
	}
	i.pm.Unlock()
	var r struct{ X, Y float64 }
	if i.call(map[string]any{"cmd": "share-cursor"}, &r) != nil {
		return 0, 0, false
	}
	return int(r.X), int(r.Y), true
}

// Start implements Backend: opens the event stream.
func (i *ION) Start() error { return i.connectStream() }

func (i *ION) connectStream() error {
	i.sm.Lock()
	defer i.sm.Unlock()
	if i.live {
		return nil
	}
	c, err := i.dial()
	if err != nil {
		return err
	}
	rd := bufio.NewReader(c)
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write([]byte(`{"cmd":"share-stream"}` + "\n")); err != nil {
		c.Close()
		return err
	}
	line, err := rd.ReadBytes('\n')
	if err != nil {
		c.Close()
		return err
	}
	var ack struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if json.Unmarshal(line, &ack) != nil || !ack.OK {
		c.Close()
		return fmt.Errorf("ion: this compositor does not support mouse sharing (%s): rebuild Core:WM with the ion-condivisione-mouse patch", ack.Error)
	}
	_ = c.SetDeadline(time.Time{})
	i.strm, i.live = c, true
	go func() {
		defer func() {
			i.sm.Lock()
			if i.strm == c {
				i.live = false
			}
			i.sm.Unlock()
			c.Close()
		}()
		for {
			line, err := rd.ReadBytes('\n')
			if err != nil {
				return
			}
			var e struct {
				Event  string  `json:"event"`
				DX     float64 `json:"dx"`
				DY     float64 `json:"dy"`
				Button int     `json:"button"`
				Code   int     `json:"code"`
				Down   bool    `json:"down"`
			}
			if json.Unmarshal(line, &e) != nil {
				continue
			}
			var ev Event
			switch e.Event {
			case "motion":
				ev = Event{Kind: Motion, DX: int(e.DX), DY: int(e.DY)}
				if ev.DX == 0 && ev.DY == 0 {
					// sub-pixel motion: keep the direction instead of losing it
					ev.DX, ev.DY = sign(e.DX), sign(e.DY)
				}
			case "button":
				b, ok := fromEvdevButton(e.Button)
				if !ok {
					continue
				}
				ev = Event{Kind: ButtonEvent, Button: b, Down: e.Down}
			case "axis":
				ev = Event{Kind: Scroll, DX: int(e.DX), DY: int(e.DY)}
			case "key":
				if e.Code <= 0 || e.Code > 247 {
					continue
				}
				ev = Event{Kind: KeyEvent, Key: uint16(e.Code), Down: e.Down}
			default:
				continue
			}
			select {
			case i.ev <- ev:
			case <-i.done:
				return
			}
		}
	}()
	return nil
}

func sign(f float64) int {
	switch {
	case f > 0:
		return 1
	case f < 0:
		return -1
	}
	return 0
}

// SetGrab implements Backend. The grab lives only as long as the stream, so a
// crash of the daemon gives the mouse back to the desktop.
func (i *ION) SetGrab(on bool) error {
	if on {
		if err := i.connectStream(); err != nil {
			return err
		}
	}
	err := i.call(map[string]any{"cmd": "share-grab", "on": on}, nil)
	if err == nil {
		i.grabbed.Store(on)
	}
	return err
}

// SetKeyboardGrab implements Keyboard: like the mouse grab it lives as long as
// the stream, so a crash of the daemon gives the keyboard back to the desktop.
func (i *ION) SetKeyboardGrab(on bool) error {
	if on {
		if err := i.connectStream(); err != nil {
			return err
		}
	}
	err := i.call(map[string]any{"cmd": "share-keys", "on": on}, nil)
	if err == nil {
		i.kgrab.Store(on)
	} else if on {
		return fmt.Errorf("%w (does this Core:WM have the keyboard part of the ion-condivisione-mouse patch?)", err)
	}
	return err
}

// Key implements Keyboard: the compositor treats it like a physical key
// (shortcuts, the lock screen, the focused window).
func (i *ION) Key(code uint16, down bool) error {
	return i.call(map[string]any{"cmd": "share-key", "code": code, "down": down}, nil)
}

// Events implements Backend.
func (i *ION) Events() <-chan Event { return i.ev }

// Warp implements Backend.
func (i *ION) Warp(x, y int) error {
	var r struct{ X, Y float64 }
	return i.placed(&r, i.call(map[string]any{"cmd": "share-warp", "x": x, "y": y}, &r))
}

// Move implements Backend.
func (i *ION) Move(dx, dy int) error {
	var r struct{ X, Y float64 }
	return i.placed(&r, i.call(map[string]any{"cmd": "share-motion", "dx": dx, "dy": dy}, &r))
}

// placed remembers the cursor position the compositor answered with.
func (i *ION) placed(r *struct{ X, Y float64 }, err error) error {
	i.pm.Lock()
	if err == nil {
		i.px, i.py, i.pAt = int(r.X), int(r.Y), time.Now()
	} else {
		i.pAt = time.Time{}
	}
	i.pm.Unlock()
	return err
}

// Press implements Backend.
func (i *ION) Press(b Button, down bool) error {
	code, ok := toEvdevButton(b)
	if !ok {
		return ErrUnsupported
	}
	return i.call(map[string]any{"cmd": "share-button", "button": code, "down": down}, nil)
}

// Wheel implements Backend.
func (i *ION) Wheel(dx, dy int) error {
	return i.call(map[string]any{"cmd": "share-axis", "dx": dx, "dy": dy}, nil)
}

// Close implements Backend.
func (i *ION) Close() error {
	i.once.Do(func() {
		close(i.done)
		if i.grabbed.Load() { // never release a grab that belongs to another daemon
			_ = i.call(map[string]any{"cmd": "share-grab", "on": false}, nil)
		}
		if i.kgrab.Load() {
			_ = i.call(map[string]any{"cmd": "share-keys", "on": false}, nil)
		}
		i.sm.Lock()
		if i.strm != nil {
			i.strm.Close()
		}
		i.sm.Unlock()
		i.mu.Lock()
		if i.c != nil {
			i.c.Close()
		}
		i.mu.Unlock()
	})
	return nil
}

func toEvdevButton(b Button) (int, bool) {
	switch b {
	case Left:
		return 272, true
	case Right:
		return 273, true
	case Middle:
		return 274, true
	case Back:
		return 275, true
	case Forward:
		return 276, true
	}
	return 0, false
}

func fromEvdevButton(c int) (Button, bool) {
	switch c {
	case 272:
		return Left, true
	case 273:
		return Right, true
	case 274:
		return Middle, true
	case 275, 278: // BTN_SIDE, BTN_BACK
		return Back, true
	case 276, 277: // BTN_EXTRA, BTN_FORWARD
		return Forward, true
	}
	return 0, false
}

// ProbeKeyboard implements KeyboardProber: a Core:WM built without the keyboard
// part of the patch answers "unknown command" to share-keys.
func (i *ION) ProbeKeyboard() error {
	err := i.call(map[string]any{"cmd": "share-keys", "on": false}, nil)
	if err != nil && strings.Contains(err.Error(), "unknown command") {
		return fmt.Errorf("this Core:WM cannot share the keyboard: rebuild it with the current ion-condivisione-mouse.patch (share-keys / share-key)")
	}
	return err
}
