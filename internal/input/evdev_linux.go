//go:build linux

package input

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// PositionSource lets a compositor-specific adapter provide what raw evdev
// cannot: the real cursor position, the monitor list and an absolute warp.
type PositionSource interface {
	Name() string
	Monitors() ([]geom.Monitor, error)
	Position() (x, y int, ok bool)
	Warp(x, y int) error
}

// Evdev is the compositor independent Linux backend (X11 or Wayland): it reads
// the physical mouse from /dev/input, grabs it exclusively while the cursor is on
// another computer, and injects events through /dev/uinput.
//
// Raw evdev carries relative motion only. Unless a PositionSource is available,
// the cursor position is estimated by summing the deltas and clamping to the
// monitors; this is exact only with a flat pointer acceleration profile.
type Evdev struct {
	src    PositionSource
	mons   []geom.Monitor
	events chan Event

	mu      sync.Mutex
	devs    []*evdevDev
	grabbed bool
	estX    float64
	estY    float64
	estInit bool

	kbds     []*evdevKbd // physical keyboards, open only while the keyboard is captured
	kgrab    bool
	kbd      *uinputDev // virtual keyboard used by Key
	wantKeys bool       // create it at Start, so the desktop has met it before the first key

	rel *uinputDev // relative pointer used by Move/Press/Wheel
	abs *uinputDev // absolute pointer used by Warp when no PositionSource can warp
}

type evdevDev struct {
	f      *os.File
	name   string
	hiRes  bool
	parent *Evdev
}

// Linux input constants (linux/input-event-codes.h).
const (
	evSyn = 0x00
	evKey = 0x01
	evRel = 0x02
	evAbs = 0x03

	relX          = 0x00
	relY          = 0x01
	relHWheel     = 0x06
	relWheel      = 0x08
	relWheelHi    = 0x0b
	relHWheelHi   = 0x0c
	btnLeft       = 0x110
	btnRight      = 0x111
	btnMiddle     = 0x112
	btnSide       = 0x113
	btnExtra      = 0x114
	btnForward    = 0x115
	btnBack       = 0x116
	keyA          = 0x1e
	absX          = 0x00
	absY          = 0x01
	synReport     = 0
	virtualName   = "crosspointer virtual pointer"
	virtualAbsNm  = "crosspointer virtual absolute pointer"
	virtualKbName = "crosspointer virtual keyboard"
	absMax        = 32767
)

type inputEvent struct {
	Time  syscall.Timeval
	Type  uint16
	Code  uint16
	Value int32
}

var inputEventSize = int(unsafe.Sizeof(inputEvent{}))

func ioc(dir, typ, nr, size uintptr) uintptr { return dir<<30 | size<<16 | typ<<8 | nr }

const (
	iocWrite = 1
	iocRead  = 2
)

func eviocgbit(ev, length uintptr) uintptr { return ioc(iocRead, 'E', 0x20+ev, length) }
func eviocgname(length uintptr) uintptr    { return ioc(iocRead, 'E', 0x06, length) }

var eviocgrab = ioc(iocWrite, 'E', 0x90, 4)

func ioctl(f *os.File, req, arg uintptr) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if cerr := rc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg)
	}); cerr != nil {
		return cerr
	}
	if errno != 0 {
		return errno
	}
	return nil
}

func testBit(b []byte, bit int) bool { return bit/8 < len(b) && b[bit/8]&(1<<(bit%8)) != 0 }

// NewEvdev builds the backend. src may be nil; monitors is used when src is nil or
// cannot list monitors, and may then not be empty.
func NewEvdev(src PositionSource, monitors []geom.Monitor) (*Evdev, error) {
	e := &Evdev{src: src, events: make(chan Event, 2048)}
	if src != nil {
		if m, err := src.Monitors(); err == nil && len(m) > 0 {
			e.mons = m
		}
	}
	if len(e.mons) == 0 {
		e.mons = monitors
	}
	if len(e.mons) == 0 {
		return nil, errors.New("evdev: monitor layout unknown; pass the screen size explicitly (e.g. --screen 1920x1080)")
	}
	return e, nil
}

// Name implements Backend.
func (e *Evdev) Name() string {
	if e.src != nil {
		return "evdev+" + e.src.Name()
	}
	return "evdev"
}

// Monitors implements Backend.
func (e *Evdev) Monitors() ([]geom.Monitor, error) {
	if e.src != nil {
		if m, err := e.src.Monitors(); err == nil && len(m) > 0 {
			return m, nil
		}
	}
	return e.mons, nil
}

func (e *Evdev) bounds() geom.Rect {
	var b geom.Rect
	for _, m := range e.mons {
		b = b.Union(m.Rect)
	}
	return b
}

