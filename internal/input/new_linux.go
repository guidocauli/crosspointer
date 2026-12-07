//go:build linux

package input

import (
	"fmt"
	"os"
)

// New creates the best backend for the running session.
func New(o Options) (Backend, error) {
	switch o.Backend {
	case "x11":
		return NewX11()
	case "ion":
		if i := DetectION(); i != nil {
			return i, nil
		}
		return nil, fmt.Errorf("ion: no ION compositor found (COREWM_SOCK)")
	case "evdev":
		return newEvdev(o)
	case "portal":
		return newPortal(o), nil
	case "", "auto":
		if i := DetectIONSession(); i != nil {
			return i, nil
		}
		if DetectPortal() {
			return newPortal(o), nil
		}
		if os.Getenv("WAYLAND_DISPLAY") == "" && os.Getenv("DISPLAY") != "" {
			return NewX11()
		}
		return newEvdev(o)
	}
	return nil, fmt.Errorf("unknown backend %q", o.Backend)
}

func newEvdev(o Options) (Backend, error) {
	var src PositionSource
	if h := DetectHyprland(); h != nil {
		src = h
	} else if sw := DetectSway(); sw != nil {
		src = sw
	} else if n := DetectNiri(); n != nil {
		src = n
	}
	e, err := NewEvdev(src, o.Monitors)
	if err != nil {
		return nil, err
	}
	e.EnableKeyboard(o.Keyboard && o.Role == "client")
	return e, nil
}

func portalRole(o Options) string {
	if o.Role == "source" {
		return "source"
	}
	return "client"
}

func newPortal(o Options) *Portal {
	p := NewPortal(portalRole(o), o.Monitors)
	p.EnableKeyboard(o.Keyboard)
	p.EnableClipboard(o.Clipboard)
	return p
}
