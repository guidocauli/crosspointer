//go:build darwin

package input

/*
#cgo LDFLAGS: -framework ApplicationServices -framework CoreFoundation
#include <ApplicationServices/ApplicationServices.h>
#include <pthread.h>
#include <unistd.h>
#include <string.h>

typedef struct { int kind, a, b; } mdEvent;

#define MD_QCAP 4096
static mdEvent md_q[MD_QCAP];
static int md_head = 0, md_tail = 0;
static pthread_mutex_t md_mu = PTHREAD_MUTEX_INITIALIZER;
static volatile int md_grabbed = 0;
static volatile int md_started = 0; // 0 = starting, 1 = ok, -1 = failed
static CFMachPortRef md_tap = NULL;

static void md_push(int kind, int a, int b) {
	pthread_mutex_lock(&md_mu);
	int next = (md_tail + 1) % MD_QCAP;
	if (next != md_head) { md_q[md_tail].kind = kind; md_q[md_tail].a = a; md_q[md_tail].b = b; md_tail = next; }
	pthread_mutex_unlock(&md_mu);
}

static int md_pop(mdEvent *out) {
	int ok = 0;
	pthread_mutex_lock(&md_mu);
	if (md_head != md_tail) { *out = md_q[md_head]; md_head = (md_head + 1) % MD_QCAP; ok = 1; }
	pthread_mutex_unlock(&md_mu);
	return ok;
}

// button codes shared with Go: 1 left, 2 right, 3 middle, 4 back, 5 forward
static int md_button_of(CGEventRef ev) {
	switch ((int)CGEventGetIntegerValueField(ev, kCGMouseEventButtonNumber)) {
	case 0: return 1;
	case 1: return 2;
	case 2: return 3;
	case 3: return 4;
	default: return 5;
	}
}

static CGEventRef md_cb(CGEventTapProxy proxy, CGEventType type, CGEventRef ev, void *ud) {
	if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
		if (md_tap) CGEventTapEnable(md_tap, true);
		return ev;
	}
	if (!md_grabbed) return ev;
	switch (type) {
	case kCGEventMouseMoved:
	case kCGEventLeftMouseDragged:
	case kCGEventRightMouseDragged:
	case kCGEventOtherMouseDragged: {
		int dx = (int)CGEventGetIntegerValueField(ev, kCGMouseEventDeltaX);
		int dy = (int)CGEventGetIntegerValueField(ev, kCGMouseEventDeltaY);
		if (dx || dy) md_push(1, dx, dy);
		return NULL;
	}
	case kCGEventLeftMouseDown:  md_push(2, 1, 1); return NULL;
	case kCGEventLeftMouseUp:    md_push(2, 1, 0); return NULL;
	case kCGEventRightMouseDown: md_push(2, 2, 1); return NULL;
	case kCGEventRightMouseUp:   md_push(2, 2, 0); return NULL;
	case kCGEventOtherMouseDown: md_push(2, md_button_of(ev), 1); return NULL;
	case kCGEventOtherMouseUp:   md_push(2, md_button_of(ev), 0); return NULL;
	case kCGEventScrollWheel: {
		int v = (int)CGEventGetIntegerValueField(ev, kCGScrollWheelEventDeltaAxis1);
		int h = (int)CGEventGetIntegerValueField(ev, kCGScrollWheelEventDeltaAxis2);
		if (v || h) md_push(3, -h * 120, v * 120);
		return NULL;
	}
	default:
		return ev;
	}
}

static void *md_thread(void *arg) {
	CGEventMask mask =
		CGEventMaskBit(kCGEventMouseMoved) | CGEventMaskBit(kCGEventLeftMouseDragged) |
		CGEventMaskBit(kCGEventRightMouseDragged) | CGEventMaskBit(kCGEventOtherMouseDragged) |
		CGEventMaskBit(kCGEventLeftMouseDown) | CGEventMaskBit(kCGEventLeftMouseUp) |
		CGEventMaskBit(kCGEventRightMouseDown) | CGEventMaskBit(kCGEventRightMouseUp) |
		CGEventMaskBit(kCGEventOtherMouseDown) | CGEventMaskBit(kCGEventOtherMouseUp) |
		CGEventMaskBit(kCGEventScrollWheel);
	md_tap = CGEventTapCreate(kCGSessionEventTap, kCGHeadInsertEventTap, kCGEventTapOptionDefault, mask, md_cb, NULL);
	if (!md_tap) { md_started = -1; return NULL; }
	CFRunLoopSourceRef src = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, md_tap, 0);
	CFRunLoopAddSource(CFRunLoopGetCurrent(), src, kCFRunLoopCommonModes);
	CGEventTapEnable(md_tap, true);
	md_started = 1;
	CFRunLoopRun();
	return NULL;
}

static int md_start(void) {
	pthread_t t;
	if (pthread_create(&t, NULL, md_thread, NULL) != 0) return -1;
	while (md_started == 0) usleep(1000);
	return md_started;
}

static void md_set_grab(int on) { md_grabbed = on; }

// ---- keyboard ----
// Key events have their own tap, created on first use: a keyboard tap needs the
// Input Monitoring permission, and without it the mouse must keep working.

static volatile int md_kgrab = 0;
static volatile int md_kstarted = 0; // 0 = not started, 1 = ok, -1 = failed, 2 = starting
static CFMachPortRef md_ktap = NULL;
static unsigned char md_pre[128]; // keys already down when the capture began

// device dependent modifier bits (NX_DEVICE*KEYMASK in IOKit/hidsystem/IOLLEvent.h)
static int md_devmask(int kc) {
	switch (kc) {
	case 0x3b: return 0x00000001; // left control
	case 0x38: return 0x00000002; // left shift
	case 0x3c: return 0x00000004; // right shift
	case 0x37: return 0x00000008; // left command
	case 0x36: return 0x00000010; // right command
	case 0x3a: return 0x00000020; // left option
	case 0x3d: return 0x00000040; // right option
	case 0x3e: return 0x00002000; // right control
	}
	return 0;
}

static CGEventRef md_kcb(CGEventTapProxy proxy, CGEventType type, CGEventRef ev, void *ud) {
	if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
		if (md_ktap) CGEventTapEnable(md_ktap, true);
		return ev;
	}
	if (!md_kgrab) return ev;
	int kc = (int)CGEventGetIntegerValueField(ev, kCGKeyboardEventKeycode);
	if (kc < 0 || kc > 127) return ev;
	int down;
	if (type == kCGEventKeyDown || type == kCGEventKeyUp) {
		down = (type == kCGEventKeyDown);
		// auto-repeat: the receiving computer repeats the key by itself
		if (down && CGEventGetIntegerValueField(ev, kCGKeyboardEventAutorepeat)) return NULL;
	} else if (type == kCGEventFlagsChanged) {
		CGEventFlags f = CGEventGetFlags(ev);
		if (kc == 0x39) { // caps lock reports its state, not the key: forward a tap
			md_push(4, kc, 1);
			md_push(4, kc, 0);
			return NULL;
		}
		int m = md_devmask(kc);
		if (m) down = (((int)f) & m) != 0;
		else if (kc == 0x3f) down = (f & kCGEventFlagMaskSecondaryFn) != 0;
		else return ev;
	} else {
		return ev;
	}
	// released after being down before the capture: that release belongs to this computer
	if (!down && md_pre[kc]) { md_pre[kc] = 0; return ev; }
	md_push(4, kc, down);
	return NULL;
}

static void *md_kthread(void *arg) {
	CGEventMask mask = CGEventMaskBit(kCGEventKeyDown) | CGEventMaskBit(kCGEventKeyUp) | CGEventMaskBit(kCGEventFlagsChanged);
	md_ktap = CGEventTapCreate(kCGSessionEventTap, kCGHeadInsertEventTap, kCGEventTapOptionDefault, mask, md_kcb, NULL);
	if (!md_ktap) { md_kstarted = -1; return NULL; }
	CFRunLoopSourceRef src = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, md_ktap, 0);
	CFRunLoopAddSource(CFRunLoopGetCurrent(), src, kCFRunLoopCommonModes);
	CGEventTapEnable(md_ktap, true);
	md_kstarted = 1;
	CFRunLoopRun();
	return NULL;
}

static int md_start_keys(void) {
	if (md_kstarted == 1) return 1;
	if (md_kstarted == 0) {
		md_kstarted = 2;
		pthread_t t;
		if (pthread_create(&t, NULL, md_kthread, NULL) != 0) { md_kstarted = -1; return -1; }
	}
	while (md_kstarted == 2) usleep(1000);
	return md_kstarted;
}

static void md_set_kgrab(int on) {
	if (on) {
		for (int kc = 0; kc < 128; kc++)
			md_pre[kc] = CGEventSourceKeyState(kCGEventSourceStateHIDSystemState, (CGKeyCode)kc) ? 1 : 0;
	} else {
		memset(md_pre, 0, sizeof md_pre);
	}
	md_kgrab = on;
}

static int md_devbits = 0;   // injected modifiers currently held
static int md_caps = 0;      // injected caps lock state

static void md_key(int kc, int down) {
	int m = md_devmask(kc);
	if (m) { if (down) md_devbits |= m; else md_devbits &= ~m; }
	if (kc == 0x39 && down) md_caps = !md_caps;
	CGEventFlags f = 0;
	if (md_devbits & (0x2 | 0x4)) f |= kCGEventFlagMaskShift;
	if (md_devbits & (0x1 | 0x2000)) f |= kCGEventFlagMaskControl;
	if (md_devbits & (0x20 | 0x40)) f |= kCGEventFlagMaskAlternate;
	if (md_devbits & (0x8 | 0x10)) f |= kCGEventFlagMaskCommand;
	if (md_caps) f |= kCGEventFlagMaskAlphaShift;
	if (kc == 0x3f && down) f |= kCGEventFlagMaskSecondaryFn;
	CGEventRef e = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)kc, down ? true : false);
	if (!e) return;
	CGEventSetFlags(e, f);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}

static int md_pos(double *x, double *y) {
	CGEventRef e = CGEventCreate(NULL);
	if (!e) return 0;
	CGPoint p = CGEventGetLocation(e);
	CFRelease(e);
	*x = p.x; *y = p.y;
	return 1;
}

static int md_displays(double *out, int max) {
	CGDirectDisplayID ids[16];
	uint32_t n = 0;
	if (CGGetActiveDisplayList(16, ids, &n) != kCGErrorSuccess) return 0;
	int c = 0;
	for (uint32_t i = 0; i < n && c < max; i++, c++) {
		CGRect r = CGDisplayBounds(ids[i]);
		double pw = (double)CGDisplayPixelsWide(ids[i]);
		out[5*c+0] = r.origin.x; out[5*c+1] = r.origin.y; out[5*c+2] = r.size.width; out[5*c+3] = r.size.height;
		out[5*c+4] = r.size.width > 0 ? pw / r.size.width : 1;
	}
	return c;
}

// buttons: bit0 left, bit1 right, bit2 other held; produces drag events when held.
static void md_move_to(double x, double y, int dx, int dy, int buttons) {
	CGPoint p = CGPointMake(x, y);
	CGEventType t = kCGEventMouseMoved;
	CGMouseButton b = kCGMouseButtonLeft;
	if (buttons & 1) t = kCGEventLeftMouseDragged;
	else if (buttons & 2) { t = kCGEventRightMouseDragged; b = kCGMouseButtonRight; }
	else if (buttons & 4) { t = kCGEventOtherMouseDragged; b = kCGMouseButtonCenter; }
	CGEventRef e = CGEventCreateMouseEvent(NULL, t, p, b);
	if (!e) return;
	CGEventSetIntegerValueField(e, kCGMouseEventDeltaX, dx);
	CGEventSetIntegerValueField(e, kCGMouseEventDeltaY, dy);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}

static void md_warp(double x, double y) {
	CGPoint p = CGPointMake(x, y);
	CGWarpMouseCursorPosition(p);
	CGAssociateMouseAndMouseCursorPosition(1);
	md_move_to(x, y, 0, 0, 0);
}

static int md_click_count = 0;
static int md_click_btn = 0;
static CFAbsoluteTime md_click_time = 0;

static void md_button(int btn, int down) {
	double x = 0, y = 0;
	md_pos(&x, &y);
	CGPoint p = CGPointMake(x, y);
	CGEventType t;
	CGMouseButton mb = kCGMouseButtonLeft;
	switch (btn) {
	case 1: t = down ? kCGEventLeftMouseDown : kCGEventLeftMouseUp; break;
	case 2: t = down ? kCGEventRightMouseDown : kCGEventRightMouseUp; mb = kCGMouseButtonRight; break;
	default: t = down ? kCGEventOtherMouseDown : kCGEventOtherMouseUp; mb = kCGMouseButtonCenter; break;
	}
	if (down) {
		CFAbsoluteTime now = CFAbsoluteTimeGetCurrent();
		if (btn == md_click_btn && now - md_click_time < 0.4) md_click_count++; else md_click_count = 1;
		md_click_btn = btn; md_click_time = now;
	}
	CGEventRef e = CGEventCreateMouseEvent(NULL, t, p, mb);
	if (!e) return;
	if (btn == 4) CGEventSetIntegerValueField(e, kCGMouseEventButtonNumber, 3);
	if (btn == 5) CGEventSetIntegerValueField(e, kCGMouseEventButtonNumber, 4);
	CGEventSetIntegerValueField(e, kCGMouseEventClickState, md_click_count);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}

static void md_scroll(int lines_v, int lines_h) {
	CGEventRef e = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitLine, 2, lines_v, lines_h);
	if (!e) return;
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}
*/
import "C"

