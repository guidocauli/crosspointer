//go:build linux

package input

import (
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
)

// x11Clip reaches the CLIPBOARD selection of an X server on a connection of
// its own, so that the input loop and the clipboard never wait for each other.
// The text of another computer is offered lazily: this program owns the
// selection and fetches the text only when an application asks for it.
type x11Clip struct {
	x   *xgb.Conn
	win xproto.Window

	clipboard, utf8, targets, text, incr, prop, stamp xproto.Atom

	maxChunk int

	mu      sync.Mutex
	watch   func()
	offer   *x11Offer // what this program promises, nil when it does not own the selection
	subs    map[propKey]chan xproto.PropertyNotifyEvent
	selDone chan xproto.SelectionNotifyEvent // answer to our ConvertSelection

	readMu sync.Mutex // one read at a time
}

type propKey struct {
	win  xproto.Window
	atom xproto.Atom
}

// x11Offer is a promise of a remote text; the text is fetched once and then
// kept, since a new copy anywhere makes a new offer.
type x11Offer struct {
	fetch func() (string, error)
	time  xproto.Timestamp

	once sync.Mutex
	done bool
	text string
}

func (o *x11Offer) get() (string, error) {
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

func newX11Clip(display string) (*x11Clip, error) {
	c, err := xgb.NewConnDisplay(display)
	if err != nil {
		return nil, fmt.Errorf("x11 clipboard: %w", err)
	}
	k := &x11Clip{x: c, subs: map[propKey]chan xproto.PropertyNotifyEvent{}}
	fail := func(err error) (*x11Clip, error) {
		c.Close()
		return nil, fmt.Errorf("x11 clipboard: %w", err)
	}
	if err := xfixes.Init(c); err != nil {
		return fail(fmt.Errorf("XFIXES extension unavailable: %w", err))
	}
	if _, err := xfixes.QueryVersion(c, 5, 0).Reply(); err != nil {
		return fail(err)
	}
	setup := xproto.Setup(c)
	scr := setup.DefaultScreen(c)
	// Chunks well under the largest request the server accepts.
	k.maxChunk = int(setup.MaximumRequestLength)*4 - 1024
	if k.maxChunk > 256<<10 {
		k.maxChunk = 256 << 10
	}
	if k.maxChunk < 4096 {
		k.maxChunk = 4096
	}
	for _, a := range []struct {
		p    *xproto.Atom
		name string
	}{
		{&k.clipboard, "CLIPBOARD"}, {&k.utf8, "UTF8_STRING"}, {&k.targets, "TARGETS"},
		{&k.text, "TEXT"}, {&k.incr, "INCR"}, {&k.prop, "CROSSPOINTER_CLIP"}, {&k.stamp, "CROSSPOINTER_TIME"},
	} {
		r, err := xproto.InternAtom(c, false, uint16(len(a.name)), a.name).Reply()
		if err != nil {
			return fail(err)
		}
		*a.p = r.Atom
	}
	if k.win, err = xproto.NewWindowId(c); err != nil {
		return fail(err)
	}
	err = xproto.CreateWindowChecked(c, 0, k.win, scr.Root, -10, -10, 1, 1, 0,
		xproto.WindowClassInputOnly, scr.RootVisual,
		xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange}).Check()
	if err != nil {
		return fail(err)
	}
	go k.loop()
	return k, nil
}

func (k *x11Clip) close() { k.x.Close() }

// loop dispatches the events of the clipboard connection.
func (k *x11Clip) loop() {
	for {
		ev, err := k.x.WaitForEvent()
		if ev == nil && err == nil {
			return // connection closed
		}
		if err != nil {
			continue
		}
		switch e := ev.(type) {
		case xfixes.SelectionNotifyEvent:
			if e.Selection != k.clipboard || e.Owner == k.win || e.Owner == 0 {
				continue
			}
			k.mu.Lock()
			w := k.watch
			k.mu.Unlock()
			if w != nil {
				w()
			}
		case xproto.SelectionNotifyEvent:
			k.mu.Lock()
			ch := k.selDone
			k.mu.Unlock()
			if ch != nil {
				select {
				case ch <- e:
				default:
				}
			}
		case xproto.SelectionRequestEvent:
			k.mu.Lock()
			o := k.offer
			k.mu.Unlock()
			go k.serve(e, o)
		case xproto.SelectionClearEvent:
			if e.Selection == k.clipboard {
				k.mu.Lock()
				// a notice older than our latest offer is about an earlier one
				if k.offer != nil && (e.Time == 0 || e.Time >= k.offer.time) {
					k.offer = nil
				}
				k.mu.Unlock()
			}
		case xproto.PropertyNotifyEvent:
			k.mu.Lock()
			ch := k.subs[propKey{e.Window, e.Atom}]
			k.mu.Unlock()
			if ch != nil {
				select {
				case ch <- e:
				default:
				}
			}
		}
	}
}

