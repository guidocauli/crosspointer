package engine

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/proto"
)

// ClientOptions configures a Client.
type ClientOptions struct {
	// Debug adds the routine events to the log (the cursor arriving and leaving).
	Debug bool
	// Clipboard is the system clipboard; nil: the backend's, if it has one.
	Clipboard input.Clipboard
	// ShareClipboard: the clipboard follows the copies, moved when pasted.
	ShareClipboard bool
	SelfID         string
	Name           string
	Backend        input.Backend
	// AcceptKeyboard lets the source type on this computer (keystrokes are
	// injected while the cursor is here). Off by default: injected keys are a
	// much stronger power than injected mouse movement.
	AcceptKeyboard bool
	Tick           time.Duration
	Logf           Logf
	// OnState is called when the connection or cursor ownership changes.
	OnState func(connected, active bool)
	// SourceID is the node id of the one source this client belongs to; empty
	// means "the first one that answers", reported through OnSource so the
	// caller can keep it. A different source answering is refused.
	SourceID string
	OnSource func(id string)
}

// Client is the role of a computer that receives the cursor.
type Client struct {
	o ClientOptions

	clipSrc    bool       // the connected source shares the clipboard (under mu)
	clipLocal  uint64     // copies made on this computer (under mu)
	clipUnsent bool       // a local copy the source was not told about (under mu)
	clipWant   clipRef    // the newest copy announced by the source (under mu)
	clipOfMu   sync.Mutex // one offer at a time, the newest
	clipWait   clipWaiter
	clipFailed atomic.Bool // the clipboard could not be watched: not shared

	mu       sync.Mutex
	layout   *geom.Layout
	active   bool
	armed    bool
	moves    []moveSample // recent forwarded motion, for the edge push
	lastEdge time.Time
	pressed  map[input.Button]bool
	keysDown map[uint16]bool // keys the source left pressed
	keyErr   bool            // an injection error was already logged for this visit
	injErr   bool            // a mouse injection error was already logged for this visit
	nc       net.Conn        // current connection (for write deadlines)
	pc       *proto.Conn

	startMu sync.Mutex
	started bool

	inj injector // injection runs here, off the network reader
}

// NewClient creates a Client.
func NewClient(o ClientOptions) *Client {
	if o.Tick <= 0 {
		o.Tick = 4 * time.Millisecond
	}
	c := &Client{o: o, pressed: map[input.Button]bool{}, keysDown: map[uint16]bool{}}
	c.inj.init()
	go c.inj.run()
	return c
}

// Active reports whether the cursor is currently on this computer, driven by the source.
func (c *Client) Active() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.active }