import (
	"errors"
	"sync"
	"time"
	"unsafe"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// Darwin is the backend for macOS. The physical mouse is captured with a
// CoreGraphics event tap (which swallows events while the cursor is on another
// computer) and events are injected with CGEventPost.
//
// macOS requires the user to grant the application Accessibility and Input
// Monitoring permission (System Settings > Privacy & Security).
type Darwin struct {
	events chan Event

	mu      sync.Mutex
	held    int // bit0 left, bit1 right, bit2 other
	wheelX  int
	wheelY  int
	started bool
	closed  chan struct{}
}

// NewDarwin creates the backend.
func NewDarwin() (*Darwin, error) {
	return &Darwin{events: make(chan Event, 2048), closed: make(chan struct{})}, nil
}

// Name implements Backend.
func (d *Darwin) Name() string { return "macos" }

// Monitors implements Backend (logical points, so Retina displays count once).
func (d *Darwin) Monitors() ([]geom.Monitor, error) {
	var buf [16 * 5]C.double
	n := int(C.md_displays(&buf[0], 16))
	if n == 0 {
		return nil, errors.New("macos: no active display")
	}
	out := make([]geom.Monitor, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, geom.Monitor{
			Name:  "display",
			Scale: float64(buf[5*i+4]),
			Rect:  geom.Rect{X: int(buf[5*i]), Y: int(buf[5*i+1]), W: int(buf[5*i+2]), H: int(buf[5*i+3])},
		})
	}
	return out, nil
}

