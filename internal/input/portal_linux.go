//go:build linux

package input

// Portal backend (Guido Cauli <guido.cauli@gmail.com>): input on Wayland
// desktops that expose no private protocol (GNOME/Mutter, KDE/KWin) through the
// XDG desktop portals and libei.
//
//   - role "client": org.freedesktop.portal.RemoteDesktop, a pointer device
//     whose events we send to the compositor through an EIS socket.
//   - role "source": org.freedesktop.portal.InputCapture, pointer barriers on the
//     edges that lead to other computers; when the cursor touches one the
//     compositor hands us the mouse (Activated) and its events arrive through an
//     EIS socket as a receiver. It is an EdgeBackend: no polling.
//
// The portals ask the user for permission the first time (a system dialog).

import (
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/guidocauli/crosspointer/internal/ei"
	"github.com/guidocauli/crosspointer/internal/geom"
)

const (
	portalName = "org.freedesktop.portal.Desktop"
	portalPath = "/org/freedesktop/portal/desktop"
	ifRequest  = "org.freedesktop.portal.Request"
	ifSession  = "org.freedesktop.portal.Session"
	ifRemote   = "org.freedesktop.portal.RemoteDesktop"
	ifCapture  = "org.freedesktop.portal.InputCapture"
	ifClip     = "org.freedesktop.portal.Clipboard"

	devKeyboard = 1 // RemoteDesktop device type / InputCapture capability
	devPointer  = 2
)

// Linux evdev button codes
const (
	evBtnLeft    = 0x110
	evBtnRight   = 0x111
	evBtnMiddle  = 0x112
	evBtnSide    = 0x113
	evBtnExtra   = 0x114
	evBtnForward = 0x115
	evBtnBack    = 0x116
)

type portalResp struct {
	code uint32
	res  map[string]dbus.Variant
}

// Portal implements Backend (client role) and EdgeBackend (source role).
type Portal struct {
	role     string
	fallback []geom.Monitor
	keys     bool        // also ask the portal for the keyboard (consent dialog included)
	clip     *portalClip // the clipboard through the portal, nil when not asked for

	conn   *dbus.Conn
	sender string
	sigc   chan *dbus.Signal
	tokSeq int

	mu      sync.Mutex
	waiters map[dbus.ObjectPath]chan portalResp
	closed  bool
	rebuild bool // a recreate() is running

	// injection (client)
	inj  *ei.Client
	injS dbus.ObjectPath
	cx   float64 // virtual cursor, logical pixels
	cy   float64
	mons []geom.Monitor

	// capture (source)
	cap      *ei.Client
	capS     dbus.ObjectPath
	zones    []geom.Monitor
	zoneSet  uint32
	enabled  bool
	barriers []geom.Segment
	barDir   map[uint32]geom.Dir
	grabbed  bool
	kgrab    bool // forward the captured keys
	actID    uint32
	last     *Activation
	remX     float64
	remY     float64

	events chan Event
	acts   chan Activation
}

// NewPortal creates the backend; role is "source" or "client". fallback is the
// monitor list used until the compositor reports its own.
func NewPortal(role string, fallback []geom.Monitor) *Portal {
	return &Portal{
		role: role, fallback: fallback,
		waiters: map[dbus.ObjectPath]chan portalResp{},
		barDir:  map[uint32]geom.Dir{},
		events:  make(chan Event, 1024),
		acts:    make(chan Activation, 16),
	}
}

// EnableKeyboard makes the sessions created by Start include the keyboard:
// injection for a client, capture for a source. Call it before Start.
func (p *Portal) EnableKeyboard(on bool) { p.keys = on }

// DetectPortal reports whether this looks like a GNOME or KDE Wayland session
// where the portal backend is the right one.
func DetectPortal() bool {
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		return false
	}
	d := strings.ToUpper(os.Getenv("XDG_CURRENT_DESKTOP"))
	return strings.Contains(d, "GNOME") || strings.Contains(d, "KDE")
}

// Name implements Backend.
func (p *Portal) Name() string { return "portal" }

// Events implements Backend.
func (p *Portal) Events() <-chan Event { return p.events }

// Activations implements EdgeBackend.
func (p *Portal) Activations() <-chan Activation { return p.acts }

