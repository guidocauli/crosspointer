//go:build linux

package wlclip

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"time"
)

// textTypes are the text formats, best first.
var textTypes = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain", "TEXT", "STRING"}

const maxText = 4 << 20

// Clipboard is a data-control client: it follows the selection, reads it and
// offers a text that is fetched only when an application pastes.
type Clipboard struct {
	c      *conn
	proto  string // the protocol in use
	mgr    uint32
	device uint32
	marker string // MIME type that marks our own offers

	mu      sync.Mutex
	watch   func()
	offers  map[uint32]*wlOffer // data offers announced by the compositor
	current uint32              // offer holding the selection, 0 when empty
	source  uint32              // our data source, 0 when we do not own the selection
	promise *promise
	dead    map[uint32]bool // our sources let go, which may still be asked
	broken  error
}

type wlOffer struct{ mimes []string }

type promise struct {
	fetch func() (string, error)
	once  sync.Mutex
	done  bool
	text  string
}

func (p *promise) get() (string, error) {
	p.once.Lock()
	defer p.once.Unlock()
	if p.done {
		return p.text, nil
	}
	t, err := p.fetch()
	if err != nil {
		return "", err
	}
	p.text, p.done = t, true
	return t, nil
}

// Interfaces and their opcodes (identical in the ext and wlr protocols).
const (
	displayID = 1

	opDisplaySync        = 0
	opDisplayGetRegistry = 1
	evDisplayError       = 0

	opRegistryBind = 0
	evRegistryGlob = 0

	opMgrCreateSource = 0
	opMgrGetDevice    = 1

	opDeviceSetSelection = 0
	evDeviceDataOffer    = 0
	evDeviceSelection    = 1
	evDeviceFinished     = 2
	evDevicePrimary      = 3

	opSourceOffer   = 0
	opSourceDestroy = 1
	evSourceSend    = 0
	evSourceCancel  = 1

	opOfferReceive = 0
	opOfferDestroy = 1
	evOfferOffer   = 0
)

// New connects to the compositor of $WAYLAND_DISPLAY. It fails when the
// compositor offers no data-control protocol (GNOME, for one).
func New() (*Clipboard, error) {
	c, err := dial()
	if err != nil {
		return nil, fmt.Errorf("wayland clipboard: %w", err)
	}
	var tok [6]byte
	_, _ = rand.Read(tok[:])
	k := &Clipboard{c: c, offers: map[uint32]*wlOffer{}, dead: map[uint32]bool{},
		marker: "application/x-crosspointer-" + hex.EncodeToString(tok[:])}
	fail := func(err error) (*Clipboard, error) {
		c.close()
		return nil, fmt.Errorf("wayland clipboard: %w", err)
	}
	reg := c.newID()
	if err := c.send(displayID, opDisplayGetRegistry, (&msg{}).uint(reg)); err != nil {
		return fail(err)
	}
	type glob struct {
		name, ver uint32
	}
	globs := map[string]glob{}
	err = k.roundtrip(func(e *event) error {
		if e.id == reg && e.op == evRegistryGlob {
			name := e.uint()
			iface := e.str()
			ver := e.uint()
			if _, seen := globs[iface]; !seen {
				globs[iface] = glob{name, ver}
			}
		}
		return nil
	})
	if err != nil {
		return fail(err)
	}
	seat, ok := globs["wl_seat"]
	if !ok {
		return fail(errors.New("the compositor has no seat"))
	}
	for _, p := range []string{"ext_data_control_manager_v1", "zwlr_data_control_manager_v1"} {
		if g, ok := globs[p]; ok {
			k.proto = p
			k.mgr = c.newID()
			if err := c.send(reg, opRegistryBind, (&msg{}).uint(g.name).str(p).uint(1).uint(k.mgr)); err != nil {
				return fail(err)
			}
			break
		}
	}
	if k.mgr == 0 {
		return fail(errors.New("the compositor does not offer the data-control protocol"))
	}
	seatID := c.newID()
	if err := c.send(reg, opRegistryBind, (&msg{}).uint(seat.name).str("wl_seat").uint(1).uint(seatID)); err != nil {
		return fail(err)
	}
	k.device = c.newID()
	if err := c.send(k.mgr, opMgrGetDevice, (&msg{}).uint(k.device).uint(seatID)); err != nil {
		return fail(err)
	}
	// The current selection arrives now: it is not a new copy.
	if err := k.roundtrip(func(e *event) error { k.handle(e); return k.broken }); err != nil {
		return fail(err)
	}
	go k.loop()
	return k, nil
}

// Protocol names the data-control protocol in use.
func (k *Clipboard) Protocol() string { return k.proto }

// roundtrip handles events until the compositor has processed every request
// sent so far.
func (k *Clipboard) roundtrip(h func(*event) error) error {
	cb := k.c.newID()
	if err := k.c.send(displayID, opDisplaySync, (&msg{}).uint(cb)); err != nil {
		return err
	}
	_ = k.c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer k.c.c.SetReadDeadline(time.Time{})
	for {
		e, err := k.c.next()
		if err != nil {
			return err
		}
		if e.id == cb {
			return nil
		}
		if e.id == displayID && e.op == evDisplayError {
			e.uint()
			code := e.uint()
			return fmt.Errorf("protocol error %d: %s", code, e.str())
		}
		if err := h(e); err != nil {
			return err
		}
	}
}