// Position implements Backend.
func (d *Darwin) Position() (int, int, bool) {
	var x, y C.double
	if C.md_pos(&x, &y) == 0 {
		return 0, 0, false
	}
	return int(x), int(y), true
}

// Start implements Backend.
func (d *Darwin) Start() error {
	if d.started {
		return nil
	}
	if C.md_start() != 1 {
		return errors.New("macos: cannot create the event tap; grant Accessibility and Input Monitoring permission to this application in System Settings > Privacy & Security")
	}
	d.started = true
	go d.pump()
	return nil
}

func (d *Darwin) pump() {
	for {
		select {
		case <-d.closed:
			return
		default:
		}
		var ev C.mdEvent
		if C.md_pop(&ev) == 0 {
			time.Sleep(500 * time.Microsecond)
			continue
		}
		var e Event
		switch ev.kind {
		case 1:
			e = Event{Kind: Motion, DX: int(ev.a), DY: int(ev.b)}
		case 2:
			e = Event{Kind: ButtonEvent, Button: Button(ev.a), Down: ev.b == 1}
		case 3:
			e = Event{Kind: Scroll, DX: int(ev.a), DY: int(ev.b)}
		case 4:
			code, ok := MacToEvdev(uint16(ev.a))
			if !ok {
				continue
			}
			e = Event{Kind: KeyEvent, Key: code, Down: ev.b == 1}
		default:
			continue
		}
		select {
		case d.events <- e:
		default:
		}
	}
}