func (k *x11Clip) subscribe(win xproto.Window, atom xproto.Atom) chan xproto.PropertyNotifyEvent {
	ch := make(chan xproto.PropertyNotifyEvent, 64)
	k.mu.Lock()
	k.subs[propKey{win, atom}] = ch
	k.mu.Unlock()
	return ch
}

func (k *x11Clip) unsubscribe(win xproto.Window, atom xproto.Atom) {
	k.mu.Lock()
	delete(k.subs, propKey{win, atom})
	k.mu.Unlock()
}

// now returns the server time, which ICCCM wants for taking a selection.
func (k *x11Clip) now() (xproto.Timestamp, error) {
	ch := k.subscribe(k.win, k.stamp)
	defer k.unsubscribe(k.win, k.stamp)
	xproto.ChangeProperty(k.x, xproto.PropModeAppend, k.win, k.stamp, xproto.AtomString, 8, 0, nil)
	select {
	case e := <-ch:
		return e.Time, nil
	case <-time.After(2 * time.Second):
		return 0, errors.New("x11 clipboard: the X server does not answer")
	}
}

func (k *x11Clip) setWatch(changed func()) error {
	k.mu.Lock()
	k.watch = changed
	k.mu.Unlock()
	return xfixes.SelectSelectionInputChecked(k.x, k.win, k.clipboard,
		xfixes.SelectionEventMaskSetSelectionOwner).Check()
}

func (k *x11Clip) offerText(fetch func() (string, error)) error {
	t, err := k.now()
	if err != nil {
		return err
	}
	o := &x11Offer{fetch: fetch, time: t}
	k.mu.Lock()
	k.offer = o
	k.mu.Unlock()
	if err := xproto.SetSelectionOwnerChecked(k.x, k.win, k.clipboard, t).Check(); err != nil {
		return fmt.Errorf("x11 clipboard: %w", err)
	}
	r, err := xproto.GetSelectionOwner(k.x, k.clipboard).Reply()
	if err != nil {
		return fmt.Errorf("x11 clipboard: %w", err)
	}
	if r.Owner != k.win {
		k.mu.Lock()
		if k.offer == o {
			k.offer = nil
		}
		k.mu.Unlock()
		return errors.New("x11 clipboard: another application took the clipboard first")
	}
	return nil
}

// serve answers an application that pastes what this program promised.
func (k *x11Clip) serve(e xproto.SelectionRequestEvent, o *x11Offer) {
	prop := e.Property
	if prop == 0 { // obsolete requestor
		prop = e.Target
	}
	reply := func(p xproto.Atom) {
		ev := xproto.SelectionNotifyEvent{Time: e.Time, Requestor: e.Requestor,
			Selection: e.Selection, Target: e.Target, Property: p}
		xproto.SendEvent(k.x, false, e.Requestor, 0, string(ev.Bytes()))
	}
	if o == nil || e.Selection != k.clipboard || (e.Time != 0 && e.Time < o.time) {
		reply(0)
		return
	}
	switch e.Target {
	case k.targets:
		atoms := []xproto.Atom{k.targets, k.utf8, xproto.AtomString, k.text}
		buf := make([]byte, 4*len(atoms))
		for i, a := range atoms {
			xgb.Put32(buf[4*i:], uint32(a))
		}
		xproto.ChangeProperty(k.x, xproto.PropModeReplace, e.Requestor, prop, xproto.AtomAtom, 32, uint32(len(atoms)), buf)
		reply(prop)
	case k.utf8, k.text, xproto.AtomString:
		text, err := o.get()
		if err != nil {
			reply(0)
			return
		}
		data, typ := []byte(text), k.utf8
		if e.Target == xproto.AtomString {
			data, typ = toLatin1(text), xproto.AtomString
		}
		if len(data) <= k.maxChunk {
			xproto.ChangeProperty(k.x, xproto.PropModeReplace, e.Requestor, prop, typ, 8, uint32(len(data)), data)
			reply(prop)
			return
		}
		k.sendIncr(e.Requestor, prop, typ, data, reply)
	default:
		reply(0)
	}
}

// sendIncr hands a large text over in pieces (ICCCM INCR).
func (k *x11Clip) sendIncr(win xproto.Window, prop, typ xproto.Atom, data []byte, reply func(xproto.Atom)) {
	ch := k.subscribe(win, prop)
	defer k.unsubscribe(win, prop)
	xproto.ChangeWindowAttributes(k.x, win, xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange})
	defer xproto.ChangeWindowAttributes(k.x, win, xproto.CwEventMask, []uint32{0})
	size := make([]byte, 4)
	xgb.Put32(size, uint32(len(data)))
	xproto.ChangeProperty(k.x, xproto.PropModeReplace, win, prop, k.incr, 32, 1, size)
	reply(prop)
	for {
		if !k.waitDeleted(ch) {
			return // the requestor gave up
		}
		n := len(data)
		if n > k.maxChunk {
			n = k.maxChunk
		}
		xproto.ChangeProperty(k.x, xproto.PropModeReplace, win, prop, typ, 8, uint32(n), data[:n])
		if n == 0 {
			return
		}
		data = data[n:]
	}
}

