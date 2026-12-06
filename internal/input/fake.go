package input

import (
	"errors"
	"fmt"
	"sync"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// Fake is an in-memory backend used by tests and by `crosspointerd --fake`.
type Fake struct {
	mu      sync.Mutex
	mons    []geom.Monitor
	x, y    int
	grabbed bool
	events  chan Event
	Log     []string // injected operations, in order
	pressed map[Button]bool
	closed  bool
	started bool
	starts  int
	GrabLog []bool

	kgrab   bool
	KeyGrab []bool          // history of SetKeyboardGrab calls
	keys    map[uint16]bool // keys held by injection

	clip      string                 // local clipboard text
	clipFetch func() (string, error) // set by OfferClipboard: the text is elsewhere
	clipWatch func()
	Offers    int // OfferClipboard calls
}

// NewFake creates a fake backend with the given monitors; the cursor starts at (0,0).
func NewFake(mons ...geom.Monitor) *Fake {
	return &Fake{mons: mons, events: make(chan Event, 1024), pressed: map[Button]bool{}, keys: map[uint16]bool{}}
}

// Name implements Backend.
func (f *Fake) Name() string { return "fake" }

// Monitors implements Backend.
func (f *Fake) Monitors() ([]geom.Monitor, error) { return f.mons, nil }

// Position implements Backend.
func (f *Fake) Position() (int, int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.x, f.y, true
}

// SetPosition moves the simulated cursor (as if the user moved the mouse).
func (f *Fake) SetPosition(x, y int) { f.mu.Lock(); f.x, f.y = x, y; f.mu.Unlock() }

// Start implements Backend.
func (f *Fake) Start() error {
	f.mu.Lock()
	f.started = true
	f.starts++
	f.mu.Unlock()
	return nil
}

// StartCount reports how many times Start was called.
func (f *Fake) StartCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.starts }

// SetGrab implements Backend.
func (f *Fake) SetGrab(on bool) error {
	f.mu.Lock()
	f.grabbed = on
	f.GrabLog = append(f.GrabLog, on)
	f.mu.Unlock()
	return nil
}

// Grabbed reports the current grab state.
func (f *Fake) Grabbed() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.grabbed }

// Events implements Backend.
func (f *Fake) Events() <-chan Event { return f.events }

// Emit simulates a physical event (delivered only while grabbed).
func (f *Fake) Emit(e Event) {
	f.mu.Lock()
	g := f.grabbed
	if e.Kind == KeyEvent {
		g = f.kgrab
	}
	f.mu.Unlock()
	if g {
		f.events <- e
	}
}

func (f *Fake) logf(format string, a ...any) {
	f.mu.Lock()
	f.Log = append(f.Log, fmt.Sprintf(format, a...))
	f.mu.Unlock()
}

// Warp implements Backend.
func (f *Fake) Warp(x, y int) error {
	f.mu.Lock()
	f.x, f.y = f.clamp(x, y)
	f.mu.Unlock()
	f.logf("warp %d %d", x, y)
	return nil
}

// Move implements Backend.
func (f *Fake) Move(dx, dy int) error {
	f.mu.Lock()
	f.x, f.y = f.clamp(f.x+dx, f.y+dy)
	f.mu.Unlock()
	f.logf("move %d %d", dx, dy)
	return nil
}

// Press implements Backend.
func (f *Fake) Press(b Button, down bool) error {
	f.mu.Lock()
	f.pressed[b] = down
	f.mu.Unlock()
	f.logf("button %d %v", b, down)
	return nil
}

// Wheel implements Backend.
func (f *Fake) Wheel(dx, dy int) error { f.logf("wheel %d %d", dx, dy); return nil }

// Close implements Backend.
func (f *Fake) Close() error { f.mu.Lock(); f.closed = true; f.mu.Unlock(); return nil }

// Entries returns a copy of the injection log.
func (f *Fake) Entries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Log...)
}

// Pressed reports whether a button is currently held by injection.
func (f *Fake) Pressed(b Button) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.pressed[b] }

// clamp keeps the cursor on the union of the monitors, like a real desktop does.
func (f *Fake) clamp(x, y int) (int, int) {
	var b geom.Rect
	for _, m := range f.mons {
		b = b.Union(m.Rect)
	}
	if b.W == 0 {
		return x, y
	}
	return min(max(x, b.X), b.X+b.W-1), min(max(y, b.Y), b.Y+b.H-1)
}