// Monitors implements Backend.
func (p *Portal) Monitors() ([]geom.Monitor, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case len(p.mons) > 0:
		return append([]geom.Monitor(nil), p.mons...), nil
	case len(p.zones) > 0:
		return append([]geom.Monitor(nil), p.zones...), nil
	case len(p.fallback) > 0:
		return append([]geom.Monitor(nil), p.fallback...), nil
	}
	return nil, errors.New("portal: screens unknown until the session is started (set them in the configuration)")
}

// Position implements Backend. The compositor does not tell, so for the client
// it is the virtual cursor; the source does not need it.
func (p *Portal) Position() (int, int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.role != "client" {
		return 0, 0, false
	}
	return int(math.Round(p.cx)), int(math.Round(p.cy)), true
}

// ---- D-Bus plumbing ----

func (p *Portal) connect() error {
	if p.conn != nil {
		return nil
	}
	c, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("portal: session bus: %w", err)
	}
	p.conn = c
	p.sender = strings.ReplaceAll(strings.TrimPrefix(c.Names()[0], ":"), ".", "_")
	p.sigc = make(chan *dbus.Signal, 64)
	c.Signal(p.sigc)
	for _, m := range [][]dbus.MatchOption{
		{dbus.WithMatchInterface(ifRequest), dbus.WithMatchMember("Response")},
		{dbus.WithMatchInterface(ifCapture)},
		{dbus.WithMatchInterface(ifSession), dbus.WithMatchMember("Closed")},
		{dbus.WithMatchInterface(ifClip)},
	} {
		if err := c.AddMatchSignal(m...); err != nil {
			return err
		}
	}
	go p.dispatch()
	return nil
}

func (p *Portal) dispatch() {
	for s := range p.sigc {
		switch s.Name {
		case ifRequest + ".Response":
			if len(s.Body) < 2 {
				continue
			}
			code, _ := s.Body[0].(uint32)
			res, _ := s.Body[1].(map[string]dbus.Variant)
			p.mu.Lock()
			ch := p.waiters[s.Path]
			delete(p.waiters, s.Path)
			p.mu.Unlock()
			if ch != nil {
				ch <- portalResp{code, res}
			}
		case ifCapture + ".Activated":
			p.onActivated(s)
		case ifCapture + ".Deactivated":
			p.mu.Lock()
			p.grabbed = false
			p.mu.Unlock()
		case ifCapture + ".Disabled":
			p.mu.Lock()
			p.enabled = false
			p.mu.Unlock()
			go p.recreate()
		case ifClip + ".SelectionOwnerChanged", ifClip + ".SelectionTransfer":
			if p.clip != nil {
				p.clip.signal(s)
			}
		case ifSession + ".Closed":
			if p.clip != nil && p.clip.closed(s.Path) {
				continue
			}
			p.mu.Lock()
			gone := s.Path == p.capS || s.Path == p.injS
			p.mu.Unlock()
			if gone {
				go p.recreate()
			}
		}
	}
}

// request performs a portal call that answers through a Request object.
func (p *Portal) request(iface, method string, build func(opts map[string]dbus.Variant) []any) (map[string]dbus.Variant, error) {
	p.mu.Lock()
	p.tokSeq++
	tok := fmt.Sprintf("md%d_%d", os.Getpid(), p.tokSeq)
	p.mu.Unlock()
	path := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + p.sender + "/" + tok)
	ch := make(chan portalResp, 1)
	p.mu.Lock()
	p.waiters[path] = ch
	p.mu.Unlock()
	opts := map[string]dbus.Variant{"handle_token": dbus.MakeVariant(tok)}
	call := p.conn.Object(portalName, portalPath).Call(iface+"."+method, 0, build(opts)...)
	if call.Err != nil {
		p.mu.Lock()
		delete(p.waiters, path)
		p.mu.Unlock()
		return nil, fmt.Errorf("%s.%s: %w", iface, method, call.Err)
	}
	var handle dbus.ObjectPath
	if err := call.Store(&handle); err == nil && handle != path {
		// the portal may use another handle (old versions): follow it
		p.mu.Lock()
		delete(p.waiters, path)
		p.waiters[handle] = ch
		p.mu.Unlock()
	}
	select {
	case r := <-ch:
		switch r.code {
		case 0:
			return r.res, nil
		case 1:
			return nil, fmt.Errorf("%s: cancelled or denied by the user", method)
		}
		return nil, fmt.Errorf("%s: failed (code %d)", method, r.code)
	case <-time.After(2 * time.Minute): // the user may be answering a dialog
		return nil, fmt.Errorf("%s: no answer from the portal", method)
	}
}

