//go:build windows

package input

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/guidocauli/crosspointer/internal/geom"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	pSetWindowsHookEx    = user32.NewProc("SetWindowsHookExW")
	pUnhookWindowsHookEx = user32.NewProc("UnhookWindowsHookEx")
	pCallNextHookEx      = user32.NewProc("CallNextHookEx")
	pGetMessage          = user32.NewProc("GetMessageW")
	pPostThreadMessage   = user32.NewProc("PostThreadMessageW")
	pGetCursorPos        = user32.NewProc("GetCursorPos")
	pSetCursorPos        = user32.NewProc("SetCursorPos")
	pSendInput           = user32.NewProc("SendInput")
	pGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	pEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	pSetProcessDPIAware  = user32.NewProc("SetProcessDPIAware")
	pGetCurrentThreadID  = kernel32.NewProc("GetCurrentThreadId")
)

const (
	whMouseLL = 14

	wmQuit        = 0x0012
	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmLButtonUp   = 0x0202
	wmRButtonDown = 0x0204
	wmRButtonUp   = 0x0205
	wmMButtonDown = 0x0207
	wmMButtonUp   = 0x0208
	wmMouseWheel  = 0x020A
	wmXButtonDown = 0x020B
	wmXButtonUp   = 0x020C
	wmMouseHWheel = 0x020E

	llmhfInjected = 0x01

	mouseeventfMove       = 0x0001
	mouseeventfLeftDown   = 0x0002
	mouseeventfLeftUp     = 0x0004
	mouseeventfRightDown  = 0x0008
	mouseeventfRightUp    = 0x0010
	mouseeventfMiddleDown = 0x0020
	mouseeventfMiddleUp   = 0x0040
	mouseeventfXDown      = 0x0080
	mouseeventfXUp        = 0x0100
	mouseeventfWheel      = 0x0800
	mouseeventfHWheel     = 0x1000

	smCXScreen        = 0
	smCYScreen        = 1
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
)

type msllHook struct {
	X, Y      int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	Extra     uintptr
}

// input is the 64-bit layout of the Win32 INPUT structure holding a MOUSEINPUT.
type winInput struct {
	Type      uint32
	_         uint32
	DX, DY    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	Extra     uintptr
}

// Windows is the backend for Windows 10/11 (64-bit). The physical mouse is
// captured with a low level mouse hook (WH_MOUSE_LL) that swallows events while
// the cursor is on another computer; events are injected with SendInput.
//
// Coordinates are physical pixels (the process declares itself DPI aware).
// Windows only delivers hook events to processes running at the same or a lower
// integrity level than the window under the cursor: run elevated to also control
// elevated applications.
type Windows struct {
	events  chan Event
	grabbed atomic.Bool
	cx, cy  int32
	tid     uint32
	mu      sync.Mutex
}

// the hook procedure is a plain callback and cannot carry a receiver
var activeWindows atomic.Pointer[Windows]

// NewWindows creates the backend.
func NewWindows() (*Windows, error) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return nil, errors.New("windows: only 64-bit builds are supported")
	}
	pSetProcessDPIAware.Call()
	return &Windows{events: make(chan Event, 2048)}, nil
}

// Name implements Backend.
func (w *Windows) Name() string { return "windows" }

func metric(i uintptr) int { r, _, _ := pGetSystemMetrics.Call(i); return int(int32(r)) }

// Monitors implements Backend.
func (w *Windows) Monitors() ([]geom.Monitor, error) {
	var out []geom.Monitor
	cb := syscall.NewCallback(func(hMon, hdc, rect, data uintptr) uintptr {
		r := (*[4]int32)(unsafe.Pointer(rect)) // left, top, right, bottom
		out = append(out, geom.Monitor{
			Name:  "display",
			Scale: 1,
			Rect:  geom.Rect{X: int(r[0]), Y: int(r[1]), W: int(r[2] - r[0]), H: int(r[3] - r[1])},
		})
		return 1
	})
	pEnumDisplayMonitors.Call(0, 0, cb, 0)
	if len(out) == 0 {
		out = []geom.Monitor{{Name: "screen", Scale: 1, Rect: geom.Rect{
			X: metric(smXVirtualScreen), Y: metric(smYVirtualScreen), W: metric(smCXVirtualScreen), H: metric(smCYVirtualScreen)}}}
	}
	return out, nil
}