// Run talks to the source over an established connection until it ends.
func (c *Client) Run(ctx context.Context, nc net.Conn) error {
	defer nc.Close()
	if tc, ok := nc.(*tls.Conn); ok {
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err != nil {
			return err
		}
	}
	if err := c.Prepare(); err != nil {
		return &LocalError{err}
	}
	mons, err := c.o.Backend.Monitors()
	if err != nil {
		return err
	}
	pc := proto.NewConn(nc)
	hello := proto.Hello{Version: proto.Version, NodeID: c.o.SelfID, Name: c.o.Name, Monitors: mons, Keyboard: c.accepts(), Clipboard: c.clipOn(), Role: proto.RoleClient}
	if err := pc.WriteJSON(proto.THello, hello); err != nil {
		return err
	}
	_ = nc.SetReadDeadline(time.Now().Add(10 * time.Second))
	t, b, err := pc.Read()
	if err != nil {
		return err
	}
	if t != proto.THello {
		return fmt.Errorf("expected hello, got frame %d", t)
	}
	var sh proto.Hello
	if err := json.Unmarshal(b, &sh); err != nil {
		return err
	}
	if sh.Role == proto.RoleClient {
		return fmt.Errorf("%q is a client, not a source: wrong address?", sh.Name)
	}
	if want := c.o.SourceID; want != "" && sh.NodeID != want {
		return fmt.Errorf("%q (%s) answers where the source of this client should be: there is one source, and this client is bound to another computer (change the source address to rebind)", sh.Name, sh.NodeID)
	}
	if c.o.SourceID == "" && c.o.OnSource != nil && sh.NodeID != "" {
		c.o.SourceID = sh.NodeID
		c.o.OnSource(sh.NodeID)
	}
	kb := "off (keyboard option off here)"
	switch {
	case c.accepts() && sh.Keyboard:
		kb = "the source types here while the cursor is here"
	case c.accepts():
		kb = "accepted here, but the source does not share it"
	case c.o.AcceptKeyboard:
		kb = "off (this input backend cannot type)"
	}
	c.o.Logf.F("connected to source %s, keyboard: %s", sh.Name, kb)
	c.mu.Lock()
	c.clipSrc = sh.Clipboard && c.clipOn()
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.clipSrc = false
		c.mu.Unlock()
	}()
	c.state(true, false)
	defer c.state(false, false)
	defer c.releaseAll()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { <-ctx.Done(); nc.Close() }()
	c.mu.Lock()
	c.nc, c.pc = nc, pc
	unsent, seq := c.clipUnsent && c.clipSrc, c.clipLocal
	if unsent {
		c.clipUnsent = false
	}
	c.mu.Unlock()
	if unsent { // copied here while not connected
		_ = c.write(pc, proto.TClipAnnounce, mustJSON(proto.ClipAnnounce{Origin: c.o.SelfID, Seq: seq}))
	}
	go c.watch(ctx, pc)
	go c.keepalive(ctx, pc)

	for {
		_ = nc.SetReadDeadline(time.Now().Add(readTimeout))
		t, b, err := pc.Read()
		if err != nil {
			return err
		}
		if err := c.handle(t, b); err != nil {
			return err
		}
	}
}

func (c *Client) state(connected, active bool) {
	if c.o.OnState != nil {
		c.o.OnState(connected, active)
	}
}

func (c *Client) handle(t proto.Type, b []byte) error {
	switch t {
	case proto.TLayout:
		var l geom.Layout
		if err := json.Unmarshal(b, &l); err != nil {
			return err
		}
		c.mu.Lock()
		c.layout = &l
		c.mu.Unlock()
	case proto.TEnter:
		v, err := proto.ParseInts(b, 2)
		if err != nil {
			return err
		}
		c.inj.do(func() {
			if err := c.o.Backend.Warp(v[0], v[1]); err != nil && err != input.ErrUnsupported {
				c.o.Logf.F("warp: %v", err)
			}
		})
		c.mu.Lock()
		c.active, c.armed, c.moves, c.keyErr, c.injErr = true, false, nil, false, false
		c.mu.Unlock()
		c.o.Logf.D(c.o.Debug, "cursor here (%d,%d)", v[0], v[1])
		c.state(true, true)
	case proto.TLeave:
		c.o.Logf.D(c.o.Debug, "cursor left")
		c.releaseAll()
		c.mu.Lock()
		c.active = false
		c.mu.Unlock()
		c.state(true, false)
	case proto.TMotion:
		v, err := proto.ParseInts(b, 2)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.noteMotion(v[0], v[1], time.Now())
		c.mu.Unlock()
		c.inj.move(v[0], v[1], func(dx, dy int) { c.injected("move", c.o.Backend.Move(dx, dy)) })
	case proto.TButton:
		if len(b) != 2 {
			return fmt.Errorf("bad button frame")
		}
		btn, down := input.Button(b[0]), b[1] == 1
		c.mu.Lock()
		if down {
			c.pressed[btn] = true
		} else {
			delete(c.pressed, btn)
		}
		c.mu.Unlock()
		c.inj.do(func() { c.injected("button", c.o.Backend.Press(btn, down)) })
	case proto.TScroll:
		v, err := proto.ParseInts(b, 2)
		if err != nil {
			return err
		}
		c.inj.do(func() { c.injected("wheel", c.o.Backend.Wheel(v[0], v[1])) })
	case proto.TClipAnnounce:
		var a proto.ClipAnnounce
		if json.Unmarshal(b, &a) == nil && a.Origin != c.o.SelfID {
			c.clipOffer(clipRef{a.Origin, a.Seq})
		}
		return nil
	case proto.TClipRequest:
		var r proto.ClipRequest
		if json.Unmarshal(b, &r) == nil {
			go c.serveClip(r)
		}
		return nil
	case proto.TClipData:
		if d, err := proto.DecodeClipData(b); err == nil {
			c.clipWait.deliver(d)
		}
		return nil
	case proto.TPing:
		if len(b) > 0 { // the source measures the round trip: answer at once
			c.mu.Lock()
			pc := c.pc
			c.mu.Unlock()
			if pc != nil {
				_ = c.write(pc, proto.TPong, b)
			}
		}
		return nil
	case proto.TBye:
		if len(b) > 0 {
			return fmt.Errorf("the source closed the connection: %s", b)
		}
		return fmt.Errorf("the source closed the connection")
	case proto.TKey:
		code, down, err := proto.ParseKey(b)
		if err != nil {
			return err
		}
		kb, ok := c.o.Backend.(input.Keyboard)
		c.mu.Lock()
		active := c.active
		c.mu.Unlock()
		// only while the cursor is here, and only if the user allowed it
		if !ok || !c.o.AcceptKeyboard || !active {
			return nil
		}
		c.mu.Lock()
		if down {
			c.keysDown[code] = true
		} else {
			delete(c.keysDown, code)
		}
		c.mu.Unlock()
		c.inj.do(func() {
			if err := kb.Key(code, down); err != nil && err != input.ErrUnsupported {
				c.mu.Lock()
				first := !c.keyErr
				c.keyErr = true
				c.mu.Unlock()
				if first { // once per visit: a client that cannot type would flood the log
					c.o.Logf.F("keyboard: cannot type here (%v): the mouse works, the keys are lost", err)
				}
			}
		})
	}
	return nil
}