// Position implements Backend.
func (e *Evdev) Position() (int, int, bool) {
	if e.src != nil {
		if x, y, ok := e.src.Position(); ok {
			return x, y, true
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.estInit {
		b := e.bounds()
		e.estX, e.estY, e.estInit = float64(b.X+b.W/2), float64(b.Y+b.H/2), true
	}
	return int(e.estX), int(e.estY), true
}

func (e *Evdev) estimate(dx, dy int) {
	b := e.bounds()
	e.mu.Lock()
	if !e.estInit {
		e.estX, e.estY, e.estInit = float64(b.X+b.W/2), float64(b.Y+b.H/2), true
	}
	e.estX = clampF(e.estX+float64(dx), float64(b.X), float64(b.X+b.W-1))
	e.estY = clampF(e.estY+float64(dy), float64(b.Y), float64(b.Y+b.H-1))
	e.mu.Unlock()
}

func clampF(v, lo, hi float64) float64 { return min(max(v, lo), hi) }

// Start implements Backend: discovers mice and the uinput devices.
func (e *Evdev) Start() error {
	paths, _ := filepath.Glob("/dev/input/event*")
	var denied bool
	for _, p := range paths {
		f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				denied = true
			}
			continue
		}
		d, ok := probe(f)
		if !ok {
			f.Close()
			continue
		}
		d.parent = e
		e.devs = append(e.devs, d)
		go d.run()
	}
	if len(e.devs) == 0 {
		if denied {
			return errors.New("evdev: no permission to read /dev/input (add the user to the 'input' group or install the udev rule)")
		}
		return errors.New("evdev: no mouse device found")
	}
	var err error
	if e.rel, err = newUinputRel(); err != nil {
		return uinputError(err)
	}
	if e.wantKeys { // not fatal: Key tries again and reports the error when a key arrives
		if k, err := newUinputKbd(); err == nil {
			e.mu.Lock()
			e.kbd = k
			e.mu.Unlock()
		}
	}
	return nil
}

// probe accepts only real mice: relative X/Y plus BTN_LEFT, and no letter keys.
func probe(f *os.File) (*evdevDev, bool) {
	name := make([]byte, 128)
	if err := ioctl(f, eviocgname(uintptr(len(name))), uintptr(unsafe.Pointer(&name[0]))); err != nil {
		return nil, false
	}
	nm := strings.TrimRight(string(name), "\x00")
	if strings.HasPrefix(nm, "crosspointer") {
		return nil, false
	}
	types := make([]byte, 4)
	if ioctl(f, eviocgbit(0, uintptr(len(types))), uintptr(unsafe.Pointer(&types[0]))) != nil {
		return nil, false
	}
	if !testBit(types, evRel) || !testBit(types, evKey) {
		return nil, false
	}
	rels := make([]byte, 4)
	if ioctl(f, eviocgbit(evRel, uintptr(len(rels))), uintptr(unsafe.Pointer(&rels[0]))) != nil {
		return nil, false
	}
	if !testBit(rels, relX) || !testBit(rels, relY) {
		return nil, false
	}
	keys := make([]byte, 96)
	if ioctl(f, eviocgbit(evKey, uintptr(len(keys))), uintptr(unsafe.Pointer(&keys[0]))) != nil {
		return nil, false
	}
	if !testBit(keys, btnLeft) || testBit(keys, keyA) {
		return nil, false
	}
	return &evdevDev{f: f, name: nm, hiRes: testBit(rels, relWheelHi)}, true
}

func (d *evdevDev) grab(on bool) error {
	v := uintptr(0)
	if on {
		v = 1
	}
	return ioctl(d.f, eviocgrab, v)
}

func (d *evdevDev) run() {
	buf := make([]byte, inputEventSize*64)
	var dx, dy, wx, wy int
	for {
		n, err := d.f.Read(buf)
		if err != nil {
			return
		}
		for off := 0; off+inputEventSize <= n; off += inputEventSize {
			ev := *(*inputEvent)(unsafe.Pointer(&buf[off]))
			switch ev.Type {
			case evRel:
				v := int(ev.Value)
				switch ev.Code {
				case relX:
					dx += v
				case relY:
					dy += v
				case relWheelHi:
					wy += v
				case relHWheelHi:
					wx += v
				case relWheel:
					if !d.hiRes {
						wy += v * 120
					}
				case relHWheel:
					if !d.hiRes {
						wx += v * 120
					}
				}
			case evKey:
				if b, ok := evButton(ev.Code); ok && ev.Value != 2 {
					d.parent.deliver(Event{Kind: ButtonEvent, Button: b, Down: ev.Value == 1})
				}
			case evSyn:
				if ev.Code != synReport {
					continue
				}
				if dx != 0 || dy != 0 {
					d.parent.deliverMotion(dx, dy)
				}
				if wx != 0 || wy != 0 {
					d.parent.deliver(Event{Kind: Scroll, DX: wx, DY: wy})
				}
				dx, dy, wx, wy = 0, 0, 0, 0
			}
		}
	}
}

func evButton(code uint16) (Button, bool) {
	switch code {
	case btnLeft:
		return Left, true
	case btnRight:
		return Right, true
	case btnMiddle:
		return Middle, true
	case btnSide, btnBack:
		return Back, true
	case btnExtra, btnForward:
		return Forward, true
	}
	return 0, false
}

