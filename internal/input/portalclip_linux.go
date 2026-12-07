//go:build linux

package input

// The clipboard through the XDG desktop portal (GNOME, KDE) - Guido Cauli
// <guido.cauli@gmail.com>. The portal gives the clipboard only to a
// RemoteDesktop session: a client shares the one it injects with; a source,
// whose mouse comes from InputCapture, opens one just for the clipboard (the
// desktop asks for consent once per start). A remote text is announced with
// SetSelection and written only when an application pastes (SelectionTransfer).

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

var portalTextTypes = []string{"text/plain;charset=utf-8", "text/plain", "UTF8_STRING", "STRING", "TEXT"}

type portalClip struct {
	p *Portal

	mu      sync.Mutex
	session dbus.ObjectPath // RemoteDesktop session holding the clipboard, "" when none
	own     bool            // session opened only for the clipboard (source role)
	asked   bool            // RequestClipboard sent for the session being created
	err     error           // why the clipboard is not available
	watch   func()
	owner   bool     // our session owns the selection
	mimes   []string // formats of the desktop's selection
	offer   *portalPromise
	opening bool // a clipboard-only session is being created
}

type portalPromise struct {
	fetch func() (string, error)
	once  sync.Mutex
	done  bool
	text  string
}

func (o *portalPromise) get() (string, error) {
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

// EnableClipboard makes the backend reach the clipboard through the portal.
// Call it before Start.
func (p *Portal) EnableClipboard(on bool) {
	if on && p.clip == nil {
		p.clip = &portalClip{p: p}
	} else if !on {
		p.clip = nil
	}
}

// PortalClipboard returns the portal clipboard, when enabled.
func (p *Portal) PortalClipboard() (Clipboard, bool) {
	if p.clip == nil {
		return nil, false
	}
	return p.clip, true
}

func (c *portalClip) obj() dbus.BusObject { return c.p.conn.Object(portalName, portalPath) }

// request asks the clipboard for a session about to start.
func (c *portalClip) request(session dbus.ObjectPath) {
	err := c.obj().Call(ifClip+".RequestClipboard", 0, session, map[string]dbus.Variant{}).Err
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = err == nil
	if err != nil {
		c.err = fmt.Errorf("the desktop portal has no clipboard (%v)", err)
	}
}

// started records the outcome of Start for a session that asked.
func (c *portalClip) started(session dbus.ObjectPath, res map[string]dbus.Variant) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.asked {
		return
	}
	c.asked = false
	if on, _ := res["clipboard_enabled"].Value().(bool); !on {
		c.err = errors.New("the desktop did not grant the clipboard")
		return
	}
	c.session, c.err, c.owner = session, nil, false
}

// closed notes the end of a portal session; true when it was the session
// opened only for the clipboard (then reopened here).
func (c *portalClip) closed(path dbus.ObjectPath) bool {
	c.mu.Lock()
	if path != c.session || path == "" {
		c.mu.Unlock()
		return false
	}
	c.session, c.owner = "", false
	own := c.own
	c.mu.Unlock()
	if own {
		go func() {
			for i := 0; i < 5; i++ {
				time.Sleep(time.Duration(i+1) * time.Second)
				c.p.mu.Lock()
				gone := c.p.closed
				c.p.mu.Unlock()
				if gone || c.openOwn() == nil {
					return
				}
			}
		}()
	}
	return own
}

// openOwn creates a RemoteDesktop session used only for the clipboard.
func (c *portalClip) openOwn() error {
	c.mu.Lock()
	if c.opening || c.session != "" {
		c.mu.Unlock()
		return nil
	}
	c.opening = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.opening = false; c.mu.Unlock() }()
	p := c.p
	res, err := p.request(ifRemote, "CreateSession", func(o map[string]dbus.Variant) []any {
		p.sessionOpts(o)
		return []any{o}
	})
	if err != nil {
		return err
	}
	sh, _ := res["session_handle"].Value().(string)
	session := dbus.ObjectPath(sh)
	if session == "" {
		return errors.New("portal: no session handle")
	}
	fail := func(err error) error {
		_ = p.conn.Object(portalName, session).Call(ifSession+".Close", 0).Err
		return err
	}
	if _, err = p.request(ifRemote, "SelectDevices", func(o map[string]dbus.Variant) []any {
		o["types"] = dbus.MakeVariant(uint32(devPointer))
		return []any{session, o}
	}); err != nil {
		return fail(err)
	}
	c.request(session)
	res, err = p.request(ifRemote, "Start", func(o map[string]dbus.Variant) []any {
		return []any{session, "", o}
	})
	if err != nil {
		return fail(err)
	}
	c.started(session, res)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != session {
		if c.err == nil {
			c.err = errors.New("the desktop did not grant the clipboard")
		}
		return fail(c.err)
	}
	c.own = true
	return nil
}