// releaseAll releases any button the source left pressed on this computer.
func (c *Client) releaseAll() {
	c.mu.Lock()
	var held []input.Button
	for b := range c.pressed {
		held = append(held, b)
	}
	c.pressed = map[input.Button]bool{}
	var keys []uint16
	for k := range c.keysDown {
		keys = append(keys, k)
	}
	c.keysDown = map[uint16]bool{}
	c.mu.Unlock()
	c.inj.do(func() {
		for _, b := range held {
			_ = c.o.Backend.Press(b, false)
		}
		if kb, ok := c.o.Backend.(input.Keyboard); ok {
			for _, k := range keys {
				_ = kb.Key(k, false)
			}
		}
	})
	c.inj.wait()
}

// watch sends keepalives and reports when the cursor pushes against an edge.
func (c *Client) watch(ctx context.Context, pc *proto.Conn) {
	tick := time.NewTicker(c.o.Tick)
	defer tick.Stop()
	var lastLook time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.mu.Lock()
			now := time.Now()
			c.prune(now)
			// only a moving cursor can push against an edge: no polling (and no
			// round trip to the compositor) while it stands still
			if !c.active || c.layout == nil {
				c.mu.Unlock()
				continue
			}
			// still: a slow look is enough (the cursor may be moved by a local
			// pointer); moving: every tick
			still := len(c.moves) == 0
			c.mu.Unlock()
			if still && now.Sub(lastLook) < 100*time.Millisecond {
				continue
			}
			lastLook = now
			c.inj.wait() // the position after the injected motion
			x, y, ok := c.o.Backend.Position()
			if !ok {
				continue
			}
			c.mu.Lock()
			var send *geom.Dir
			if c.active && c.layout != nil {
				send = c.edgePush(x, y, time.Now())
			}
			c.mu.Unlock()
			if send != nil {
				if c.write(pc, proto.TEdge, proto.Ints(x, y, int(*send))) != nil {
					return
				}
			}
		}
	}
}

// pushWindow is how far back the forwarded motion counts as "the user is pushing".
const pushWindow = 120 * time.Millisecond

type moveSample struct {
	t      time.Time
	dx, dy int
}