func (p *Portal) sessionOpts(opts map[string]dbus.Variant) {
	opts["session_handle_token"] = dbus.MakeVariant(fmt.Sprintf("mds%d_%d", os.Getpid(), time.Now().UnixNano()%1e9))
}

func (p *Portal) eisFD(iface string, session dbus.ObjectPath) (net.Conn, error) {
	var fd dbus.UnixFD
	err := p.conn.Object(portalName, portalPath).Call(iface+".ConnectToEIS", 0, session, map[string]dbus.Variant{}).Store(&fd)
	if err != nil {
		return nil, fmt.Errorf("ConnectToEIS: %w", err)
	}
	f := os.NewFile(uintptr(fd), "eis")
	defer f.Close()
	return net.FileConn(f)
}

// ---- Backend ----

// Start implements Backend.
func (p *Portal) Start() error {
	if err := p.connect(); err != nil {
		return err
	}
	switch p.role {
	case "client":
		return p.startInject()
	case "source":
		return p.startCapture()
	}
	return fmt.Errorf("portal: unknown role %q", p.role)
}

func (p *Portal) startInject() error {
	res, err := p.request(ifRemote, "CreateSession", func(o map[string]dbus.Variant) []any {
		p.sessionOpts(o)
		return []any{o}
	})
	if err != nil {
		return err
	}
	sh, ok := res["session_handle"].Value().(string)
	if !ok {
		return errors.New("portal: no session handle")
	}
	session := dbus.ObjectPath(sh)
	if _, err = p.request(ifRemote, "SelectDevices", func(o map[string]dbus.Variant) []any {
		t := uint32(devPointer)
		if p.keys {
			t |= devKeyboard
		}
		o["types"] = dbus.MakeVariant(t)
		return []any{session, o}
	}); err != nil {
		return err
	}
	if p.clip != nil {
		p.clip.request(session)
	}
	started, err := p.request(ifRemote, "Start", func(o map[string]dbus.Variant) []any {
		return []any{session, "", o}
	})
	if err != nil {
		return err
	}
	if p.clip != nil {
		p.clip.started(session, started)
	}
	conn, err := p.eisFD(ifRemote, session)
	if err != nil {
		return err
	}
	c, err := ei.Connect(conn, ei.Sender, "CrossPointer")
	if err != nil {
		return err
	}
	if err := c.WaitReady(15*time.Second, "ei_pointer", "ei_button"); err != nil {
		c.Close()
		return err
	}
	var mons []geom.Monitor
	for i, r := range c.Regions() {
		mons = append(mons, geom.Monitor{Name: fmt.Sprintf("region%d", i), Rect: geom.Rect{X: int(r.X), Y: int(r.Y), W: int(r.W), H: int(r.H)}, Scale: float64(r.Scale)})
	}
	p.mu.Lock()
	p.inj, p.injS, p.mons = c, session, mons
	if len(mons) > 0 {
		p.cx, p.cy = float64(mons[0].Rect.X+mons[0].Rect.W/2), float64(mons[0].Rect.Y+mons[0].Rect.H/2)
	}
	p.mu.Unlock()
	return nil
}

func (p *Portal) startCapture() error {
	res, err := p.request(ifCapture, "CreateSession", func(o map[string]dbus.Variant) []any {
		p.sessionOpts(o)
		caps := uint32(devPointer)
		if p.keys {
			caps |= devKeyboard
		}
		o["capabilities"] = dbus.MakeVariant(caps)
		return []any{"", o}
	})
	if err != nil {
		return err
	}
	sh, ok := res["session_handle"].Value().(string)
	if !ok {
		return errors.New("portal: no session handle")
	}
	session := dbus.ObjectPath(sh)
	zr, err := p.request(ifCapture, "GetZones", func(o map[string]dbus.Variant) []any { return []any{session, o} })
	if err != nil {
		return err
	}
	var zs [][]any
	var zones []geom.Monitor
	if v, ok := zr["zones"]; ok {
		_ = v.Store(&zs)
		for i, z := range zs {
			if len(z) == 4 {
				w, h, x, y := z[0].(uint32), z[1].(uint32), z[2].(int32), z[3].(int32)
				zones = append(zones, geom.Monitor{Name: fmt.Sprintf("zone%d", i), Rect: geom.Rect{X: int(x), Y: int(y), W: int(w), H: int(h)}})
			}
		}
	}
	zset, _ := zr["zone_set"].Value().(uint32)
	conn, err := p.eisFD(ifCapture, session)
	if err != nil {
		return err
	}
	c, err := ei.Connect(conn, ei.Receiver, "CrossPointer")
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.cap, p.capS, p.zones, p.zoneSet, p.enabled = c, session, zones, zset, false
	p.mu.Unlock()
	go p.pump(c)
	return nil
}