// FakeEdge is a Fake that behaves like an EdgeBackend: no position polling, the
// "compositor" (the test) calls Touch when the cursor reaches a barrier.
type FakeEdge struct {
	*Fake
	bmu      sync.Mutex
	barriers []geom.Segment
	act      chan Activation
	Releases []geom.Point // positions at which the capture was released
	last     geom.Point
}

// NewFakeEdge creates a FakeEdge.
func NewFakeEdge(mons ...geom.Monitor) *FakeEdge {
	return &FakeEdge{Fake: NewFake(mons...), act: make(chan Activation, 16)}
}

// Position implements Backend: unknown, a barrier backend is never polled.
func (f *FakeEdge) Position() (int, int, bool) { return 0, 0, false }

// SetBarriers implements EdgeBackend.
func (f *FakeEdge) SetBarriers(b []geom.Segment) error {
	f.bmu.Lock()
	f.barriers = append([]geom.Segment(nil), b...)
	f.bmu.Unlock()
	return nil
}

// Barriers returns the barriers currently installed.
func (f *FakeEdge) Barriers() []geom.Segment {
	f.bmu.Lock()
	defer f.bmu.Unlock()
	return append([]geom.Segment(nil), f.barriers...)
}

// Activations implements EdgeBackend.
func (f *FakeEdge) Activations() <-chan Activation { return f.act }

// SetGrab implements Backend; releasing records where the cursor goes back.
func (f *FakeEdge) SetGrab(on bool) error {
	if !on {
		f.bmu.Lock()
		if f.Fake.Grabbed() {
			f.Releases = append(f.Releases, f.last)
		}
		f.bmu.Unlock()
	}
	return f.Fake.SetGrab(on)
}

// Touch simulates the cursor touching a barrier: the mouse becomes captured and
// an activation is delivered.
func (f *FakeEdge) Touch(x, y int, d geom.Dir) {
	f.bmu.Lock()
	f.last = geom.Point{X: x, Y: y}
	f.bmu.Unlock()
	f.Fake.mu.Lock()
	f.Fake.grabbed = true
	f.Fake.mu.Unlock()
	f.act <- Activation{X: x, Y: y, Dir: d}
}

// Key implements Keyboard.
func (f *Fake) Key(code uint16, down bool) error {
	f.mu.Lock()
	if down {
		f.keys[code] = true
	} else {
		delete(f.keys, code)
	}
	f.mu.Unlock()
	f.logf("key %d %v", code, down)
	return nil
}

// SetKeyboardGrab implements Keyboard.
func (f *Fake) SetKeyboardGrab(on bool) error {
	f.mu.Lock()
	f.kgrab = on
	f.KeyGrab = append(f.KeyGrab, on)
	f.mu.Unlock()
	return nil
}

// KeyboardGrabbed reports the current keyboard grab state.
func (f *Fake) KeyboardGrabbed() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.kgrab }

// KeysHeld lists the keys currently held by injection.
func (f *Fake) KeysHeld() []uint16 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []uint16
	for k := range f.keys {
		out = append(out, k)
	}
	return out
}

// WatchClipboard implements Clipboard.
func (f *Fake) WatchClipboard(changed func()) error {
	f.mu.Lock()
	f.clipWatch = changed
	f.mu.Unlock()
	return nil
}

// ReadClipboard implements Clipboard (what an application pasting here gets,
// without going through the network: the local text).
func (f *Fake) ReadClipboard() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.clipFetch != nil {
		return "", errors.New("the clipboard holds a remote text")
	}
	return f.clip, nil
}

// OfferClipboard implements Clipboard.
func (f *Fake) OfferClipboard(fetch func() (string, error)) error {
	f.mu.Lock()
	f.clipFetch = fetch
	f.Offers++
	f.mu.Unlock()
	return nil
}

// Copy simulates an application copying text here.
func (f *Fake) Copy(text string) {
	f.mu.Lock()
	f.clip, f.clipFetch = text, nil
	w := f.clipWatch
	f.mu.Unlock()
	if w != nil {
		w()
	}
}

// Paste simulates an application pasting here: a remote text is fetched now.
func (f *Fake) Paste() (string, error) {
	f.mu.Lock()
	fetch, text := f.clipFetch, f.clip
	f.mu.Unlock()
	if fetch != nil {
		return fetch()
	}
	return text, nil
}

// OfferCount returns how many times OfferClipboard was called.
func (f *Fake) OfferCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Offers
}
