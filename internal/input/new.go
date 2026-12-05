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
}
