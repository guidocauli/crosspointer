//go:build linux

package input

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// X11 is the backend for X.org sessions. The cursor position is read exactly,
// the mouse is captured with an active pointer grab, and events are injected
// with the XTEST extension.
type X11 struct {
	x      *xgb.Conn
	root   xproto.Window
	scrW   int
	scrH   int
	blank  xproto.Cursor
	events chan Event

	mu       sync.Mutex
	grabbed  bool
	kgrab    bool          // keyboard captured
	keysDown map[byte]bool // X keycodes seen down while captured (auto-repeat filter)
	last     [2]int        // last pointer position seen while grabbed
	center   [2]int
	expectWp bool
	wheelX   int
	wheelY   int
	done     chan struct{}

	display string // $DISPLAY when opened: the clipboard connection uses it too
	clipMu  sync.Mutex
	cb      *x11Clip // clipboard connection, opened at first use
}

// NewX11 connects to the X server named by $DISPLAY.
func NewX11() (*X11, error) {
	display := os.Getenv("DISPLAY")
	c, err := xgb.NewConnDisplay(display)
	if err != nil {
		return nil, fmt.Errorf("x11: %w", err)
	}
	if err := xtest.Init(c); err != nil {
		c.Close()
		return nil, fmt.Errorf("x11: XTEST extension unavailable: %w", err)
	}
	_ = randr.Init(c) // optional
	scr := xproto.Setup(c).DefaultScreen(c)
	b := &X11{
		x: c, display: display, root: scr.Root, scrW: int(scr.WidthInPixels), scrH: int(scr.HeightInPixels),
		events: make(chan Event, 1024), done: make(chan struct{}), keysDown: map[byte]bool{},
	}
	b.center = [2]int{b.scrW / 2, b.scrH / 2}
	if b.blank, err = b.makeBlankCursor(); err != nil {
		c.Close()
		return nil, err
	}
	return b, nil
}

func (b *X11) makeBlankCursor() (xproto.Cursor, error) {
	pm, err := xproto.NewPixmapId(b.x)
	if err != nil {
		return 0, err
	}
	gc, err := xproto.NewGcontextId(b.x)
	if err != nil {
		return 0, err
	}
	cur, err := xproto.NewCursorId(b.x)
	if err != nil {
		return 0, err
	}
	if err := xproto.CreatePixmapChecked(b.x, 1, pm, xproto.Drawable(b.root), 1, 1).Check(); err != nil {
		return 0, err
	}
	xproto.CreateGC(b.x, gc, xproto.Drawable(pm), xproto.GcForeground, []uint32{0})
	xproto.PolyFillRectangle(b.x, xproto.Drawable(pm), gc, []xproto.Rectangle{{X: 0, Y: 0, Width: 1, Height: 1}})
	if err := xproto.CreateCursorChecked(b.x, cur, pm, pm, 0, 0, 0, 0, 0, 0, 0, 0).Check(); err != nil {
		return 0, err
	}
	xproto.FreeGC(b.x, gc)
	xproto.FreePixmap(b.x, pm)
	return cur, nil
}

// Name implements Backend.
func (b *X11) Name() string { return "x11" }

// Monitors implements Backend.
func (b *X11) Monitors() ([]geom.Monitor, error) {
	var out []geom.Monitor
	if res, err := randr.GetScreenResourcesCurrent(b.x, b.root).Reply(); err == nil {
		for _, crtc := range res.Crtcs {
			info, err := randr.GetCrtcInfo(b.x, crtc, res.ConfigTimestamp).Reply()
			if err != nil || info.Width == 0 || info.Height == 0 {
				continue
			}
			out = append(out, geom.Monitor{
				Name:  fmt.Sprintf("crtc-%d", crtc),
				Rect:  geom.Rect{X: int(info.X), Y: int(info.Y), W: int(info.Width), H: int(info.Height)},
				Scale: 1,
			})
		}
	}
	if len(out) == 0 {
		out = []geom.Monitor{{Name: "screen", Rect: geom.Rect{W: b.scrW, H: b.scrH}, Scale: 1}}
	}
	return out, nil
}

// Position implements Backend.
func (b *X11) Position() (int, int, bool) {
	r, err := xproto.QueryPointer(b.x, b.root).Reply()
	if err != nil {
		return 0, 0, false
	}
	return int(r.RootX), int(r.RootY), true
}

// Start implements Backend.
func (b *X11) Start() error {
	go b.loop()
	return nil
}

