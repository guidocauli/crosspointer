// Package engine contains the behaviour of the two CrossPointer roles
// (Guido Cauli <guido.cauli@gmail.com>):
//
//   - Source: the computer that owns the physical mouse. It watches the local
//     cursor, hands the cursor over to a peer when it crosses a screen edge and
//     forwards raw mouse events to whichever peer currently owns the cursor.
//   - Client: a computer that receives the cursor. It injects the events and
//     reports back when the cursor pushes against one of its edges.
package engine

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/proto"
	"github.com/guidocauli/crosspointer/internal/secure"
)

// Logf is a printf-style logger.
type Logf func(format string, args ...any)

func (l Logf) F(format string, args ...any) {
	if l != nil {
		l(format, args...)
	}
}

// D logs only when debug is on: routine events such as the cursor crossing.
func (l Logf) D(debug bool, format string, args ...any) {
	if debug {
		l.F(format, args...)
	}
}

// SourceOptions configures a Source.
type SourceOptions struct {
	// Debug adds the routine events to the log (the cursor moving between computers).
	Debug bool
	// Clipboard is the system clipboard; nil: the backend's, if it has one.
	Clipboard input.Clipboard
	// ShareClipboard: the clipboard follows the copies, moved when pasted.
	ShareClipboard bool
	// OnEnterHook, if set, is called when the cursor goes to a peer (tests).
	OnEnterHook func(id string, x, y int)
	SelfID      string
	Name        string
	Layout      *geom.Layout
	Backend     input.Backend
	// ShareKeyboard sends this computer's keyboard to the peer that owns the
	// cursor (when the peer accepts it and the backend can capture keys).
	ShareKeyboard bool
	Tick          time.Duration // polling interval of the local cursor (default 4 ms)
	// Keepalive is the interval of the pings sent to peers (default 5 s); a peer
	// that stays silent for 30 s is considered gone.
	Keepalive time.Duration
	Logf      Logf
	// Trusted, when set, is checked on every keepalive: a connected peer whose
	// fingerprint is no longer trusted (revoked from the GUI or the CLI) is dropped.
	Trusted func(fp string) bool
	// OnChange is called (from arbitrary goroutines) when peers or the layout change.
	OnChange func()
}

// PeerInfo describes a connected peer.
type PeerInfo struct {
	ID, Name, Addr string
	FP             string         // pinned certificate fingerprint
	Monitors       []geom.Monitor // as reported by the peer, in its local coordinates
}

type peer struct {
	id, name, addr string
	fp             string    // pinned certificate fingerprint
	keys           bool      // the peer accepts keystrokes
	keysTold       bool      // the reason for not typing there was already logged
	clip           bool      // the peer shares the clipboard
	clipSent       clipRef   // newest copy announced to it
	slowTold       time.Time // when a slow link to it was last reported

	pc *proto.Conn
	nc net.Conn
}

func (p *peer) send(t proto.Type, payload []byte) error {
	_ = p.nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	return p.pc.Write(t, payload)
}

// bye tells the peer why the source is closing the connection (best effort).
func (p *peer) bye(reason string) {
	_ = p.nc.SetWriteDeadline(time.Now().Add(time.Second))
	_ = p.pc.Write(proto.TBye, []byte(reason))
}

// Source is the role of the computer with the physical mouse.
type Source struct {
	o SourceOptions

	mu     sync.Mutex
	layout *geom.Layout // every computer, in the place the user gave it (saved)
	eff    *geom.Layout // what the cursor travels on: connected computers only, holes closed
	peers  map[string]*peer
	owner  string // "" = this computer owns the cursor
	armed  bool

	kgrab bool            // the local keyboard is captured and forwarded
	held  map[uint16]bool // keys held while it is captured

	noPosSince time.Time // when Position() started failing (zero while it works)
	noPosWarn  bool
	park       geom.Point // where the local cursor was left when it crossed to a peer

	notify chan struct{} // coalesced change notifications, delivered outside any lock

	edge      input.EdgeBackend // non-nil when the backend reports barrier touches
	barrDirty chan struct{}     // the barriers may need recomputing

	clipLatest  clipRef // the newest copy, wherever it was made
	clipLocal   uint64  // copies made on this computer
	clipOffered clipRef // what the local clipboard holds (or promises)
	clipWait    clipWaiter
	clipOfMu    sync.Mutex  // one offer at a time, the newest
	clipFailed  atomic.Bool // the clipboard could not be watched: not shared
}

