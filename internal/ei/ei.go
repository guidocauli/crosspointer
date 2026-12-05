package ei

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// Role is the kind of ei client.
type Role uint32

// Roles.
const (
	Receiver Role = 1 // receives input captured by the compositor (InputCapture)
	Sender   Role = 2 // sends input to the compositor (RemoteDesktop)
)

// Region is a part of the desktop a device can address, in logical pixels.
type Region struct {
	X, Y, W, H uint32
	Scale      float32
}

// Kind of a received event.
type Kind uint8

// Event kinds (Receiver role).
const (
	Motion Kind = iota + 1 // relative motion X,Y
	MotionAbsolute
	Button         // Button code, Down
	Scroll         // smooth scroll X,Y
	ScrollDiscrete // wheel notches in 1/120 units, DX,DY as ints in X,Y
	Key            // keyboard key: Button = Linux evdev code, Down
)

// Event is one input event received from the compositor.
type Event struct {
	Kind   Kind
	X, Y   float64
	Button uint32
	Down   bool
}

// interface names
const (
	ifConnection = "ei_connection"
	ifCallback   = "ei_callback"
	ifPingpong   = "ei_pingpong"
	ifSeat       = "ei_seat"
	ifDevice     = "ei_device"
	ifPointer    = "ei_pointer"
	ifPointerAbs = "ei_pointer_absolute"
	ifScroll     = "ei_scroll"
	ifButton     = "ei_button"
	ifKeyboard   = "ei_keyboard"
)

// the interfaces announced in the handshake (all at version 1)
var announce = []string{ifConnection, ifCallback, ifPingpong, ifSeat, ifDevice, ifPointer, ifPointerAbs, ifScroll, ifButton, ifKeyboard}

// Event signatures (EIS -> client), by interface and opcode.
var evSig = map[string]map[uint32]string{
	"ei_handshake": {0: "u", 1: "su", 2: "uUu"},
	ifConnection:   {0: "uus", 1: "Uu", 2: "uU", 3: "Uu"},
	ifCallback:     {0: "U"},
	ifSeat:         {0: "u", 1: "s", 2: "Us", 3: "", 4: "Uu"},
	ifDevice:       {0: "u", 1: "s", 2: "u", 3: "ff", 4: "uuuuf", 5: "Usu", 6: "", 7: "u", 8: "u", 9: "uu", 10: "u", 11: "uU", 12: "s"},
	ifPointer:      {0: "u", 1: "ff"},
	ifPointerAbs:   {0: "u", 1: "ff"},
	ifScroll:       {0: "u", 1: "ff", 2: "ii", 3: "uuu"},
	ifButton:       {0: "u", 1: "uu"},
	// keymap carries a file descriptor out of band, so it has no body arguments
	// beyond type and size; we use the evdev codes and ignore the map
	ifKeyboard: {0: "u", 1: "uu", 2: "uu", 3: "uuuuu"},
}

type device struct {
	id        uint64
	name      string
	typ       uint32
	regions   []Region
	ifaces    map[string]uint64 // interface name -> object id
	resumed   bool
	emulating bool
	ready     bool // ei_device.done seen
}

// Client is a connected ei client.
type Client struct {
	conn net.Conn
	role Role

	wmu sync.Mutex // serializes writes

	mu      sync.Mutex
	objs    map[uint64]string // object id -> interface
	conObj  uint64
	devs    map[uint64]*device
	seatCap map[uint64]map[string]uint64 // seat -> interface -> capability mask
	serial  uint32
	seq     uint32
	subs    map[uint64]*device // sub-object id -> device
	changed chan struct{}      // pulsed when devices or their state change
	events  chan Event
	closed  chan struct{}
	err     error
}