func (k *x11Clip) waitDeleted(ch chan xproto.PropertyNotifyEvent) bool {
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e := <-ch:
			if e.State == xproto.PropertyDelete {
				return true
			}
		case <-timeout:
			return false
		}
	}
}

// read returns the text the clipboard owner gives.
func (k *x11Clip) read() (string, error) {
	k.readMu.Lock()
	defer k.readMu.Unlock()
	r, err := xproto.GetSelectionOwner(k.x, k.clipboard).Reply()
	if err != nil {
		return "", fmt.Errorf("x11 clipboard: %w", err)
	}
	switch r.Owner {
	case 0:
		return "", errors.New("the clipboard is empty")
	case k.win:
		return "", errors.New("the clipboard holds a remote text")
	}
	text, err := k.convert(k.utf8)
	if err != nil {
		var t2 string
		if t2, err = k.convert(xproto.AtomString); err == nil {
			text = t2
		}
	}
	return text, err
}

func (k *x11Clip) convert(target xproto.Atom) (string, error) {
	ch := make(chan xproto.SelectionNotifyEvent, 1)
	pch := k.subscribe(k.win, k.prop)
	defer k.unsubscribe(k.win, k.prop)
	k.mu.Lock()
	k.selDone = ch
	k.mu.Unlock()
	defer func() {
		k.mu.Lock()
		k.selDone = nil
		k.mu.Unlock()
	}()
	xproto.DeleteProperty(k.x, k.win, k.prop)
	xproto.ConvertSelection(k.x, k.win, k.clipboard, target, k.prop, xproto.TimeCurrentTime)
	var e xproto.SelectionNotifyEvent
	select {
	case e = <-ch:
	case <-time.After(2 * time.Second):
		return "", errors.New("the application that holds the clipboard does not answer")
	}
	if e.Property == 0 {
		return "", errors.New("the clipboard holds no text")
	}
	// Property events seen so far belong to the answer just received.
	for len(pch) > 0 {
		<-pch
	}
	p, err := xproto.GetProperty(k.x, true, k.win, k.prop, 0, 0, uint32(maxClipBytes/4+1)).Reply()
	if err != nil {
		return "", fmt.Errorf("x11 clipboard: %w", err)
	}
	if p.Type != k.incr {
		return decodeText(p.Type, p.Value), nil
	}
	// INCR: the owner sends pieces, each after we delete the previous one.
	var buf []byte
	var typ xproto.Atom
	timeout := time.After(10 * time.Second)
	for {
		select {
		case pe := <-pch:
			if pe.State != xproto.PropertyNewValue {
				continue
			}
		case <-timeout:
			return "", errors.New("the application that holds the clipboard stopped answering")
		}
		p, err := xproto.GetProperty(k.x, true, k.win, k.prop, 0, 0, uint32(maxClipBytes/4+1)).Reply()
		if err != nil {
			return "", fmt.Errorf("x11 clipboard: %w", err)
		}
		if p.Type == 0 {
			continue // no property: a stale notice
		}
		if len(p.Value) == 0 {
			return decodeText(typ, buf), nil
		}
		typ = p.Type
		buf = append(buf, p.Value...)
		if len(buf) > maxClipBytes {
			return "", errors.New("the clipboard text is too large")
		}
	}
}

// maxClipBytes bounds what is read here (the network has its own limit).
const maxClipBytes = 4 << 20

func decodeText(typ xproto.Atom, b []byte) string {
	if typ == xproto.AtomString || !utf8.Valid(b) {
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
		}
		return string(r)
	}
	return string(b)
}

func toLatin1(s string) []byte {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 255 {
			r = '?'
		}
		b = append(b, byte(r))
	}
	return b
}

// The X11 backend reaches the clipboard through x11Clip, opened at first use.

func (b *X11) clip() (*x11Clip, error) {
	b.clipMu.Lock()
	defer b.clipMu.Unlock()
	if b.cb == nil {
		k, err := newX11Clip(b.display)
		if err != nil {
			return nil, err
		}
		b.cb = k
	}
	return b.cb, nil
}

// WatchClipboard implements Clipboard.
func (b *X11) WatchClipboard(changed func()) error {
	k, err := b.clip()
	if err != nil {
		return err
	}
	return k.setWatch(changed)
}

// ReadClipboard implements Clipboard.
func (b *X11) ReadClipboard() (string, error) {
	k, err := b.clip()
	if err != nil {
		return "", err
	}
	return k.read()
}

// OfferClipboard implements Clipboard.
func (b *X11) OfferClipboard(fetch func() (string, error)) error {
	k, err := b.clip()
	if err != nil {
		return err
	}
	return k.offerText(fetch)
}