// NewSource creates a Source.
func NewSource(o SourceOptions) *Source {
	if o.Tick <= 0 {
		o.Tick = 4 * time.Millisecond
	}
	if o.Keepalive <= 0 {
		o.Keepalive = 5 * time.Second
	}
	l := o.Layout
	if l == nil {
		l = &geom.Layout{}
	}
	return &Source{o: o, layout: l.Clone(), eff: l.Clone(), peers: map[string]*peer{}, held: map[uint16]bool{}, armed: true, notify: make(chan struct{}, 1), barrDirty: make(chan struct{}, 1)}
}

// Layout returns a copy of the current layout.
func (s *Source) Layout() *geom.Layout {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.layout.Clone()
}

// SetLayout replaces the layout (the local node keeps its monitors) and pushes it to peers.
func (s *Source) SetLayout(l *geom.Layout) error {
	if err := l.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	s.layout = l.Clone()
	s.ensureSelfLocked()
	s.relayoutLocked()
	s.pushLayoutLocked()
	s.mu.Unlock()
	s.changed()
	return nil
}

// Peers lists the connected peers.
func (s *Source) Peers() []PeerInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PeerInfo, 0, len(s.peers))
	for _, p := range s.peers {
		pi := PeerInfo{ID: p.id, Name: p.name, Addr: p.addr, FP: p.fp}
		if n := s.layout.Node(p.id); n != nil {
			pi.Monitors = append(pi.Monitors, n.Monitors...)
		}
		out = append(out, pi)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Kick disconnects a connected peer (used when its trust is revoked). If it owns
// the cursor, the cursor is taken back.
func (s *Source) Kick(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.peers[id]; p != nil {
		p.bye("removed from the trusted computers")
		s.dropLocked(p)
	}
}

// Owner returns the id of the node that currently owns the cursor.
func (s *Source) Owner() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner == "" {
		return s.o.SelfID
	}
	return s.owner
}

// changed schedules an OnChange call. It never blocks and never calls back
// while a lock is held, so the callback may freely use the Source's methods.
func (s *Source) changed() {
	s.markBarriers()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *Source) notifier(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.notify:
			if s.o.OnChange != nil {
				s.o.OnChange()
			}
		}
	}
}

// relayoutLocked recomputes the layout the cursor travels on: the computers that
// are not connected do not take part, and the others close up around the gap.
func (s *Source) relayoutLocked() {
	s.eff = s.layout.Compact(s.o.SelfID, func(id string) bool { return s.peers[id] != nil })
}

// EffectiveLayout returns a copy of the layout in use right now (only the
// connected computers, with the holes closed).
func (s *Source) EffectiveLayout() *geom.Layout {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eff.Clone()
}

func (s *Source) ensureSelfLocked() {
	mons, err := s.o.Backend.Monitors()
	if err != nil {
		s.o.Logf.F("monitors: %v", err)
	}
	n := s.layout.Node(s.o.SelfID)
	if n == nil {
		s.layout.Nodes = append(s.layout.Nodes, geom.Node{ID: s.o.SelfID, Name: s.o.Name})
		n = s.layout.Node(s.o.SelfID)
	}
	n.Name = s.o.Name
	if len(mons) > 0 {
		n.Monitors = mons
	}
}