// noteMotion records one forwarded motion packet (c.mu held).
func (c *Client) noteMotion(dx, dy int, now time.Time) {
	c.moves = append(c.moves, moveSample{now, dx, dy})
	c.prune(now)
}

func (c *Client) prune(now time.Time) {
	i := 0
	for i < len(c.moves) && now.Sub(c.moves[i].t) > pushWindow {
		i++
	}
	if i > 0 {
		c.moves = append(c.moves[:0], c.moves[i:]...)
	}
}

// netMotion is the motion of the last pushWindow along direction (vx,vy).
func (c *Client) netMotion(vx, vy int, now time.Time) int {
	c.prune(now)
	n := 0
	for _, m := range c.moves {
		n += m.dx*vx + m.dy*vy
	}
	return n
}

// edgePush decides, with the cursor at (x,y), whether the user is pushing
// against an edge that leads to another computer (c.mu held). The push is the net
// motion over the last pushWindow, not the last packet alone: a mouse that
// jitters sideways while the user pushes still counts. Only after the cursor
// has left the edge (or moved clearly away from it) is it armed again, so the
// cursor that has just arrived does not bounce straight back.
func (c *Client) edgePush(x, y int, now time.Time) *geom.Dir {
	var send *geom.Dir
	live := false
	for _, d := range c.layout.EdgeDirs(c.o.SelfID, x, y) {
		if _, ok := c.layout.Neighbor(c.o.SelfID, x, y, d); !ok {
			continue
		}
		live = true
		vx, vy := dirVec(d)
		n := c.netMotion(vx, vy, now)
		if n <= -4 {
			c.armed = true // moving away from the edge counts as leaving it
		}
		if c.armed && n >= 2 && now.Sub(c.lastEdge) > 30*time.Millisecond {
			dd := d
			send = &dd
		}
	}
	if !live {
		c.armed = true
	}
	if send != nil {
		c.lastEdge = now
		c.moves = nil
	}
	return send
}

func dirVec(d geom.Dir) (int, int) {
	switch d {
	case geom.Left:
		return -1, 0
	case geom.Right:
		return 1, 0
	case geom.Up:
		return 0, -1
	}
	return 0, 1
}

// accepts reports whether keystrokes from the source will be injected here.
func (c *Client) accepts() bool {
	_, ok := c.o.Backend.(input.Keyboard)
	return ok && c.o.AcceptKeyboard
}

// Timeouts of a session. A peer that sends nothing for readTimeout is gone;
// both sides ping every couple of seconds, so this only trips on a dead link.
const (
	readTimeout  = 45 * time.Second
	writeTimeout = 15 * time.Second
)

// write sends a frame with a deadline, so a stuck link cannot block forever.
func (c *Client) write(pc *proto.Conn, t proto.Type, b []byte) error {
	c.mu.Lock()
	nc := c.nc
	c.mu.Unlock()
	if nc != nil {
		_ = nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	}
	return pc.Write(t, b)
}

// keepalive pings the source on its own goroutine: a slow backend call in the
// position watcher must never starve it.
func (c *Client) keepalive(ctx context.Context, pc *proto.Conn) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := c.write(pc, proto.TPing, nil); err != nil {
				c.o.Logf.F("keepalive: %v", err)
				c.mu.Lock()
				nc := c.nc
				c.mu.Unlock()
				if nc != nil {
					_ = nc.Close() // the reader notices and the client reconnects
				}
				return
			}
		}
	}
}

// injected reports an input injection error without ending the session: a
// backend hiccup must not disconnect the computers. Logged once per visit.
func (c *Client) injected(what string, err error) {
	if err == nil || err == input.ErrUnsupported {
		return
	}
	c.mu.Lock()
	first := !c.injErr
	c.injErr = true
	c.mu.Unlock()
	if first {
		c.o.Logf.F("%s: %v (the session goes on)", what, err)
	}
}

// LocalError is a problem of this computer (its input backend), not of the link:
// reconnecting does not help until it is fixed.
type LocalError struct{ Err error }

