//go:build darwin

package input

/*
#cgo LDFLAGS: -framework AppKit
#include <stdlib.h>
long cp_clip_count(void);
char *cp_clip_read(void);
long cp_clip_offer(unsigned long gen);
*/
import "C"

import (
	"errors"
	"sync"
	"time"
	"unsafe"
)

// The macOS pasteboard has no change notification: its change count is
// polled. A remote text is promised with a data provider (clip_darwin.m).

type darwinOffer struct {
	gen   uint64
	fetch func() (string, error)
	once  sync.Mutex
	done  bool
	text  string
}

func (o *darwinOffer) get() (string, error) {
	o.once.Lock()
	defer o.once.Unlock()
	if o.done {
		return o.text, nil
	}
	t, err := o.fetch()
	if err != nil {
		return "", err
	}
	o.text, o.done = t, true
	return t, nil
}

var darwinClip struct {
	mu      sync.Mutex
	gen     uint64
	offer   *darwinOffer
	ownedAt int64 // change count right after our offer
}

//export cpClipFetch
func cpClipFetch(gen C.ulong) *C.char {
	darwinClip.mu.Lock()
	o := darwinClip.offer
	darwinClip.mu.Unlock()
	if o == nil || o.gen != uint64(gen) {
		return nil
	}
	text, err := o.get()
	if err != nil {
		return nil
	}
	return C.CString(text)
}

func darwinOwned() bool {
	darwinClip.mu.Lock()
	defer darwinClip.mu.Unlock()
	return darwinClip.offer != nil && int64(C.cp_clip_count()) == darwinClip.ownedAt
}

// WatchClipboard implements Clipboard.
func (d *Darwin) WatchClipboard(changed func()) error {
	go func() {
		last := int64(C.cp_clip_count())
		t := time.NewTicker(300 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-d.closed:
				return
			case <-t.C:
			}
			n := int64(C.cp_clip_count())
			if n == last {
				continue
			}
			last = n
			darwinClip.mu.Lock()
			ours := darwinClip.offer != nil && n == darwinClip.ownedAt
			darwinClip.mu.Unlock()
			if !ours {
				changed()
			}
		}
	}()
	return nil
}

// ReadClipboard implements Clipboard.
func (d *Darwin) ReadClipboard() (string, error) {
	if darwinOwned() {
		return "", errors.New("the clipboard holds a remote text")
	}
	s := C.cp_clip_read()
	if s == nil {
		return "", errors.New("the clipboard holds no text")
	}
	defer C.free(unsafe.Pointer(s))
	return C.GoString(s), nil
}

// OfferClipboard implements Clipboard.
func (d *Darwin) OfferClipboard(fetch func() (string, error)) error {
	darwinClip.mu.Lock()
	darwinClip.gen++
	o := &darwinOffer{gen: darwinClip.gen, fetch: fetch}
	darwinClip.offer = o
	darwinClip.ownedAt = -1
	darwinClip.mu.Unlock()
	// Without the lock: a provider asked at once must find the offer.
	n := int64(C.cp_clip_offer(C.ulong(o.gen)))
	darwinClip.mu.Lock()
	defer darwinClip.mu.Unlock()
	if darwinClip.offer != o {
		return nil // a newer offer replaced it meanwhile
	}
	if n < 0 {
		darwinClip.offer = nil
		return errors.New("clipboard: the pasteboard refused the text")
	}
	darwinClip.ownedAt = n
	return nil
}