// Run starts capturing and watching the local cursor until ctx ends.
func (s *Source) Run(ctx context.Context) error {
	if err := s.o.Backend.Start(); err != nil {
		return err
	}
	s.mu.Lock()
	s.ensureSelfLocked()
	s.relayoutLocked()
	s.mu.Unlock()
	s.o.Logf.F("keyboard: %s", s.keyStatus(nil))
	s.clipWatch()
	go s.notifier(ctx)
	go s.forward(ctx)
	go s.keepalive(ctx)
	if eb, ok := s.o.Backend.(input.EdgeBackend); ok {
		s.edge = eb
		go s.barrierWorker(ctx)
		go s.activations(ctx)
		s.markBarriers()
	}

	t := time.NewTicker(s.o.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			s.releaseLocked()
			s.closeAllLocked()
			s.mu.Unlock()
			return nil
		case <-t.C:
			if s.edge == nil {
				s.tick()
			}
		}
	}
}

func (s *Source) markBarriers() {
	select {
	case s.barrDirty <- struct{}{}:
	default:
	}
}

// barrierWorker keeps the backend's barriers in line with the layout and the
// connected peers. The (possibly slow) backend call is made outside the lock.
func (s *Source) barrierWorker(ctx context.Context) {
	var last []geom.Segment
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.barrDirty:
		}
		s.mu.Lock()
		b := s.eff.Barriers(s.o.SelfID, func(id string) bool { return s.peers[id] != nil })
		s.mu.Unlock()
		if slicesEqual(b, last) {
			continue
		}
		if err := s.edge.SetBarriers(b); err != nil {
			s.o.Logf.F("barriers: %v", err)
			continue
		}
		last = b
	}
}

func slicesEqual(a, b []geom.Segment) bool {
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

// activations hands the cursor to the neighbor when the backend reports a
// barrier touch.
func (s *Source) activations(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case a := <-s.edge.Activations():
			s.onActivation(a)
		}
	}
}

func (s *Source) onActivation(a input.Activation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner != "" {
		return
	}
	if cr, ok := s.eff.Neighbor(s.o.SelfID, a.X, a.Y, a.Dir); ok && s.peers[cr.NodeID] != nil {
		s.park = geom.Point{X: a.X, Y: a.Y}
		s.enterLocked(s.peers[cr.NodeID], cr.X, cr.Y)
		if s.owner != "" {
			return
		}
	}
	// nobody to give the cursor to (peer gone, layout changed): take it back
	_ = s.o.Backend.SetGrab(false)
	s.syncKeysLocked()
}

// closeAllLocked disconnects every peer (used on shutdown, so that a restarted
// Source is not shadowed by connections of the previous one).
func (s *Source) closeAllLocked() {
	for id, p := range s.peers {
		p.bye("the source is shutting down")
		_ = p.nc.Close()
		delete(s.peers, id)
	}
}

func (s *Source) keepalive(ctx context.Context) {
	t := time.NewTicker(s.o.Keepalive)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.mu.Lock()
			for _, p := range s.peers {
				if s.o.Trusted != nil && p.fp != "" && !s.o.Trusted(p.fp) {
					s.o.Logf.F("peer %s is no longer trusted: disconnected", p.name)
					p.bye("no longer trusted")
					s.dropLocked(p)
					continue
				}
				stamp := make([]byte, 8)
				binary.BigEndian.PutUint64(stamp, uint64(time.Now().UnixNano()))
				if err := p.send(proto.TPing, stamp); err != nil {
					s.o.Logf.F("ping %s: %v", p.name, err)
					s.dropLocked(p)
				}
			}
			s.mu.Unlock()
		}
	}
}

func (s *Source) tick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner != "" {
		return
	}
	x, y, ok := s.o.Backend.Position()
	if !ok {
		if s.noPosSince.IsZero() {
			s.noPosSince = time.Now()
		} else if !s.noPosWarn && time.Since(s.noPosSince) > 3*time.Second {
			s.noPosWarn = true
			s.o.Logf.F("warning: the %s backend cannot report the cursor position, so the mouse cannot cross to other computers (is the compositor adapter supported/updated?)", s.o.Backend.Name())
		}
		return
	}
	s.noPosSince, s.noPosWarn = time.Time{}, false
	var hit *geom.Crossing
	for _, d := range s.eff.EdgeDirs(s.o.SelfID, x, y) {
		if cr, ok := s.eff.Neighbor(s.o.SelfID, x, y, d); ok && s.peers[cr.NodeID] != nil {
			c := cr
			hit = &c
			break
		}
	}
	if hit == nil {
		s.armed = true
		return
	}
	if !s.armed {
		return
	}
	s.park = geom.Point{X: x, Y: y}
	s.enterLocked(s.peers[hit.NodeID], hit.X, hit.Y)
}

