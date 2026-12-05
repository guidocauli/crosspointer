// Package input is the platform abstraction of CrossPointer
// (Guido Cauli <guido.cauli@gmail.com>): reading the physical mouse, knowing
// where the cursor is, and injecting synthetic mouse events.
package input

import (
	"errors"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// Button identifies a mouse button.
type Button uint8

// Buttons.
const (
	Left Button = iota + 1
	Right
	Middle
	Back
	Forward
)

// Kind is the type of a captured event.
type Kind uint8

// Event kinds.
const (
	Motion Kind = iota + 1
	ButtonEvent
	Scroll
	KeyEvent
)

// Event is one captured mouse event, delivered only while the backend is grabbed.
type Event struct {
	Kind   Kind
	DX, DY int    // Motion: pixels; Scroll: 1/120 notch units (DX horizontal, DY vertical)
	Button Button // ButtonEvent
	Down   bool   // ButtonEvent, KeyEvent
	Key    uint16 // KeyEvent: physical key, Linux evdev code (see keys.go)
}

// ErrUnsupported is returned by operations a backend cannot perform.
var ErrUnsupported = errors.New("operation not supported by this input backend")

// Backend is implemented once per platform.
type Backend interface {
	// Name describes the backend, e.g. "x11" or "windows".
	Name() string
	// Monitors lists the local monitors in logical pixels.
	Monitors() ([]geom.Monitor, error)
	// Position returns the cursor position in local coordinates. ok is false when
	// the position cannot be determined; Estimated tells if it is derived rather
	// than read from the system.
	Position() (x, y int, ok bool)
	// Start begins capturing input; it must be called once before SetGrab.
	Start() error
	// SetGrab(true) makes the physical mouse stop acting on the local desktop and
	// start producing events on Events(); SetGrab(false) restores normal behavior.
	SetGrab(on bool) error
	// Events delivers captured events while grabbed.
	Events() <-chan Event

	// Warp moves the cursor to an absolute local position.
	Warp(x, y int) error
	// Move moves the cursor by a relative amount.
	Move(dx, dy int) error
	// Press presses or releases a button.
	Press(b Button, down bool) error
	// Wheel scrolls by 1/120 notch units.
	Wheel(dx, dy int) error

	// Close releases every resource and any grab.
	Close() error
}

// KeyboardProber is implemented by backends that can tell at start whether
// keyboard sharing will work (for instance a compositor without that feature).
type KeyboardProber interface {
	ProbeKeyboard() error
}

// Keyboard is implemented by backends that can share the keyboard. Keys are
// always physical keys named by their Linux evdev code, so the computer that
// receives them applies its own layout; the backends translate to and from
// their native codes.
//
// A backend may support only one direction: it returns ErrUnsupported from the
// other method (a Wayland client that can only inject, a source that can only
// capture).
type Keyboard interface {
	// Key presses or releases a physical key on this computer.
	Key(code uint16, down bool) error
	// SetKeyboardGrab(true) makes the physical keyboard stop acting on the local
	// desktop and deliver KeyEvent events on Events(); SetKeyboardGrab(false)
	// restores it. It is idempotent and independent of SetGrab.
	SetKeyboardGrab(on bool) error
}

// Activation reports that the cursor touched a barrier. By the time it is
// delivered the backend has already captured the mouse: its motion, buttons and
// wheel arrive on Events().
type Activation struct {
	X, Y int      // where the cursor touched the edge, in local coordinates
	Dir  geom.Dir // the edge that was touched
}

// EdgeBackend is implemented by backends that cannot poll the cursor but are
// told by the compositor when it touches a barrier (xdg-desktop-portal
// InputCapture, a compositor adapter that pushes edge events). The Source then
// has no polling loop: it declares the edges leading to connected computers with
// SetBarriers and reacts to Activations. SetGrab(true) after an activation only
// confirms the capture; SetGrab(false) releases the cursor back to the desktop
// at the position of the last activation.
type EdgeBackend interface {
	Backend
	// SetBarriers replaces the set of edges to watch.
	SetBarriers([]geom.Segment) error
	// Activations delivers barrier touches.
	Activations() <-chan Activation
}