// SetGrab implements Backend.
func (d *Darwin) SetGrab(on bool) error {
	v := C.int(0)
	if on {
		v = 1
	}
	C.md_set_grab(v)
	return nil
}

// SetKeyboardGrab implements Keyboard: a second event tap swallows the keys while
// the keyboard is shared. It is created on first use because it needs the Input
// Monitoring permission, which the mouse alone does not.
func (d *Darwin) SetKeyboardGrab(on bool) error {
	if on && C.md_start_keys() != 1 {
		return errors.New("macos: cannot capture the keyboard; allow this application in System Settings > Privacy & Security > Input Monitoring")
	}
	C.md_set_kgrab(boolInt(on))
	return nil
}

// Key implements Keyboard.
func (d *Darwin) Key(code uint16, down bool) error {
	vk, ok := EvdevToMac(code)
	if !ok {
		return ErrUnsupported
	}
	C.md_key(C.int(vk), boolInt(down))
	return nil
}

// Events implements Backend.
func (d *Darwin) Events() <-chan Event { return d.events }

// Warp implements Backend.
func (d *Darwin) Warp(x, y int) error { C.md_warp(C.double(x), C.double(y)); return nil }

// Move implements Backend (absolute positioning: no double acceleration).
func (d *Darwin) Move(dx, dy int) error {
	x, y, ok := d.Position()
	if !ok {
		return errors.New("macos: cannot read the cursor position")
	}
	mons, _ := d.Monitors()
	var b geom.Rect
	for _, m := range mons {
		b = b.Union(m.Rect)
	}
	nx := min(max(x+dx, b.X), b.X+b.W-1)
	ny := min(max(y+dy, b.Y), b.Y+b.H-1)
	d.mu.Lock()
	held := d.held
	d.mu.Unlock()
	C.md_move_to(C.double(nx), C.double(ny), C.int(dx), C.int(dy), C.int(held))
	return nil
}

// Press implements Backend.
func (d *Darwin) Press(b Button, down bool) error {
	var bit int
	switch b {
	case Left:
		bit = 1
	case Right:
		bit = 2
	default:
		bit = 4
	}
	d.mu.Lock()
	if down {
		d.held |= bit
	} else {
		d.held &^= bit
	}
	d.mu.Unlock()
	C.md_button(C.int(b), boolInt(down))
	return nil
}

func boolInt(b bool) C.int {
	if b {
		return 1
	}
	return 0
}

// Wheel implements Backend.
func (d *Darwin) Wheel(dx, dy int) error {
	d.mu.Lock()
	d.wheelX += dx
	d.wheelY += dy
	lx, ly := d.wheelX/120, d.wheelY/120
	d.wheelX -= lx * 120
	d.wheelY -= ly * 120
	d.mu.Unlock()
	if lx != 0 || ly != 0 {
		C.md_scroll(C.int(ly), C.int(-lx))
	}
	return nil
}

// Close implements Backend.
func (d *Darwin) Close() error {
	C.md_set_grab(0)
	C.md_set_kgrab(0)
	select {
	case <-d.closed:
	default:
		close(d.closed)
	}
	return nil
}

var _ = unsafe.Pointer(nil)