// Connect performs the handshake on conn and starts reading. name identifies the
// program to the compositor.
func Connect(conn net.Conn, role Role, name string) (*Client, error) {
	c := &Client{
		conn: conn, role: role,
		objs:    map[uint64]string{0: "ei_handshake"},
		devs:    map[uint64]*device{},
		seatCap: map[uint64]map[string]uint64{},
		subs:    map[uint64]*device{},
		changed: make(chan struct{}, 1),
		events:  make(chan Event, 1024),
		closed:  make(chan struct{}),
	}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	// 1. the EIS announces its handshake version (and possibly interface versions)
	for got := false; !got; {
		m, err := readMsg(conn, c.sig)
		if err != nil {
			return nil, fmt.Errorf("ei handshake: %w", err)
		}
		if m.obj == 0 && m.opcode == 0 {
			got = true
		}
	}
	// 2. answer and finish
	c.send(0, 0, func(e *enc) { e.u32(1) })
	c.send(0, 2, func(e *enc) { e.u32(uint32(role)) })
	c.send(0, 3, func(e *enc) { e.str(name) })
	for _, n := range announce {
		n := n
		c.send(0, 4, func(e *enc) { e.str(n); e.u32(1) })
	}
	if err := c.send(0, 1, nil); err != nil {
		return nil, err
	}
	// 3. wait for the connection object
	for c.conObj == 0 {
		m, err := readMsg(conn, c.sig)
		if err != nil {
			return nil, fmt.Errorf("ei handshake: %w", err)
		}
		if m.obj == 0 && m.opcode == 2 {
			c.conObj = m.args[1].(uint64)
			c.objs[c.conObj] = ifConnection
			c.serial = m.args[0].(uint32)
		}
	}
	_ = conn.SetDeadline(time.Time{})
	go c.loop()
	return c, nil
}

func (c *Client) sig(obj uint64, opcode uint32) (string, bool) {
	c.mu.Lock()
	name := c.objs[obj]
	c.mu.Unlock()
	s, ok := evSig[name][opcode]
	return s, ok
}

func (c *Client) send(obj uint64, opcode uint32, body func(*enc)) error {
	b := pack(obj, opcode, body)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err := c.conn.Write(b)
	return err
}

func (c *Client) pulse() {
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (c *Client) fail(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
		close(c.closed)
	}
	c.mu.Unlock()
	_ = c.conn.Close()
	c.pulse()
}

// Err returns why the connection ended (nil while it is up).
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Done is closed when the connection ends.
func (c *Client) Done() <-chan struct{} { return c.closed }

// Close disconnects.
func (c *Client) Close() error {
	c.mu.Lock()
	con := c.conObj
	c.mu.Unlock()
	if con != 0 {
		_ = c.send(con, 1, nil) // ei_connection.disconnect
	}
	c.fail(errors.New("closed"))
	return nil
}

// Events delivers received input (Receiver role). It is closed when the connection ends.
func (c *Client) Events() <-chan Event { return c.events }

func (c *Client) loop() {
	defer close(c.events)
	for {
		m, err := readMsg(c.conn, c.sig)
		if err != nil {
			c.fail(err)
			return
		}
		c.handle(m)
	}
}