// Position implements Backend.
func (w *Windows) Position() (int, int, bool) {
	var p [2]int32
	if r, _, _ := pGetCursorPos.Call(uintptr(unsafe.Pointer(&p[0]))); r == 0 {
		return 0, 0, false
	}
	return int(p[0]), int(p[1]), true
}

// Start implements Backend: installs the hook on a dedicated, locked OS thread
// that pumps messages.
func (w *Windows) Start() error {
	ready := make(chan error, 1)
	activeWindows.Store(w)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		tid, _, _ := pGetCurrentThreadID.Call()
		w.tid = uint32(tid)
		h, _, err := pSetWindowsHookEx.Call(whMouseLL, syscall.NewCallback(hookProc), 0, 0)
		if h == 0 {
			ready <- err
			return
		}
		if runningUnderWine() {
			wineInputWindow()
		}
		ready <- nil
		var msg [48]byte
		for {
			r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
		}
		pUnhookWindowsHookEx.Call(h)
	}()
	return <-ready
}

func hookProc(nCode, wParam, lParam uintptr) uintptr {
	w := activeWindows.Load()
	next := func() uintptr { r, _, _ := pCallNextHookEx.Call(0, nCode, wParam, lParam); return r }
	if int32(nCode) < 0 || w == nil || !w.grabbed.Load() {
		return next()
	}
	info := (*msllHook)(unsafe.Pointer(lParam))
	if info.Flags&llmhfInjected != 0 {
		return next()
	}
	send := func(e Event) {
		select {
		case w.events <- e:
		default: // never block the hook: Windows removes slow hooks
		}
	}
	btn := func(b Button, down bool) uintptr { send(Event{Kind: ButtonEvent, Button: b, Down: down}); return 1 }
	switch wParam {
	case wmMouseMove:
		// While grabbed the cursor is parked at the center and the swallowed
		// events keep reporting center+delta.
		dx, dy := int(info.X-w.cx), int(info.Y-w.cy)
		if dx != 0 || dy != 0 {
			send(Event{Kind: Motion, DX: dx, DY: dy})
			// Re-center so the next event is again center+delta, whether the
			// system accumulates swallowed motion or not (it differs between
			// Windows versions and Wine).
			pSetCursorPos.Call(uintptr(w.cx), uintptr(w.cy))
		}
		return 1
	case wmLButtonDown:
		return btn(Left, true)
	case wmLButtonUp:
		return btn(Left, false)
	case wmRButtonDown:
		return btn(Right, true)
	case wmRButtonUp:
		return btn(Right, false)
	case wmMButtonDown:
		return btn(Middle, true)
	case wmMButtonUp:
		return btn(Middle, false)
	case wmXButtonDown, wmXButtonUp:
		b := Back
		if info.MouseData>>16 == 2 {
			b = Forward
		}
		return btn(b, wParam == wmXButtonDown)
	case wmMouseWheel:
		send(Event{Kind: Scroll, DY: int(int16(info.MouseData >> 16))})
		return 1
	case wmMouseHWheel:
		send(Event{Kind: Scroll, DX: int(int16(info.MouseData >> 16))})
		return 1
	}
	return next()
}

// SetGrab implements Backend.
func (w *Windows) SetGrab(on bool) error {
	if on {
		w.cx, w.cy = int32(metric(smCXScreen)/2), int32(metric(smCYScreen)/2)
		pSetCursorPos.Call(uintptr(w.cx), uintptr(w.cy))
	}
	w.grabbed.Store(on)
	return nil
}