func (c *portalClip) drop() {
	c.mu.Lock()
	s, own := c.session, c.own
	c.session = ""
	c.mu.Unlock()
	if own && s != "" && c.p.conn != nil {
		_ = c.p.conn.Object(portalName, s).Call(ifSession+".Close", 0).Err
	}
}

// signal handles SelectionOwnerChanged and SelectionTransfer.
func (c *portalClip) signal(s *dbus.Signal) {
	if len(s.Body) < 2 {
		return
	}
	session, _ := s.Body[0].(dbus.ObjectPath)
	c.mu.Lock()
	if session == "" || session != c.session {
		c.mu.Unlock()
		return
	}
	switch s.Name {
	case ifClip + ".SelectionOwnerChanged":
		opts, _ := s.Body[1].(map[string]dbus.Variant)
		ours, _ := opts["session_is_owner"].Value().(bool)
		mimes, _ := opts["mime_types"].Value().([]string)
		c.owner, c.mimes = ours, mimes
		w := c.watch
		text := bestText(mimes) != ""
		c.mu.Unlock()
		if !ours && text && w != nil {
			w()
		}
		return
	case ifClip + ".SelectionTransfer":
		if len(s.Body) < 3 {
			break
		}
		mime, _ := s.Body[1].(string)
		serial, _ := s.Body[2].(uint32)
		o := c.offer
		c.mu.Unlock()
		go c.transfer(session, mime, serial, o)
		return
	}
	c.mu.Unlock()
}

// transfer writes the promised text for an application that pastes.
func (c *portalClip) transfer(session dbus.ObjectPath, mime string, serial uint32, o *portalPromise) {
	ok := false
	defer func() {
		_ = c.obj().Call(ifClip+".SelectionWriteDone", 0, session, serial, ok).Err
	}()
	if o == nil {
		return
	}
	text, err := o.get()
	if err != nil {
		return
	}
	var fd dbus.UnixFD
	if err := c.obj().Call(ifClip+".SelectionWrite", 0, session, serial).Store(&fd); err != nil {
		return
	}
	f := os.NewFile(uintptr(fd), "paste")
	_, err = io.WriteString(f, text)
	f.Close()
	ok = err == nil
}

func bestText(mimes []string) string {
	for _, t := range portalTextTypes {
		for _, m := range mimes {
			if m == t {
				return t
			}
		}
	}
	return ""
}

// WatchClipboard implements Clipboard.
func (c *portalClip) WatchClipboard(changed func()) error {
	c.mu.Lock()
	c.watch = changed
	session, err := c.session, c.err
	c.mu.Unlock()
	if session != "" {
		return nil
	}
	if c.p.role == "source" {
		if err := c.p.connect(); err != nil {
			return err
		}
		return c.openOwn()
	}
	if err == nil {
		err = errors.New("the portal session has no clipboard")
	}
	return err
}

// ReadClipboard implements Clipboard.
func (c *portalClip) ReadClipboard() (string, error) {
	c.mu.Lock()
	session, owner, mime := c.session, c.owner, bestText(c.mimes)
	c.mu.Unlock()
	switch {
	case session == "":
		return "", errors.New("the portal clipboard is not available")
	case owner:
		return "", errors.New("the clipboard holds a remote text")
	case mime == "":
		mime = portalTextTypes[0]
	}
	var fd dbus.UnixFD
	if err := c.obj().Call(ifClip+".SelectionRead", 0, session, mime).Store(&fd); err != nil {
		return "", fmt.Errorf("portal clipboard: %w", err)
	}
	_ = syscall.SetNonblock(int(fd), true)
	f := os.NewFile(uintptr(fd), "clipboard")
	defer f.Close()
	_ = f.SetReadDeadline(time.Now().Add(2 * time.Second))
	b, err := io.ReadAll(io.LimitReader(f, maxClipBytes+1))
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return "", errors.New("the application that holds the clipboard does not answer")
		}
		return "", err
	}
	if len(b) > maxClipBytes {
		return "", errors.New("the clipboard text is too large")
	}
	return string(b), nil
}

// OfferClipboard implements Clipboard.
func (c *portalClip) OfferClipboard(fetch func() (string, error)) error {
	c.mu.Lock()
	session := c.session
	o := &portalPromise{fetch: fetch}
	c.offer = o
	c.mu.Unlock()
	if session == "" {
		return errors.New("the portal clipboard is not available")
	}
	err := c.obj().Call(ifClip+".SetSelection", 0, session,
		map[string]dbus.Variant{"mime_types": dbus.MakeVariant(portalTextTypes)}).Err
	if err != nil {
		return fmt.Errorf("portal clipboard: %w", err)
	}
	c.mu.Lock()
	if c.offer == o {
		c.owner = true
	}
	c.mu.Unlock()
	return nil
}
