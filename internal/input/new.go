package input

import "github.com/guidocauli/crosspointer/internal/geom"

// Options selects and tunes the backend created by New.
type Options struct {
	// Backend forces a backend: "", "auto", "x11", "evdev", "ion" or "portal" (Linux only).
	Backend string
	// Monitors is used when the platform cannot list monitors itself
	// (Wayland compositors without a native adapter).
	Monitors []geom.Monitor
	// Role is "source" or "client"; backends that depend on it (portal) use it.
	Role string
	// Keyboard asks the backend to take part in keyboard sharing: a source
	// captures keys, a client accepts them. Only the portal backend needs to know
	// in advance (its consent dialog and capture session depend on it).
	Keyboard bool
	// Clipboard: the clipboard will be shared (the portal asks for it when
	// it creates its session).
	Clipboard bool
}