func (k *Clipboard) loop() {
	for {
		e, err := k.c.next()
		if err != nil {
			k.mu.Lock()
			if k.broken == nil {
				k.broken = err
			}
			k.mu.Unlock()
			return
		}
		if e.id == displayID && e.op == evDisplayError {
			e.uint()
			code := e.uint()
			k.mu.Lock()
			k.broken = fmt.Errorf("wayland clipboard: protocol error %d: %s", code, e.str())
			k.mu.Unlock()
			return
		}
		k.handle(e)
	}
}

// handle processes one event (on the reading goroutine).
func (k *Clipboard) handle(e *event) {
	k.mu.Lock()
	switch {
	case e.id == displayID && e.op == 1: // delete_id
		delete(k.dead, e.uint())
	case e.id == k.device:
		switch e.op {
		case evDeviceDataOffer:
			k.offers[e.uint()] = &wlOffer{}
		case evDeviceSelection:
			id := e.uint()
			if old := k.current; old != 0 && old != id {
				k.dropOffer(old)
			}
			k.current = id
			o := k.offers[id]
			ours := o != nil && o.has(k.marker)
			w := k.watch
			k.mu.Unlock()
			if id != 0 && !ours && w != nil {
				w()
			}
			return
		case evDevicePrimary:
			if id := e.uint(); id != 0 && id != k.current {
				k.dropOffer(id)
			}
		case evDeviceFinished:
			k.broken = errors.New("wayland clipboard: the compositor withdrew the clipboard")
		}
	case k.offers[e.id] != nil && e.op == evOfferOffer:
		o := k.offers[e.id]
		o.mimes = append(o.mimes, e.str())
	case e.id == k.source && k.source != 0:
		switch e.op {
		case evSourceSend:
			mime := e.str()
			fd, err := e.fd()
			if err == nil {
				go k.serve(k.promise, mime, fd)
			}
		case evSourceCancel:
			_ = k.c.send(k.source, opSourceDestroy, nil)
			k.dead[k.source] = true
			k.source, k.promise = 0, nil
		}
	case k.dead[e.id]:
		// a source we let go may still be asked before the compositor knows
		if e.op == evSourceSend {
			e.str()
			if fd, err := e.fd(); err == nil {
				syscall.Close(fd)
			}
		}
	}
	k.mu.Unlock()
}

func (o *wlOffer) has(mime string) bool {
	for _, m := range o.mimes {
		if m == mime {
			return true
		}
	}
	return false
}

func (k *Clipboard) dropOffer(id uint32) {
	if _, ok := k.offers[id]; ok {
		delete(k.offers, id)
		_ = k.c.send(id, opOfferDestroy, nil)
	}
}

// serve writes the promised text to an application that pastes.
func (k *Clipboard) serve(p *promise, mime string, fd int) {
	f := os.NewFile(uintptr(fd), "paste")
	defer f.Close()
	if p == nil || mime == k.marker {
		return
	}
	text, err := p.get()
	if err != nil {
		return
	}
	_, _ = io.WriteString(f, text)
}

// Watch calls changed whenever another application copies.
func (k *Clipboard) Watch(changed func()) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.watch = changed
	return k.broken
}

// Read returns the text of the selection.
func (k *Clipboard) Read() (string, error) {
	k.mu.Lock()
	if k.broken != nil {
		k.mu.Unlock()
		return "", k.broken
	}
	o := k.offers[k.current]
	if k.current == 0 || o == nil {
		k.mu.Unlock()
		return "", errors.New("the clipboard is empty")
	}
	if o.has(k.marker) {
		k.mu.Unlock()
		return "", errors.New("the clipboard holds a remote text")
	}
	mime := ""
	for _, t := range textTypes {
		if o.has(t) {
			mime = t
			break
		}
	}
	if mime == "" {
		k.mu.Unlock()
		return "", errors.New("the clipboard holds no text")
	}
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC|syscall.O_NONBLOCK); err != nil {
		k.mu.Unlock()
		return "", err
	}
	r := os.NewFile(uintptr(p[0]), "clipboard")
	defer r.Close()
	// under the lock: the offer cannot be destroyed meanwhile
	err := k.c.send(k.current, opOfferReceive, (&msg{}).str(mime).fd(p[1]))
	k.mu.Unlock()
	syscall.Close(p[1])
	if err != nil {
		return "", err
	}
	_ = r.SetReadDeadline(time.Now().Add(2 * time.Second))
	b, err := io.ReadAll(io.LimitReader(r, maxText+1))
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return "", errors.New("the application that holds the clipboard does not answer")
		}
		return "", err
	}
	if len(b) > maxText {
		return "", errors.New("the clipboard text is too large")
	}
	return string(b), nil
}

// Offer makes the selection a text fetched only when an application pastes.
func (k *Clipboard) Offer(fetch func() (string, error)) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.broken != nil {
		return k.broken
	}
	src := k.c.newID()
	if err := k.c.send(k.mgr, opMgrCreateSource, (&msg{}).uint(src)); err != nil {
		return err
	}
	for _, t := range append([]string{k.marker}, textTypes...) {
		if err := k.c.send(src, opSourceOffer, (&msg{}).str(t)); err != nil {
			return err
		}
	}
	if err := k.c.send(k.device, opDeviceSetSelection, (&msg{}).uint(src)); err != nil {
		return err
	}
	if old := k.source; old != 0 {
		_ = k.c.send(old, opSourceDestroy, nil)
		k.dead[old] = true
	}
	k.source, k.promise = src, &promise{fetch: fetch}
	return nil
}

// Close ends the connection.
func (k *Clipboard) Close() { k.c.close() }