func (c *Client) handle(m *msg) {
	c.mu.Lock()
	name := c.objs[m.obj]
	c.mu.Unlock()
	if m.args == nil && evSig[name][m.opcode] != "" {
		return
	}
	switch name {
	case ifConnection:
		switch m.opcode {
		case 0: // disconnected
			c.fail(fmt.Errorf("disconnected by the compositor (reason %d): %v", m.args[1], m.args[2]))
		case 1: // seat
			c.mu.Lock()
			c.objs[m.args[0].(uint64)] = ifSeat
			c.seatCap[m.args[0].(uint64)] = map[string]uint64{}
			c.mu.Unlock()
		case 3: // ping: answer with ei_pingpong.done
			id := m.args[0].(uint64)
			c.mu.Lock()
			c.objs[id] = ifPingpong
			c.mu.Unlock()
			_ = c.send(id, 0, func(e *enc) { e.u64(0) })
		}
	case ifSeat:
		c.handleSeat(m)
	case ifDevice:
		c.handleDevice(m)
	case ifPointer:
		if m.opcode == 1 {
			c.emit(Event{Kind: Motion, X: float64(m.args[0].(float32)), Y: float64(m.args[1].(float32))})
		}
	case ifPointerAbs:
		if m.opcode == 1 {
			c.emit(Event{Kind: MotionAbsolute, X: float64(m.args[0].(float32)), Y: float64(m.args[1].(float32))})
		}
	case ifButton:
		if m.opcode == 1 {
			c.emit(Event{Kind: Button, Button: m.args[0].(uint32), Down: m.args[1].(uint32) == 1})
		}
	case ifKeyboard:
		if m.opcode == 2 {
			c.emit(Event{Kind: Key, Button: m.args[0].(uint32), Down: m.args[1].(uint32) == 1})
		}
	case ifScroll:
		switch m.opcode {
		case 1:
			c.emit(Event{Kind: Scroll, X: float64(m.args[0].(float32)), Y: float64(m.args[1].(float32))})
		case 2:
			c.emit(Event{Kind: ScrollDiscrete, X: float64(m.args[0].(int32)), Y: float64(m.args[1].(int32))})
		}
	}
}

func (c *Client) emit(e Event) {
	select {
	case c.events <- e:
	default: // slow consumer: drop rather than block the protocol
	}
}

func (c *Client) handleSeat(m *msg) {
	switch m.opcode {
	case 2: // capability
		c.mu.Lock()
		c.seatCap[m.obj][m.args[1].(string)] = m.args[0].(uint64)
		c.mu.Unlock()
	case 3: // done: bind to the capabilities we use
		c.mu.Lock()
		var mask uint64
		for _, n := range []string{ifPointer, ifPointerAbs, ifButton, ifScroll, ifKeyboard} {
			mask |= c.seatCap[m.obj][n]
		}
		c.mu.Unlock()
		_ = c.send(m.obj, 1, func(e *enc) { e.u64(mask) })
	case 4: // device
		id := m.args[0].(uint64)
		c.mu.Lock()
		c.objs[id] = ifDevice
		c.devs[id] = &device{id: id, ifaces: map[string]uint64{}}
		c.mu.Unlock()
	case 0: // destroyed
	}
}

func (c *Client) handleDevice(m *msg) {
	c.mu.Lock()
	d := c.devs[m.obj]
	if d == nil {
		c.mu.Unlock()
		return
	}
	switch m.opcode {
	case 1:
		d.name = m.args[0].(string)
	case 2:
		d.typ = m.args[0].(uint32)
	case 4:
		d.regions = append(d.regions, Region{m.args[0].(uint32), m.args[1].(uint32), m.args[2].(uint32), m.args[3].(uint32), m.args[4].(float32)})
	case 5: // interface
		id, name := m.args[0].(uint64), m.args[1].(string)
		c.objs[id] = name
		d.ifaces[name] = id
		c.subs[id] = d
	case 6: // done
		d.ready = true
	case 7: // resumed
		c.serial = m.args[0].(uint32)
		d.resumed = true
		c.startEmulatingLocked(d)
	case 8: // paused
		d.resumed, d.emulating = false, false
	case 9, 10, 11: // receiver: start/stop emulating, frame
		if m.opcode != 11 {
			c.serial = m.args[0].(uint32)
		}
	case 0:
		delete(c.devs, m.obj)
	}
	c.mu.Unlock()
	c.pulse()
}

// startEmulatingLocked tells the EIS that a sender device is about to produce events.
func (c *Client) startEmulatingLocked(d *device) {
	if c.role != Sender || d.emulating || !d.ready {
		return
	}
	d.emulating = true
	c.seq++
	serial, seq := c.serial, c.seq
	_ = c.send(d.id, 1, func(e *enc) { e.u32(serial); e.u32(seq) }) // synchronous: it must precede the first event
}