// enterLocked hands the cursor to p and grabs the local mouse.
func (s *Source) enterLocked(p *peer, x, y int) {
	defer s.clipAnnounceLocked(p)
	if s.o.OnEnterHook != nil {
		s.o.OnEnterHook(p.id, x, y)
	}
	if err := p.send(proto.TEnter, proto.Ints(x, y)); err != nil {
		s.o.Logf.F("enter %s: %v", p.name, err)
		s.dropLocked(p)
		return
	}
	if err := s.o.Backend.SetGrab(true); err != nil {
		s.o.Logf.F("grab: %v", err)
		_ = p.send(proto.TLeave, nil)
		return
	}
	s.owner = p.id
	s.syncKeysLocked()
	s.o.Logf.D(s.o.Debug, "cursor -> %s (%d,%d)", p.name, x, y)
	s.changed()
}

// Evdev codes of the emergency release combination.
const (
	keyLeftCtrl   = 29
	keyLeftAlt    = 56
	keyScrollLock = 70
)

// syncKeysLocked captures the local keyboard exactly while the cursor is on a
// peer that accepts keystrokes, and releases it in every other case.
func (s *Source) syncKeysLocked() {
	kb, ok := s.o.Backend.(input.Keyboard)
	if !ok {
		return
	}
	want := false
	if s.o.ShareKeyboard && s.owner != "" {
		if p := s.peers[s.owner]; p != nil && p.keys {
			want = true
		} else if p != nil && !p.keysTold {
			p.keysTold = true
			s.o.Logf.F("keyboard: stays on this computer while the cursor is on %s (%s)", p.name, s.keyStatus(p))
		}
	}
	if want == s.kgrab {
		return
	}
	if err := kb.SetKeyboardGrab(want); err != nil {
		if want {
			s.o.Logf.F("keyboard: cannot capture it (%v): the mouse is shared without it", err)
			s.kgrab = false
			_ = kb.SetKeyboardGrab(false)
			return
		}
		s.o.Logf.F("keyboard: release: %v", err)
	}
	s.kgrab = want
	if !want {
		s.held = map[uint16]bool{}
	}
}

// releaseLocked gives the cursor back to the local computer, with no warp.
func (s *Source) releaseLocked() {
	if s.owner != "" {
		if p := s.peers[s.owner]; p != nil {
			_ = p.send(proto.TLeave, nil)
		}
		s.owner = ""
		_ = s.o.Backend.SetGrab(false)
		s.syncKeysLocked()
		_ = s.o.Backend.Warp(s.park.X, s.park.Y)
		s.clipOfferSelfLocked()
		return
	}
	_ = s.o.Backend.SetGrab(false)
	s.syncKeysLocked()
}

func (s *Source) dropLocked(p *peer) {
	_ = p.nc.Close()
	delete(s.peers, p.id)
	defer func() {
		// the remaining screens close up around the one that left
		s.relayoutLocked()
		s.pushLayoutLocked()
		s.markBarriers()
	}()
	if s.owner == p.id {
		s.owner = ""
		_ = s.o.Backend.SetGrab(false) // fail-safe: never leave the local mouse locked
		s.syncKeysLocked()             // ... nor the keyboard
		_ = s.o.Backend.Warp(s.park.X, s.park.Y)
		s.armed = false
		s.o.Logf.F("peer %s lost while owning the cursor: mouse restored locally", p.name)
	}
	s.changed()
}

