package engine

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/proto"
)

// ClientOptions configures a Client.
type ClientOptions struct {
	SelfID  string
	Name    string
	Backend input.Backend
	Tick    time.Duration
	Logf    Logf
	// OnState is called when the connection or cursor ownership changes.
	OnState func(connected, active bool)
}

// Client is the role of a computer that receives the cursor.
type Client struct {
	o ClientOptions

	mu       sync.Mutex
	layout   *geom.Layout
	active   bool
	armed    bool
	moves    []moveSample // recent forwarded motion, for the edge push
	lastEdge time.Time
	pressed  map[input.Button]bool

	startOnce sync.Once
	startErr  error
}

// NewClient creates a Client.
func NewClient(o ClientOptions) *Client {
	if o.Tick <= 0 {
		o.Tick = 4 * time.Millisecond
	}
	return &Client{o: o, pressed: map[input.Button]bool{}}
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
	// the backend is started once: a Client reconnects many times
	c.startOnce.Do(func() { c.startErr = c.o.Backend.Start() })
	if c.startErr != nil {
		return c.startErr
	}
	mons, err := c.o.Backend.Monitors()
	if err != nil {
		return err
	}
	pc := proto.NewConn(nc)
	hello := proto.Hello{Version: proto.Version, NodeID: c.o.SelfID, Name: c.o.Name, Monitors: mons}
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
	c.o.Logf.F("connected to source %s", sh.Name)
	c.state(true, false)
	defer c.state(false, false)
	defer c.releaseAll()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { <-ctx.Done(); nc.Close() }()
	go c.watch(ctx, pc)

	for {
		_ = nc.SetReadDeadline(time.Now().Add(30 * time.Second))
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
		if err := c.o.Backend.Warp(v[0], v[1]); err != nil && err != input.ErrUnsupported {
			c.o.Logf.F("warp: %v", err)
		}
		c.mu.Lock()
		c.active, c.armed, c.moves = true, false, nil
		c.mu.Unlock()
		c.state(true, true)
	case proto.TLeave:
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
		return c.o.Backend.Move(v[0], v[1])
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
		return c.o.Backend.Press(btn, down)
	case proto.TScroll:
		v, err := proto.ParseInts(b, 2)
		if err != nil {
			return err
		}
		return c.o.Backend.Wheel(v[0], v[1])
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
	c.mu.Unlock()
	for _, b := range held {
		_ = c.o.Backend.Press(b, false)
	}
}

// watch sends keepalives and reports when the cursor pushes against an edge.
func (c *Client) watch(ctx context.Context, pc *proto.Conn) {
	tick := time.NewTicker(c.o.Tick)
	ping := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			if pc.Write(proto.TPing, nil) != nil {
				return
			}
		case <-tick.C:
			c.mu.Lock()
			if !c.active || c.layout == nil {
				c.mu.Unlock()
				continue
			}
			x, y, ok := c.o.Backend.Position()
			if !ok {
				c.mu.Unlock()
				continue
			}
			send := c.edgePush(x, y, time.Now())
			c.mu.Unlock()
			if send != nil {
				if pc.Write(proto.TEdge, proto.Ints(x, y, int(*send))) != nil {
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
