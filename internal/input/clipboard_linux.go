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
	if err != nil {
		return nil, nil, fmt.Errorf("%v (GNOME has no such protocol: support through the portal will come later)", err)
	}
	return wlClipboard{k}, k.Close, nil
}