// forward relays captured events to the node that owns the cursor.
// motionEvery is the shortest interval between two motion frames: the mouse can
// report 1000 times a second, and as many tiny packets make a queue on Wi-Fi
// (the cursor jerks and a key release arriving late makes the key repeat on
// the client). 250 a second is still faster than any screen.
const motionEvery = 4 * time.Millisecond

func (s *Source) forward(ctx context.Context) {
	ev := s.o.Backend.Events()
	var (
		mdx, mdy int       // motion not sent yet
		lastSend time.Time // of the last motion frame
		timer    = time.NewTimer(time.Hour)
		armed    bool
	)
	timer.Stop()
	flush := func() { // under s.mu: send the motion kept back
		if mdx == 0 && mdy == 0 {
			return
		}
		if p := s.peers[s.owner]; s.owner != "" && p != nil {
			if err := p.send(proto.TMotion, proto.Ints(mdx, mdy)); err != nil {
				s.o.Logf.F("send to %s: %v", p.name, err)
				s.dropLocked(p)
			}
		}
		mdx, mdy = 0, 0
		lastSend = time.Now()
	}
	for {
		var e input.Event
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			armed = false
			s.mu.Lock()
			flush()
			s.mu.Unlock()
			continue
		case e = <-ev:
		}
		s.mu.Lock()
		p := s.peers[s.owner]
		if s.owner == "" || p == nil {
			mdx, mdy = 0, 0
			s.mu.Unlock()
			continue
		}
		if e.Kind == input.Motion {
			mdx += e.DX
			mdy += e.DY
			if wait := motionEvery - time.Since(lastSend); wait <= 0 {
				flush()
			} else if !armed {
				armed = true
				timer.Reset(wait)
			}
			s.mu.Unlock()
			continue
		}
		flush() // anything else goes after the motion that came before it
		if s.peers[s.owner] != p {
			s.mu.Unlock()
			continue
		}
		var err error
		switch e.Kind {
		case input.KeyEvent:
			if e.Down {
				s.held[e.Key] = true
			} else {
				delete(s.held, e.Key)
			}
			// emergency exit: Left Ctrl + Left Alt + Scroll Lock gives everything back
			if e.Down && e.Key == keyScrollLock && s.held[keyLeftCtrl] && s.held[keyLeftAlt] {
				s.o.Logf.F("emergency release (Ctrl+Alt+Scroll Lock): mouse and keyboard back on this computer")
				s.releaseLocked()
				s.armed = false
				s.changed()
				s.mu.Unlock()
				continue
			}
			if p.keys {
				err = p.send(proto.TKey, proto.Key(e.Key, e.Down))
			}
		case input.Scroll:
			err = p.send(proto.TScroll, proto.Ints(e.DX, e.DY))
		case input.ButtonEvent:
			d := byte(0)
			if e.Down {
				d = 1
			}
			err = p.send(proto.TButton, []byte{byte(e.Button), d})
		}
		if err != nil {
			s.o.Logf.F("send to %s: %v", p.name, err)
			s.dropLocked(p)
		}
		s.mu.Unlock()
	}
}

// Serve accepts TLS connections from clients until ctx ends.
func (s *Source) Serve(ctx context.Context, ln net.Listener) error {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func() {
			if err := s.handle(c); err != nil && !errors.Is(err, io.EOF) {
				s.o.Logf.F("connection %s: %s", c.RemoteAddr(), secure.Explain(err, ""))
			}
		}()
	}
}