func (e *LocalError) Error() string { return e.Err.Error() }
func (e *LocalError) Unwrap() error { return e.Err }

// Prepare starts the input backend, once it works: a failure (missing
// permissions, compositor not ready...) is tried again at the next call, so
// fixing it does not need a restart. Call it before connecting.
func (c *Client) Prepare() error {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if c.started {
		return nil
	}
	if err := c.o.Backend.Start(); err != nil {
		return err
	}
	c.started = true
	c.clipWatch()
	if c.o.AcceptKeyboard {
		if pr, ok := c.o.Backend.(input.KeyboardProber); ok {
			if err := pr.ProbeKeyboard(); err != nil {
				c.o.Logf.F("keyboard: cannot type here: %v", err)
			}
		}
	}
	return nil
}

// clipOn reports whether this client shares the clipboard.
// clipboard returns the system clipboard, if this computer reaches one.
func (c *Client) clipboard() (input.Clipboard, bool) {
	if c.o.Clipboard != nil {
		return c.o.Clipboard, true
	}
	cb, ok := c.o.Backend.(input.Clipboard)
	return cb, ok
}

func (c *Client) clipOn() bool {
	_, ok := c.clipboard()
	return ok && c.o.ShareClipboard && !c.clipFailed.Load()
}

// clipWatch tells the source about the copies made here (just "there is a new
// one": the text stays here until someone pastes it).
func (c *Client) clipWatch() {
	if !c.o.ShareClipboard {
		return
	}
	cb, ok := c.clipboard()
	if !ok {
		c.o.Logf.F("clipboard: not shared, the %s input backend cannot reach it yet", c.o.Backend.Name())
		return
	}
	err := cb.WatchClipboard(func() {
		c.mu.Lock()
		c.clipLocal++
		seq, on, pc := c.clipLocal, c.clipSrc, c.pc
		c.clipWant = clipRef{}
		c.mu.Unlock()
		if !on || pc == nil || c.write(pc, proto.TClipAnnounce, mustJSON(proto.ClipAnnounce{Origin: c.o.SelfID, Seq: seq})) != nil {
			c.mu.Lock()
			c.clipUnsent = true // told at the next connection
			c.mu.Unlock()
		}
	})
	if err != nil {
		c.clipFailed.Store(true)
		c.o.Logf.F("clipboard: not shared, it cannot be watched here: %v", err)
		return
	}
	c.o.Logf.F("clipboard: shared (text, moved over the network only when pasted)")
}

// clipOffer makes the local clipboard promise the copy l, fetched at the paste.
func (c *Client) clipOffer(l clipRef) {
	cb, ok := c.clipboard()
	if !ok || !c.clipOn() {
		return
	}
	c.mu.Lock()
	c.clipWant = l
	c.mu.Unlock()
	go func() {
		c.clipOfMu.Lock()
		defer c.clipOfMu.Unlock()
		c.mu.Lock()
		newest := c.clipWant == l
		c.mu.Unlock()
		if !newest {
			return // a newer copy was announced, or one was made here
		}
		err := cb.OfferClipboard(func() (string, error) {
			c.mu.Lock()
			on, pc := c.clipSrc, c.pc
			c.mu.Unlock()
			if !on || pc == nil {
				return "", errors.New("clipboard: not connected to the source")
			}
			return c.clipWait.ask(l.origin, l.seq, func(r proto.ClipRequest) error {
				return c.write(pc, proto.TClipRequest, mustJSON(r))
			})
		})
		if err != nil {
			c.o.Logf.F("clipboard: %v", err)
		}
	}()
}

// serveClip answers the source, which asks for the text copied here.
func (c *Client) serveClip(r proto.ClipRequest) {
	var text string
	err := errors.New("no clipboard here")
	if cb, ok := c.clipboard(); ok {
		text, err = cb.ReadClipboard()
	}
	c.mu.Lock()
	pc := c.pc
	c.mu.Unlock()
	if pc != nil {
		_ = c.write(pc, proto.TClipData, proto.EncodeClipData(clipAnswer(r.Req, text, err)))
	}
}