// pump forwards the receiver's events while the mouse is captured.
func (p *Portal) pump(c *ei.Client) {
	for e := range c.Events() {
		p.mu.Lock()
		on := p.grabbed
		if e.Kind == ei.Key {
			on = on && p.kgrab
		}
		p.mu.Unlock()
		if !on {
			continue
		}
		p.forward(e)
	}
}

func (p *Portal) forward(e ei.Event) {
	push := func(ev Event) {
		select {
		case p.events <- ev:
		default:
		}
	}
	switch e.Kind {
	case ei.Motion:
		p.mu.Lock()
		p.remX += e.X
		p.remY += e.Y
		dx, dy := int(p.remX), int(p.remY) // truncation keeps the fraction in rem
		p.remX -= float64(dx)
		p.remY -= float64(dy)
		p.mu.Unlock()
		if dx != 0 || dy != 0 {
			push(Event{Kind: Motion, DX: dx, DY: dy})
		}
	case ei.Button:
		if b, ok := portalButton(e.Button); ok {
			push(Event{Kind: ButtonEvent, Button: b, Down: e.Down})
		}
	case ei.Key:
		if e.Button > 0 && e.Button < 0x10000 {
			push(Event{Kind: KeyEvent, Key: uint16(e.Button), Down: e.Down})
		}
	case ei.ScrollDiscrete:
		push(Event{Kind: Scroll, DX: int(e.X), DY: -int(e.Y)}) // ei: positive = down; ours: positive = up
	case ei.Scroll:
		// smooth scrolling: 15 units of libei delta are about one notch
		push(Event{Kind: Scroll, DX: int(e.X * 8), DY: -int(e.Y * 8)})
	}
}

func portalButton(c uint32) (Button, bool) {
	switch c {
	case evBtnLeft:
		return Left, true
	case evBtnRight:
		return Right, true
	case evBtnMiddle:
		return Middle, true
	case evBtnSide, evBtnBack:
		return Back, true
	case evBtnExtra, evBtnForward:
		return Forward, true
	}
	return 0, false
}

func (p *Portal) onActivated(s *dbus.Signal) {
	if len(s.Body) < 2 {
		return
	}
	if sh, ok := s.Body[0].(dbus.ObjectPath); ok {
		p.mu.Lock()
		stale := sh != p.capS
		p.mu.Unlock()
		if stale {
			return
		}
	}
	o, _ := s.Body[1].(map[string]dbus.Variant)
	id, _ := o["activation_id"].Value().(uint32)
	bid, _ := o["barrier_id"].Value().(uint32)
	var cx, cy float64
	if v, ok := o["cursor_position"]; ok {
		var pos []float64
		if err := v.Store(&pos); err == nil && len(pos) == 2 {
			cx, cy = pos[0], pos[1]
		} else if t, ok := v.Value().([]any); ok && len(t) == 2 {
			cx, _ = t[0].(float64)
			cy, _ = t[1].(float64)
		}
	}
	p.mu.Lock()
	dir, known := p.barDir[bid]
	if !known {
		p.mu.Unlock()
		return
	}
	a := Activation{X: int(math.Round(cx)), Y: int(math.Round(cy)), Dir: dir}
	p.actID, p.last, p.grabbed = id, &a, true
	p.remX, p.remY = 0, 0
	p.mu.Unlock()
	select {
	case p.acts <- a:
	default:
	}
}