func (b *X11) loop() {
	for {
		ev, err := b.x.WaitForEvent()
		if ev == nil && err == nil {
			close(b.done)
			return
		}
		if ev == nil {
			continue
		}
		b.mu.Lock()
		switch e := ev.(type) {
		case xproto.KeyPressEvent:
			b.key(e.Detail, true)
			b.mu.Unlock()
			continue
		case xproto.KeyReleaseEvent:
			b.key(e.Detail, false)
			b.mu.Unlock()
			continue
		}
		if !b.grabbed {
			b.mu.Unlock()
			continue
		}
		switch e := ev.(type) {
		case xproto.MotionNotifyEvent:
			x, y := int(e.RootX), int(e.RootY)
			if b.expectWp && x == b.center[0] && y == b.center[1] {
				b.expectWp = false
				b.last = b.center
				break
			}
			dx, dy := x-b.last[0], y-b.last[1]
			b.last = [2]int{x, y}
			if dx != 0 || dy != 0 {
				b.send(Event{Kind: Motion, DX: dx, DY: dy})
			}
			if abs(x-b.center[0]) > 200 || abs(y-b.center[1]) > 200 {
				b.expectWp = true
				xproto.WarpPointer(b.x, xproto.WindowNone, b.root, 0, 0, 0, 0, int16(b.center[0]), int16(b.center[1]))
			}
		case xproto.ButtonPressEvent:
			b.button(e.Detail, true)
		case xproto.ButtonReleaseEvent:
			b.button(e.Detail, false)
		}
		b.mu.Unlock()
	}
}

