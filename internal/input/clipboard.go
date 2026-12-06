package input

// Clipboard is implemented by the backends that reach the system clipboard
// (text) (Guido Cauli <guido.cauli@gmail.com>). The text moves only when an
// application pastes: OfferClipboard makes this computer the owner of the
// clipboard without the data, and the data is fetched at the paste.
type Clipboard interface {
	// WatchClipboard calls changed (on any goroutine) whenever a local
	// application copies something. The changes made by OfferClipboard are not
	// reported. It is called once.
	WatchClipboard(changed func()) error
	// ReadClipboard returns the text of the local clipboard.
	ReadClipboard() (string, error)
	// OfferClipboard makes the local clipboard hold a text from another
	// computer: fetch is called (on any goroutine, it may block a couple of
	// seconds) when an application pastes it.
	OfferClipboard(fetch func() (string, error)) error
}

// NewClipboard returns the clipboard of this desktop: the backend's own when
// it has one, otherwise (Linux Wayland) the compositor's data-control
// protocol. The second result, when not nil, is to be closed at the end.
func NewClipboard(be Backend) (Clipboard, func(), error) {
	if cb, ok := be.(Clipboard); ok {
		return cb, func() {}, nil
	}
	return newSystemClipboard(be)
}