// SetBarriers implements EdgeBackend. The session is recreated when the set
// changes after it was enabled (needed on GNOME, harmless elsewhere).
func (p *Portal) SetBarriers(b []geom.Segment) error {
	p.mu.Lock()
	if segEqual(p.barriers, b) && (p.enabled || len(b) == 0) {
		p.mu.Unlock()
		return nil
	}
	p.barriers = append([]geom.Segment(nil), b...)
	p.mu.Unlock()
	return p.applyBarriers()
}

func segEqual(a, b []geom.Segment) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (p *Portal) applyBarriers() error {
	p.mu.Lock()
	if p.closed || p.role != "source" {
		p.mu.Unlock()
		return nil
	}
	wasEnabled := p.enabled
	p.mu.Unlock()
	if wasEnabled {
		p.dropCapture()
		if err := p.startCapture(); err != nil {
			return err
		}
	}
	p.mu.Lock()
	segs, session, zset := append([]geom.Segment(nil), p.barriers...), p.capS, p.zoneSet
	p.mu.Unlock()
	if len(segs) == 0 {
		return nil
	}
	var bars []map[string]dbus.Variant
	dirs := map[uint32]geom.Dir{}
	for i, s := range segs {
		id := uint32(i + 1)
		dirs[id] = s.Dir
		bars = append(bars, map[string]dbus.Variant{
			"barrier_id": dbus.MakeVariant(id),
			"position":   dbus.MakeVariant([]int32{int32(s.X1), int32(s.Y1), int32(s.X2), int32(s.Y2)}),
		})
	}
	p.mu.Lock()
	p.barDir = dirs
	p.mu.Unlock()
	res, err := p.request(ifCapture, "SetPointerBarriers", func(o map[string]dbus.Variant) []any {
		return []any{session, o, bars, zset}
	})
	if err != nil {
		return err
	}
	if v, ok := res["failed_barriers"]; ok {
		var failed []uint32
		if v.Store(&failed) == nil && len(failed) == len(segs) {
			return errors.New("portal: the compositor refused every barrier")
		}
	}
	if err := p.conn.Object(portalName, portalPath).Call(ifCapture+".Enable", 0, session, map[string]dbus.Variant{}).Err; err != nil {
		return fmt.Errorf("Enable: %w", err)
	}
	p.mu.Lock()
	p.enabled = true
	p.mu.Unlock()
	return nil
}

func (p *Portal) dropCapture() {
	p.mu.Lock()
	c, s := p.cap, p.capS
	p.cap, p.capS, p.enabled, p.grabbed = nil, "", false, false
	p.mu.Unlock()
	if c != nil {
		c.Close()
	}
	if s != "" && p.conn != nil {
		_ = p.conn.Object(portalName, s).Call(ifSession+".Close", 0).Err
	}
}

// recreate rebuilds a lost session (compositor restart, GNOME disabling the
// capture, ...) with a short back-off.
func (p *Portal) recreate() {
	p.mu.Lock()
	if p.rebuild || p.closed {
		p.mu.Unlock()
		return
	}
	p.rebuild = true
	p.mu.Unlock()
	defer func() { p.mu.Lock(); p.rebuild = false; p.mu.Unlock() }()
	for i := 0; i < 5; i++ {
		time.Sleep(time.Duration(i+1) * 500 * time.Millisecond)
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()
		var err error
		if p.role == "source" {
			p.dropCapture()
			if err = p.startCapture(); err == nil {
				err = p.applyBarriers()
			}
		} else {
			p.dropInject()
			err = p.startInject()
		}
		if err == nil {
			return
		}
	}
}

func (p *Portal) dropInject() {
	p.mu.Lock()
	c, s := p.inj, p.injS
	p.inj, p.injS = nil, ""
	p.mu.Unlock()
	if c != nil {
		c.Close()
	}
	if s != "" && p.conn != nil {
		_ = p.conn.Object(portalName, s).Call(ifSession+".Close", 0).Err
	}
}