func (s *Source) handle(nc net.Conn) (herr error) {
	defer nc.Close()
	if tc, ok := nc.(*tls.Conn); ok {
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err != nil {
			return err
		}
	}
	pc := proto.NewConn(nc)
	_ = nc.SetReadDeadline(time.Now().Add(10 * time.Second))
	t, b, err := pc.Read()
	if err != nil {
		return err
	}
	if t != proto.THello {
		return fmt.Errorf("expected hello, got frame %d", t)
	}
	var h proto.Hello
	if err := json.Unmarshal(b, &h); err != nil {
		return err
	}
	if h.NodeID == "" || h.NodeID == s.o.SelfID {
		return fmt.Errorf("invalid node id %q", h.NodeID)
	}
	if h.Version != proto.Version {
		return fmt.Errorf("protocol version %d not supported", h.Version)
	}
	if h.Role == proto.RoleSource {
		return fmt.Errorf("%q is also a source: there can be only one source (set it up as a client, or stop one of the two)", h.Name)
	}
	p := &peer{id: h.NodeID, name: h.Name, addr: nc.RemoteAddr().String(), pc: pc, nc: nc, keys: h.Keyboard, clip: h.Clipboard && s.clipOn()}
	if tc, ok := nc.(*tls.Conn); ok {
		p.fp, _ = secure.PeerFingerprint(tc)
	}
	if err := p.send(proto.THello, mustJSON(proto.Hello{Version: proto.Version, NodeID: s.o.SelfID, Name: s.o.Name, Keyboard: s.shares(), Clipboard: s.clipOn(), Role: proto.RoleSource})); err != nil {
		return err
	}

	s.mu.Lock()
	if old := s.peers[p.id]; old != nil {
		if old.fp != p.fp {
			s.mu.Unlock()
			return fmt.Errorf("node id %q is already used by another computer", p.id)
		}
		s.o.Logf.F("peer %s reconnected from %s: replacing the previous connection from %s (two copies of the client running with the same identity make the link flap)", p.name, p.addr, old.addr)
		old.bye("replaced by a newer connection of the same computer from " + p.addr + " (is CrossPointer running twice there, e.g. the GUI and the crosspointerd service?)")
		s.dropLocked(old)
	}
	s.peers[p.id] = p
	n := s.layout.Node(p.id)
	if n == nil {
		s.layout.Nodes = append(s.layout.Nodes, geom.Node{ID: p.id, Name: p.name, Origin: s.placeRightLocked()})
		n = s.layout.Node(p.id)
	}
	n.Name = p.name
	n.Monitors = h.Monitors
	s.relayoutLocked()
	s.pushLayoutLocked()
	s.mu.Unlock()
	s.o.Logf.F("peer %s connected (%s), keyboard: %s", p.name, p.addr, s.keyStatus(p))
	s.changed()

	defer func() {
		s.mu.Lock()
		if s.peers[p.id] == p {
			s.dropLocked(p)
		}
		s.mu.Unlock()
		if herr != nil && !errors.Is(herr, io.EOF) {
			s.o.Logf.F("peer %s disconnected: %v", p.name, herr)
		} else {
			s.o.Logf.F("peer %s disconnected", p.name)
		}
	}()

	for {
		_ = nc.SetReadDeadline(time.Now().Add(readTimeout))
		t, b, err := pc.Read()
		if err != nil {
			return err
		}
		switch t {
		case proto.TEdge:
			v, err := proto.ParseInts(b, 3)
			if err != nil {
				return err
			}
			s.onEdge(p, v[0], v[1], geom.Dir(v[2]))
		case proto.TClipAnnounce:
			var a proto.ClipAnnounce
			if json.Unmarshal(b, &a) == nil && p.clip {
				s.mu.Lock()
				s.clipLatest = clipRef{p.id, a.Seq} // a copy made on that client
				p.clipSent = s.clipLatest
				s.clipTellOwnerLocked()
				s.mu.Unlock()
			}
		case proto.TClipRequest:
			var r proto.ClipRequest
			if json.Unmarshal(b, &r) == nil && p.clip {
				go s.serveClip(p, r)
			}
		case proto.TClipData:
			if d, err := proto.DecodeClipData(b); err == nil {
				s.clipWait.deliver(d)
			}
		case proto.TPong:
			if len(b) == 8 {
				s.roundTrip(p, time.Since(time.Unix(0, int64(binary.BigEndian.Uint64(b)))))
			}
		case proto.TBye:
			return nil
		}
	}
}

