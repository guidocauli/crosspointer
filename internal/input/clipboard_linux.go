//go:build linux

package input

import (
	"fmt"
	"os"

	"github.com/guidocauli/crosspointer/internal/wlclip"
)

// wlClipboard adapts the Wayland data-control client.
type wlClipboard struct{ k *wlclip.Clipboard }

func (w wlClipboard) WatchClipboard(changed func()) error { return w.k.Watch(changed) }
func (w wlClipboard) ReadClipboard() (string, error)      { return w.k.Read() }
func (w wlClipboard) OfferClipboard(fetch func() (string, error)) error {
	return w.k.Offer(fetch)
}

func newSystemClipboard(be Backend) (Clipboard, func(), error) {
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		return nil, nil, fmt.Errorf("the %s input backend cannot reach it", be.Name())
	}
	k, err := wlclip.New()
	if err == nil {
		if p, ok := be.(*Portal); ok {
			p.EnableClipboard(false) // the compositor's protocol needs no portal session
		}
		return wlClipboard{k}, k.Close, nil
	}
	if p, ok := be.(*Portal); ok {
		if pc, ok := p.PortalClipboard(); ok {
			return pc, func() {}, nil
		}
	}
	return nil, nil, fmt.Errorf("%v; on GNOME and KDE it goes through the portal backend", err)
}