// SetGrab implements Backend. For the capture role true only confirms what the
// compositor already did on activation; false releases the cursor just inside
// the edge it left from.
func (p *Portal) SetGrab(on bool) error {
	if p.role != "source" {
		return nil
	}
	if on {
		p.mu.Lock()
		defer p.mu.Unlock()
		if !p.grabbed {
			return errors.New("portal: the compositor has not handed over the mouse")
		}
		return nil
	}
	p.mu.Lock()
	if !p.grabbed || p.last == nil {
		p.grabbed = false
		p.mu.Unlock()
		return nil
	}
	a, id, session := *p.last, p.actID, p.capS
	p.grabbed = false
	p.mu.Unlock()
	x, y := float64(a.X), float64(a.Y)
	const inset = 3
	switch a.Dir {
	case geom.Left:
		x += inset
	case geom.Right:
		x -= inset
	case geom.Up:
		y += inset
	case geom.Down:
		y -= inset
	}
	return p.conn.Object(portalName, portalPath).Call(ifCapture+".Release", 0, session, map[string]dbus.Variant{
		"activation_id":   dbus.MakeVariant(id),
		"cursor_position": dbus.MakeVariant([]float64{x, y}),
	}).Err
}

// SetKeyboardGrab implements Keyboard for the source. The compositor captures
// the keyboard together with the pointer (it is part of the session), so this
// only says whether the captured keys are forwarded; without EnableKeyboard the
// session has no keyboard at all.
func (p *Portal) SetKeyboardGrab(on bool) error {
	if p.role != "source" || !p.keys {
		return ErrUnsupported
	}
	p.mu.Lock()
	p.kgrab = on
	p.mu.Unlock()
	return nil
}

// Key implements Keyboard for the client.
func (p *Portal) Key(code uint16, down bool) error {
	if p.role != "client" || !p.keys {
		return ErrUnsupported
	}
	c, err := p.injector()
	if err != nil {
		return err
	}
	return c.Key(uint32(code), down)
}

// ---- injection (client role) ----

func (p *Portal) injector() (*ei.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inj == nil {
		return nil, errors.New("portal: no input session (not started, denied or lost)")
	}
	return p.inj, nil
}

func (p *Portal) clampLocked() {
	if len(p.mons) == 0 {
		return
	}
	// keep the virtual cursor on the nearest pixel of any region
	bx, by, bd := p.cx, p.cy, math.MaxFloat64
	for _, m := range p.mons {
		r := m.Rect
		x := math.Min(math.Max(p.cx, float64(r.X)), float64(r.X+r.W-1))
		y := math.Min(math.Max(p.cy, float64(r.Y)), float64(r.Y+r.H-1))
		if d := math.Hypot(x-p.cx, y-p.cy); d < bd {
			bx, by, bd = x, y, d
		}
	}
	p.cx, p.cy = bx, by
}

// Warp implements Backend. For the source role there is no injection session:
// the cursor was already placed by Release, so it is a no-op.
func (p *Portal) Warp(x, y int) error {
	if p.role != "client" {
		return nil
	}
	c, err := p.injector()
	if err != nil {
		return err
	}
	p.mu.Lock()
	ox, oy := p.cx, p.cy
	p.cx, p.cy = float64(x), float64(y)
	p.clampLocked()
	nx, ny := p.cx, p.cy
	p.mu.Unlock()
	if c.HasAbsolute() {
		return c.MotionAbsolute(float32(nx), float32(ny))
	}
	return c.MotionRelative(float32(nx-ox), float32(ny-oy)) // estimate-based fallback
}

// Move implements Backend.
func (p *Portal) Move(dx, dy int) error {
	if p.role != "client" {
		return ErrUnsupported
	}
	c, err := p.injector()
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.cx += float64(dx)
	p.cy += float64(dy)
	p.clampLocked()
	p.mu.Unlock()
	return c.MotionRelative(float32(dx), float32(dy))
}

// Press implements Backend.
func (p *Portal) Press(b Button, down bool) error {
	c, err := p.injector()
	if err != nil {
		return err
	}
	code, ok := map[Button]uint32{Left: evBtnLeft, Right: evBtnRight, Middle: evBtnMiddle, Back: evBtnSide, Forward: evBtnExtra}[b]
	if !ok {
		return nil
	}
	return c.Button(code, down)
}

// Wheel implements Backend (positive dy = up, as everywhere else).
func (p *Portal) Wheel(dx, dy int) error {
	c, err := p.injector()
	if err != nil {
		return err
	}
	return c.ScrollDiscrete(int32(dx), int32(-dy))
}

// Close implements Backend.
func (p *Portal) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()
	p.dropCapture()
	p.dropInject()
	if p.clip != nil {
		p.clip.drop()
	}
	if p.conn != nil {
		_ = p.conn.Close()
	}
	return nil
}