// key forwards a captured key. While a key stays held the X server repeats it
// as release+press pairs: a release of a key that is still physically down, and
// a press of a key already down, are repeats and are dropped (the computer that
// receives the key repeats it by itself).
func (b *X11) key(detail xproto.Keycode, down bool) {
	if !b.kgrab || detail < 9 {
		return
	}
	d := byte(detail)
	if down {
		if b.keysDown[d] {
			return
		}
		b.keysDown[d] = true
	} else {
		if !b.keysDown[d] {
			return
		}
		if r, err := xproto.QueryKeymap(b.x).Reply(); err == nil && len(r.Keys) == 32 && r.Keys[d/8]&(1<<(d%8)) != 0 {
			return // still held: auto-repeat
		}
		delete(b.keysDown, d)
	}
	b.send(Event{Kind: KeyEvent, Key: uint16(d) - 8, Down: down})
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func (b *X11) send(e Event) {
	select {
	case b.events <- e:
	default: // consumer too slow: drop rather than block the X event loop
	}
}

func (b *X11) button(d xproto.Button, down bool) {
	switch d {
	case 1:
		b.send(Event{Kind: ButtonEvent, Button: Left, Down: down})
	case 2:
		b.send(Event{Kind: ButtonEvent, Button: Middle, Down: down})
	case 3:
		b.send(Event{Kind: ButtonEvent, Button: Right, Down: down})
	case 8:
		b.send(Event{Kind: ButtonEvent, Button: Back, Down: down})
	case 9:
		b.send(Event{Kind: ButtonEvent, Button: Forward, Down: down})
	case 4, 5, 6, 7:
		if !down {
			return
		}
		switch d {
		case 4:
			b.send(Event{Kind: Scroll, DY: 120})
		case 5:
			b.send(Event{Kind: Scroll, DY: -120})
		case 6:
			b.send(Event{Kind: Scroll, DX: -120})
		case 7:
			b.send(Event{Kind: Scroll, DX: 120})
		}
	}
}

// SetGrab implements Backend.
func (b *X11) SetGrab(on bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if on == b.grabbed {
		return nil
	}
	if !on {
		xproto.UngrabPointer(b.x, xproto.TimeCurrentTime)
		b.grabbed = false
		b.x.Sync()
		return nil
	}
	mask := uint16(xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion)
	var status byte = 1
	for i := 0; i < 20; i++ { // a menu may hold the pointer for a moment
		r, err := xproto.GrabPointer(b.x, false, b.root, mask, xproto.GrabModeAsync, xproto.GrabModeAsync,
			xproto.WindowNone, b.blank, xproto.TimeCurrentTime).Reply()
		if err != nil {
			return err
		}
		status = r.Status
		if status == xproto.GrabStatusSuccess {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status != xproto.GrabStatusSuccess {
		return errors.New("x11: could not grab the pointer")
	}
	b.grabbed = true
	b.last = b.center
	b.expectWp = true
	xproto.WarpPointer(b.x, xproto.WindowNone, b.root, 0, 0, 0, 0, int16(b.center[0]), int16(b.center[1]))
	b.x.Sync()
	return nil
}

// SetKeyboardGrab implements Keyboard: an active keyboard grab on the root
// window sends every key to this program instead of the focused window.
func (b *X11) SetKeyboardGrab(on bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if on == b.kgrab {
		return nil
	}
	if !on {
		xproto.UngrabKeyboard(b.x, xproto.TimeCurrentTime)
		b.kgrab = false
		b.keysDown = map[byte]bool{}
		b.x.Sync()
		return nil
	}
	var status byte = 1
	for i := 0; i < 20; i++ { // a menu may hold the keyboard for a moment
		r, err := xproto.GrabKeyboard(b.x, false, b.root, xproto.TimeCurrentTime, xproto.GrabModeAsync, xproto.GrabModeAsync).Reply()
		if err != nil {
			return err
		}
		status = r.Status
		if status == xproto.GrabStatusSuccess {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status != xproto.GrabStatusSuccess {
		return errors.New("x11: could not grab the keyboard")
	}
	b.kgrab = true
	b.keysDown = map[byte]bool{}
	return nil
}

// Key implements Keyboard through XTEST (X keycode = evdev code + 8).
func (b *X11) Key(code uint16, down bool) error {
	if code == 0 || code > 247 {
		return ErrUnsupported
	}
	typ := byte(xproto.KeyRelease)
	if down {
		typ = xproto.KeyPress
	}
	b.fake(typ, byte(code)+8, 0, 0)
	b.x.Sync()
	return nil
}

// Events implements Backend.
func (b *X11) Events() <-chan Event { return b.events }

func (b *X11) fake(typ byte, detail byte, x, y int) {
	xtest.FakeInput(b.x, typ, detail, 0, b.root, int16(x), int16(y), 0)
}

// Warp implements Backend.
func (b *X11) Warp(x, y int) error {
	xproto.WarpPointer(b.x, xproto.WindowNone, b.root, 0, 0, 0, 0, int16(x), int16(y))
	b.x.Sync()
	return nil
}

// Move implements Backend. It uses absolute positioning so the local pointer
// acceleration is not applied a second time to already accelerated deltas.
func (b *X11) Move(dx, dy int) error {
	x, y, ok := b.Position()
	if !ok {
		return errors.New("x11: pointer position unavailable")
	}
	x = min(max(x+dx, 0), b.scrW-1)
	y = min(max(y+dy, 0), b.scrH-1)
	b.fake(xproto.MotionNotify, 0, x, y)
	return nil
}

func xButton(bt Button) byte {
	switch bt {
	case Left:
		return 1
	case Middle:
		return 2
	case Right:
		return 3
	case Back:
		return 8
	case Forward:
		return 9
	}
	return 0
}

// Press implements Backend.
func (b *X11) Press(bt Button, down bool) error {
	d := xButton(bt)
	if d == 0 {
		return ErrUnsupported
	}
	typ := byte(xproto.ButtonRelease)
	if down {
		typ = xproto.ButtonPress
	}
	b.fake(typ, d, 0, 0)
	return nil
}

// Wheel implements Backend.
func (b *X11) Wheel(dx, dy int) error {
	b.mu.Lock()
	b.wheelX += dx
	b.wheelY += dy
	cx, cy := b.wheelX/120, b.wheelY/120
	b.wheelX -= cx * 120
	b.wheelY -= cy * 120
	b.mu.Unlock()
	click := func(btn byte, n int) {
		for ; n > 0; n-- {
			b.fake(xproto.ButtonPress, btn, 0, 0)
			b.fake(xproto.ButtonRelease, btn, 0, 0)
		}
	}
	if cy > 0 {
		click(4, cy)
	} else {
		click(5, -cy)
	}
	if cx > 0 {
		click(7, cx)
	} else {
		click(6, -cx)
	}
	return nil
}

// Close implements Backend.
func (b *X11) Close() error {
	_ = b.SetGrab(false)
	_ = b.SetKeyboardGrab(false)
	b.clipMu.Lock()
	if b.cb != nil {
		b.cb.close()
		b.cb = nil
	}
	b.clipMu.Unlock()
	b.x.Close()
	return nil
}