// WaitReady blocks until a sender device with the given capability can take
// events (or the timeout / connection end).
func (c *Client) WaitReady(timeout time.Duration, iface ...string) error {
	if len(iface) == 0 {
		iface = []string{ifPointer}
	}
	deadline := time.After(timeout)
	for {
		c.mu.Lock()
		ok := true
		for _, n := range iface {
			if d := c.deviceFor(n); d == nil || !d.resumed {
				ok = false
			}
		}
		for _, d := range c.devs { // a device resumed before its done: start now
			if d.resumed && d.ready {
				c.startEmulatingLocked(d)
			}
		}
		err := c.err
		c.mu.Unlock()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		select {
		case <-c.changed:
		case <-deadline:
			return errors.New("ei: no usable input device offered by the compositor")
		case <-c.closed:
		}
	}
}

// deviceFor returns a device offering iface (mu held).
func (c *Client) deviceFor(iface string) *device {
	for _, d := range c.devs {
		if _, ok := d.ifaces[iface]; ok {
			return d
		}
	}
	return nil
}

// HasAbsolute reports whether the compositor offers an absolute pointer.
func (c *Client) HasAbsolute() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deviceFor(ifPointerAbs) != nil
}

// Regions returns the regions of the absolute pointer device (the screens the
// compositor lets us address), or of any pointer device as a fallback.
func (c *Client) Regions() []Region {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range []string{ifPointerAbs, ifPointer} {
		if d := c.deviceFor(n); d != nil && len(d.regions) > 0 {
			return append([]Region(nil), d.regions...)
		}
	}
	return nil
}

// emit one request on a sub-object followed by a frame of its device.
func (c *Client) frame(iface string, opcode uint32, body func(*enc)) error {
	c.mu.Lock()
	d := c.deviceFor(iface)
	if d == nil || !d.resumed {
		c.mu.Unlock()
		return fmt.Errorf("ei: no %s device ready", iface)
	}
	c.startEmulatingLocked(d)
	obj, dev, serial := d.ifaces[iface], d.id, c.serial
	c.mu.Unlock()
	if err := c.send(obj, opcode, body); err != nil {
		return err
	}
	ts := uint64(time.Now().UnixMicro())
	return c.send(dev, 3, func(e *enc) { e.u32(serial); e.u64(ts) })
}

// MotionRelative moves the pointer by (dx,dy) logical pixels.
func (c *Client) MotionRelative(dx, dy float32) error {
	return c.frame(ifPointer, 1, func(e *enc) { e.f32(dx); e.f32(dy) })
}

// MotionAbsolute puts the pointer at (x,y) in the compositor's logical space.
func (c *Client) MotionAbsolute(x, y float32) error {
	return c.frame(ifPointerAbs, 1, func(e *enc) { e.f32(x); e.f32(y) })
}

// Button presses or releases a button (Linux evdev code, BTN_LEFT = 0x110).
func (c *Client) Button(code uint32, down bool) error {
	st := uint32(0)
	if down {
		st = 1
	}
	return c.frame(ifButton, 1, func(e *enc) { e.u32(code); e.u32(st) })
}

// ScrollDiscrete scrolls by wheel notches in 1/120 units (positive = down/right).
func (c *Client) ScrollDiscrete(dx, dy int32) error {
	return c.frame(ifScroll, 2, func(e *enc) { e.i32(dx); e.i32(dy) })
}

// Key presses or releases a keyboard key (Linux evdev code, KEY_A = 30).
func (c *Client) Key(code uint32, down bool) error {
	st := uint32(0)
	if down {
		st = 1
	}
	return c.frame(ifKeyboard, 1, func(e *enc) { e.u32(code); e.u32(st) })
}

// HasKeyboard reports whether the compositor offers a keyboard device.
func (c *Client) HasKeyboard() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deviceFor(ifKeyboard) != nil
}