func (e *Evdev) deliverMotion(dx, dy int) {
	e.mu.Lock()
	g := e.grabbed
	e.mu.Unlock()
	if g {
		e.deliver(Event{Kind: Motion, DX: dx, DY: dy})
		return
	}
	e.estimate(dx, dy)
}

func (e *Evdev) deliver(ev Event) {
	e.mu.Lock()
	g := e.grabbed
	e.mu.Unlock()
	if !g {
		return
	}
	select {
	case e.events <- ev:
	default:
	}
}

// SetGrab implements Backend.
func (e *Evdev) SetGrab(on bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if on == e.grabbed {
		return nil
	}
	var firstErr error
	for _, d := range e.devs {
		if err := d.grab(on); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if on && firstErr != nil {
		for _, d := range e.devs { // roll back: never leave the mouse half grabbed
			_ = d.grab(false)
		}
		return fmt.Errorf("evdev: grab failed: %w", firstErr)
	}
	e.grabbed = on
	return nil
}

// Events implements Backend.
func (e *Evdev) Events() <-chan Event { return e.events }

// Warp implements Backend: prefers the compositor's own warp, then falls back
// to an absolute virtual pointer (best effort, depends on the compositor).
func (e *Evdev) Warp(x, y int) error {
	if e.src != nil {
		if err := e.src.Warp(x, y); err == nil {
			// adapters that cannot read the position (Sway) rely on this estimate
			e.mu.Lock()
			e.estX, e.estY, e.estInit = float64(x), float64(y), true
			e.mu.Unlock()
			return nil
		}
	}
	if e.abs == nil {
		var err error
		if e.abs, err = newUinputAbs(); err != nil {
			return ErrUnsupported
		}
	}
	b := e.bounds()
	ax := (x - b.X) * absMax / max(b.W-1, 1)
	ay := (y - b.Y) * absMax / max(b.H-1, 1)
	if err := e.abs.write(inputEvent{Type: evAbs, Code: absX, Value: int32(ax)},
		inputEvent{Type: evAbs, Code: absY, Value: int32(ay)}); err != nil {
		return err
	}
	e.mu.Lock()
	e.estX, e.estY, e.estInit = float64(x), float64(y), true
	e.mu.Unlock()
	return nil
}

// Move implements Backend.
func (e *Evdev) Move(dx, dy int) error {
	if e.rel == nil {
		return errors.New("evdev: not started")
	}
	e.estimate(dx, dy)
	return e.rel.write(inputEvent{Type: evRel, Code: relX, Value: int32(dx)}, inputEvent{Type: evRel, Code: relY, Value: int32(dy)})
}

// Press implements Backend.
func (e *Evdev) Press(b Button, down bool) error {
	code := map[Button]uint16{Left: btnLeft, Right: btnRight, Middle: btnMiddle, Back: btnSide, Forward: btnExtra}[b]
	if code == 0 {
		return ErrUnsupported
	}
	v := int32(0)
	if down {
		v = 1
	}
	return e.rel.write(inputEvent{Type: evKey, Code: code, Value: v})
}

// Wheel implements Backend.
func (e *Evdev) Wheel(dx, dy int) error {
	var evs []inputEvent
	if dy != 0 {
		evs = append(evs, inputEvent{Type: evRel, Code: relWheelHi, Value: int32(dy)})
	}
	if dx != 0 {
		evs = append(evs, inputEvent{Type: evRel, Code: relHWheelHi, Value: int32(dx)})
	}
	if len(evs) == 0 {
		return nil
	}
	return e.rel.write(evs...)
}

// Close implements Backend.
func (e *Evdev) Close() error {
	_ = e.SetGrab(false)
	_ = e.SetKeyboardGrab(false)
	if e.kbd != nil {
		e.kbd.close()
	}
	for _, d := range e.devs {
		d.f.Close()
	}
	if e.rel != nil {
		e.rel.close()
	}
	if e.abs != nil {
		e.abs.close()
	}
	return nil
}

// uinputError explains why /dev/uinput cannot be used, from the error of open.
func uinputError(err error) error {
	switch {
	case errors.Is(err, syscall.ENODEV), errors.Is(err, syscall.ENXIO), errors.Is(err, os.ErrNotExist):
		why := "the uinput kernel module is not loaded: sudo modprobe uinput"
		if kernelModulesMissing() {
			why = "the running kernel has no modules on disk (" + kernelRelease() + " is not in /lib/modules): the kernel was updated, reboot"
		}
		return fmt.Errorf("evdev: %w (%s)", err, why)
	case errors.Is(err, os.ErrPermission):
		return fmt.Errorf("evdev: %w (no permission on /dev/uinput: install the udev rule with install.sh, then log out and in if needed)", err)
	}
	return fmt.Errorf("evdev: %w", err)
}

func kernelRelease() string {
	b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return strings.TrimSpace(string(b))
}

func kernelModulesMissing() bool {
	r := kernelRelease()
	if r == "" {
		return false
	}
	_, err := os.Stat("/lib/modules/" + r)
	return os.IsNotExist(err)
}