// Events implements Backend.
func (w *Windows) Events() <-chan Event { return w.events }

// Warp implements Backend.
func (w *Windows) Warp(x, y int) error {
	if r, _, err := pSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y))); r == 0 {
		return err
	}
	return nil
}

// Move implements Backend. It positions the cursor absolutely so the local
// pointer acceleration is not applied again to already accelerated deltas.
func (w *Windows) Move(dx, dy int) error {
	x, y, ok := w.Position()
	if !ok {
		return errors.New("windows: GetCursorPos failed")
	}
	vx, vy := metric(smXVirtualScreen), metric(smYVirtualScreen)
	vw, vh := metric(smCXVirtualScreen), metric(smCYVirtualScreen)
	x = min(max(x+dx, vx), vx+vw-1)
	y = min(max(y+dy, vy), vy+vh-1)
	return w.Warp(x, y)
}

func (w *Windows) sendInput(flags uint32, data uint32) error {
	in := winInput{Type: 0, Flags: flags, MouseData: data}
	r, _, err := pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if r == 0 {
		return err
	}
	return nil
}

// Press implements Backend.
func (w *Windows) Press(b Button, down bool) error {
	switch b {
	case Left:
		return w.sendInput(pick(down, mouseeventfLeftDown, mouseeventfLeftUp), 0)
	case Right:
		return w.sendInput(pick(down, mouseeventfRightDown, mouseeventfRightUp), 0)
	case Middle:
		return w.sendInput(pick(down, mouseeventfMiddleDown, mouseeventfMiddleUp), 0)
	case Back:
		return w.sendInput(pick(down, mouseeventfXDown, mouseeventfXUp), 1)
	case Forward:
		return w.sendInput(pick(down, mouseeventfXDown, mouseeventfXUp), 2)
	}
	return ErrUnsupported
}

func pick(down bool, a, b uint32) uint32 {
	if down {
		return a
	}
	return b
}

// Wheel implements Backend.
func (w *Windows) Wheel(dx, dy int) error {
	if dy != 0 {
		if err := w.sendInput(mouseeventfWheel, uint32(int32(dy))); err != nil {
			return err
		}
	}
	if dx != 0 {
		return w.sendInput(mouseeventfHWheel, uint32(int32(dx)))
	}
	return nil
}

// Close implements Backend.
func (w *Windows) Close() error {
	w.grabbed.Store(false)
	if w.tid != 0 {
		pPostThreadMessage.Call(uintptr(w.tid), wmQuit, 0, 0)
	}
	return nil
}

// runningUnderWine reports whether the process runs on Wine, which exports
// wine_get_version from ntdll.
func runningUnderWine() bool {
	return syscall.NewLazyDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil
}

// wineInputWindow creates a transparent, click-through, full-screen window.
// Real Windows feeds low-level hooks from the raw input queue, but Wine only
// receives X pointer events for the windows it owns, so without one the hook
// would never fire. Must run on the thread that pumps messages.
func wineInputWindow() {
	u := syscall.NewLazyDLL("user32.dll")
	cls, _ := syscall.UTF16PtrFromString("STATIC")
	const (
		wsExTopmost, wsExToolWindow, wsExNoActivate = 0x8, 0x80, 0x08000000
		wsPopup, wsVisible                          = 0x80000000, 0x10000000
	)
	hw, _, _ := u.NewProc("CreateWindowExW").Call(wsExTopmost|wsExToolWindow|wsExNoActivate,
		uintptr(unsafe.Pointer(cls)), 0, wsPopup|wsVisible, 0, 0,
		uintptr(metric(smCXScreen)), uintptr(metric(smCYScreen)), 0, 0, 0, 0)
	if hw != 0 {
		u.NewProc("ShowWindow").Call(hw, 8) // SW_SHOWNA
	}
}