func (s *Source) placeRightLocked() geom.Point {
	right := 0
	for i := range s.layout.Nodes {
		b := s.layout.Nodes[i].GlobalBounds()
		right = max(right, b.X+b.W)
	}
	return geom.Point{X: right}
}

func (s *Source) pushLayoutLocked() {
	b := mustJSON(s.eff)
	for _, p := range s.peers {
		if err := p.send(proto.TLayout, b); err != nil {
			s.o.Logf.F("layout to %s: %v", p.name, err)
		}
	}
}

// onEdge handles a client reporting that the cursor pushed against its edge.
func (s *Source) onEdge(p *peer, x, y int, d geom.Dir) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner != p.id {
		return
	}
	cr, ok := s.eff.Neighbor(p.id, x, y, d)
	if !ok {
		return
	}
	if cr.NodeID == s.o.SelfID {
		_ = p.send(proto.TLeave, nil)
		s.owner = ""
		_ = s.o.Backend.SetGrab(false)
		s.syncKeysLocked()
		if err := s.o.Backend.Warp(cr.X, cr.Y); err != nil {
			s.o.Logf.F("warp: %v", err)
		}
		s.armed = false
		s.clipOfferSelfLocked()
		s.o.Logf.D(s.o.Debug, "cursor <- back to this computer (%d,%d)", cr.X, cr.Y)
		s.changed()
		return
	}
	q := s.peers[cr.NodeID]
	if q == nil {
		return
	}
	if err := q.send(proto.TEnter, proto.Ints(cr.X, cr.Y)); err != nil {
		s.dropLocked(q)
		return
	}
	_ = p.send(proto.TLeave, nil)
	s.owner = q.id
	s.syncKeysLocked()
	s.clipAnnounceLocked(q)
	s.o.Logf.D(s.o.Debug, "cursor %s -> %s (%d,%d)", p.name, q.name, cr.X, cr.Y)
	s.changed()
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// shares reports whether this source offers its keyboard to the peers.
func (s *Source) shares() bool {
	_, ok := s.o.Backend.(input.Keyboard)
	return ok && s.o.ShareKeyboard
}

// keyStatus says in words whether keystrokes go to p, and if not why.
func (s *Source) keyStatus(p *peer) string {
	switch {
	case !s.o.ShareKeyboard:
		return "not shared (keyboard option off on the source)"
	case !s.shares():
		return "not shared (the input backend of the source cannot capture the keyboard)"
	case p == nil:
		if pr, ok := s.o.Backend.(input.KeyboardProber); ok {
			if err := pr.ProbeKeyboard(); err != nil {
				return "NOT shared: " + err.Error()
			}
		}
		return "shared with the clients that accept it"
	case !p.keys:
		return "not accepted by " + p.name + " (keyboard option off there, or its backend cannot type)"
	}
	return "follows the cursor"
}

// slowLink is the round trip from which the link is reported as slow: past it
// the cursor jerks and a key may repeat on the client before its release arrives.
const slowLink = 80 * time.Millisecond

// roundTrip records the measured round trip to p.
func (s *Source) roundTrip(p *peer, rtt time.Duration) {
	s.o.Logf.D(s.o.Debug, "round trip to %s: %v", p.name, rtt.Round(100*time.Microsecond))
	if rtt < slowLink {
		return
	}
	s.mu.Lock()
	tell := time.Since(p.slowTold) > 5*time.Minute
	if tell {
		p.slowTold = time.Now()
	}
	s.mu.Unlock()
	if tell {
		s.o.Logf.F("slow link to %s: round trip %v (Wi-Fi or a busy network?): the cursor may jerk and keys may repeat there", p.name, rtt.Round(time.Millisecond))
	}
}

// clipOn reports whether this source shares the clipboard.
// clipboard returns the system clipboard, if this computer reaches one.
func (s *Source) clipboard() (input.Clipboard, bool) {
	if s.o.Clipboard != nil {
		return s.o.Clipboard, true
	}
	cb, ok := s.o.Backend.(input.Clipboard)
	return cb, ok
}

func (s *Source) clipOn() bool {
	_, ok := s.clipboard()
	return ok && s.o.ShareClipboard && !s.clipFailed.Load()
}

// clipWatch follows the copies made on this computer.
func (s *Source) clipWatch() {
	if !s.o.ShareClipboard {
		return
	}
	cb, ok := s.clipboard()
	if !ok {
		s.o.Logf.F("clipboard: not shared, the %s input backend cannot reach it yet", s.o.Backend.Name())
		return
	}
	err := cb.WatchClipboard(func() {
		s.mu.Lock()
		s.clipLocal++
		s.clipLatest = clipRef{s.o.SelfID, s.clipLocal}
		s.clipOffered = s.clipLatest // the local clipboard holds it already
		s.clipTellOwnerLocked()
		s.mu.Unlock()
	})
	if err != nil {
		s.clipFailed.Store(true)
		s.o.Logf.F("clipboard: not shared, it cannot be watched here: %v", err)
		return
	}
	s.o.Logf.F("clipboard: shared (text, moved over the network only when pasted)")
}

// clipAnnounceLocked tells p where the newest copy is, when it does not know.
func (s *Source) clipAnnounceLocked(p *peer) {
	l := s.clipLatest
	if !p.clip || l.origin == "" || l.origin == p.id || p.clipSent == l {
		return
	}
	if err := p.send(proto.TClipAnnounce, mustJSON(proto.ClipAnnounce{Origin: l.origin, Seq: l.seq})); err == nil {
		p.clipSent = l
	}
}

// clipTellOwnerLocked tells the computer where the cursor is now about a new
// copy at once: its clipboard promises the newest one.
func (s *Source) clipTellOwnerLocked() {
	if s.owner == "" {
		return
	}
	if q := s.peers[s.owner]; q != nil {
		s.clipAnnounceLocked(q)
	}
}

// clipOfferSelfLocked makes the local clipboard promise the newest copy made on
// a client, now that the cursor is back here.
func (s *Source) clipOfferSelfLocked() {
	l := s.clipLatest
	cb, ok := s.clipboard()
	if !ok || !s.clipOn() || l.origin == "" || l.origin == s.o.SelfID || s.clipOffered == l {
		return
	}
	s.clipOffered = l
	go func() {
		s.clipOfMu.Lock()
		defer s.clipOfMu.Unlock()
		s.mu.Lock()
		newest := s.clipOffered == l
		s.mu.Unlock()
		if !newest {
			return
		}
		err := cb.OfferClipboard(func() (string, error) { return s.clipFetch(l) })
		if err != nil {
			s.mu.Lock()
			if s.clipOffered == l {
				s.clipOffered = clipRef{} // try again at the next return
			}
			s.mu.Unlock()
			s.o.Logf.F("clipboard: %v", err)
		}
	}()
}

// clipFetch asks the client where the copy l was made for its text.
func (s *Source) clipFetch(l clipRef) (string, error) {
	s.mu.Lock()
	q := s.peers[l.origin]
	s.mu.Unlock()
	if q == nil {
		return "", errors.New("clipboard: the computer where it was copied is not connected")
	}
	return s.clipWait.ask(l.origin, l.seq, func(r proto.ClipRequest) error {
		return q.send(proto.TClipRequest, mustJSON(r))
	})
}

// serveClip answers p, which pastes: from this computer's clipboard or, for a
// copy made on another client, by asking that client.
func (s *Source) serveClip(p *peer, r proto.ClipRequest) {
	var text string
	var err error
	if r.Origin == s.o.SelfID {
		cb, ok := s.clipboard()
		if !ok {
			err = errors.New("no clipboard here")
		} else {
			text, err = cb.ReadClipboard()
		}
	} else {
		text, err = s.clipFetch(clipRef{r.Origin, r.Seq})
	}
	_ = p.send(proto.TClipData, proto.EncodeClipData(clipAnswer(r.Req, text, err)))
}
