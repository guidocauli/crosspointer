//go:build windows

package input

import (
	"errors"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

// The Windows clipboard: a message-only window listens for the copies made
// by other programs (AddClipboardFormatListener) and offers the text of
// another computer by delayed rendering: Windows asks for it with
// WM_RENDERFORMAT only when a program pastes.

var (
	pRegisterClassEx             = user32.NewProc("RegisterClassExW")
	pCreateWindowEx              = user32.NewProc("CreateWindowExW")
	pDefWindowProc               = user32.NewProc("DefWindowProcW")
	pDispatchMessage             = user32.NewProc("DispatchMessageW")
	pPostMessage                 = user32.NewProc("PostMessageW")
	pDestroyWindow               = user32.NewProc("DestroyWindow")
	pAddClipboardFormatListener  = user32.NewProc("AddClipboardFormatListener")
	pRemoveClipboardFormatListen = user32.NewProc("RemoveClipboardFormatListener")
	pOpenClipboard               = user32.NewProc("OpenClipboard")
	pCloseClipboard              = user32.NewProc("CloseClipboard")
	pEmptyClipboard              = user32.NewProc("EmptyClipboard")
	pGetClipboardData            = user32.NewProc("GetClipboardData")
	pSetClipboardData            = user32.NewProc("SetClipboardData")
	pGetClipboardOwner           = user32.NewProc("GetClipboardOwner")
	pIsClipboardFormatAvailable  = user32.NewProc("IsClipboardFormatAvailable")
	pGlobalAlloc                 = kernel32.NewProc("GlobalAlloc")
	pGlobalFree                  = kernel32.NewProc("GlobalFree")
	pGlobalLock                  = kernel32.NewProc("GlobalLock")
	pGlobalUnlock                = kernel32.NewProc("GlobalUnlock")
	pGlobalSize                  = kernel32.NewProc("GlobalSize")
	pGetModuleHandle             = kernel32.NewProc("GetModuleHandleW")
	winClipProc                  = syscall.NewCallback(winClipWndProc)
	activeWinClip                *winClip // the window procedure has no receiver
	activeWinClipMu              sync.Mutex
)

const (
	cfUnicodeText      = 13
	wmClose            = 0x0010
	wmDestroy          = 0x0002
	wmRenderFormat     = 0x0305
	wmRenderAllFormats = 0x0306
	wmDestroyClipboard = 0x0307
	wmClipboardUpdate  = 0x031D
	gmemMoveable       = 0x0002
	hwndMessage        = ^uintptr(2) // (HWND)-3
	winClipMaxBytes    = 4 << 20
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      [2]int32
	_       uint32
}

type winClip struct {
	hwnd uintptr

	mu    sync.Mutex
	watch func()
	offer *winOffer
}

// winOffer is a promise of a remote text, fetched once when first pasted.
type winOffer struct {
	fetch func() (string, error)
	once  sync.Mutex
	done  bool
	text  string
}

func (o *winOffer) get() (string, error) {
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

func (o *winOffer) cached() (string, bool) {
	if !o.once.TryLock() {
		return "", false
	}
	defer o.once.Unlock()
	return o.text, o.done
}

// newWinClip starts the clipboard window on a thread of its own.
func newWinClip() (*winClip, error) {
	k := &winClip{}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		inst, _, _ := pGetModuleHandle.Call(0)
		name, _ := syscall.UTF16PtrFromString("CrossPointerClipboard")
		wc := wndClassEx{WndProc: winClipProc, Instance: inst, ClassName: name}
		wc.Size = uint32(unsafe.Sizeof(wc))
		pRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))) // fails harmlessly if registered already
		hw, _, err := pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0,
			hwndMessage, 0, inst, 0)
		if hw == 0 {
			ready <- errors.New("clipboard: cannot create the window: " + err.Error())
			return
		}
		k.hwnd = hw
		activeWinClipMu.Lock()
		activeWinClip = k
		activeWinClipMu.Unlock()
		ready <- nil
		var m winMsg
		for {
			r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return k, nil
}

func winClipWndProc(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	activeWinClipMu.Lock()
	k := activeWinClip
	activeWinClipMu.Unlock()
	if k == nil || k.hwnd != hwnd {
		r, _, _ := pDefWindowProc.Call(hwnd, uintptr(msg), wp, lp)
		return r
	}
	switch msg {
	case wmClipboardUpdate:
		if owner, _, _ := pGetClipboardOwner.Call(); owner == k.hwnd {
			return 0 // our own offer
		}
		k.mu.Lock()
		w := k.watch
		k.mu.Unlock()
		if w != nil {
			go w()
		}
		return 0
	case wmRenderFormat:
		if wp != cfUnicodeText {
			return 0
		}
		k.mu.Lock()
		o := k.offer
		k.mu.Unlock()
		if o == nil {
			return 0
		}
		// The pasting program waits for this answer; the engine bounds the wait.
		if text, err := o.get(); err == nil {
			if h := winGlobalText(text); h != 0 {
				if r, _, _ := pSetClipboardData.Call(cfUnicodeText, h); r == 0 {
					pGlobalFree.Call(h)
				}
			}
		}
		return 0
	case wmRenderAllFormats:
		// Leaving: keep the text only if it was already fetched.
		k.mu.Lock()
		o := k.offer
		k.mu.Unlock()
		if o == nil {
			return 0
		}
		if text, ok := o.cached(); ok {
			if r, _, _ := pOpenClipboard.Call(k.hwnd); r != 0 {
				if owner, _, _ := pGetClipboardOwner.Call(); owner == k.hwnd {
					if h := winGlobalText(text); h != 0 {
						if r, _, _ := pSetClipboardData.Call(cfUnicodeText, h); r == 0 {
							pGlobalFree.Call(h)
						}
					}
				}
				pCloseClipboard.Call()
			}
		}
		return 0
	case wmDestroyClipboard:
		k.mu.Lock()
		k.offer = nil
		k.mu.Unlock()
		return 0
	case wmClose:
		pRemoveClipboardFormatListen.Call(hwnd)
		pDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		activeWinClipMu.Lock()
		activeWinClip = nil
		activeWinClipMu.Unlock()
		postQuit()
		return 0
	}
	r, _, _ := pDefWindowProc.Call(hwnd, uintptr(msg), wp, lp)
	return r
}

var pPostQuitMessage = user32.NewProc("PostQuitMessage")

func postQuit() { pPostQuitMessage.Call(0) }

// winGlobalText copies text into a movable global block of UTF-16.
func winGlobalText(text string) uintptr {
	u := utf16.Encode([]rune(text))
	u = append(u, 0)
	size := uintptr(len(u) * 2)
	h, _, _ := pGlobalAlloc.Call(gmemMoveable, size)
	if h == 0 {
		return 0
	}
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		pGlobalFree.Call(h)
		return 0
	}
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(p)), len(u)), u)
	pGlobalUnlock.Call(h)
	return h
}

// openClipboard opens the clipboard for k's window, waiting a little for a
// program that holds it. The caller must be locked to its thread.
func (k *winClip) openClipboard() error {
	for i := 0; i < 20; i++ {
		if r, _, _ := pOpenClipboard.Call(k.hwnd); r != 0 {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return errors.New("clipboard: another program keeps it open")
}

func (k *winClip) setWatch(changed func()) error {
	k.mu.Lock()
	k.watch = changed
	k.mu.Unlock()
	if r, _, err := pAddClipboardFormatListener.Call(k.hwnd); r == 0 {
		return errors.New("clipboard: cannot follow the copies: " + err.Error())
	}
	return nil
}

func (k *winClip) read() (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if owner, _, _ := pGetClipboardOwner.Call(); owner == k.hwnd {
		return "", errors.New("the clipboard holds a remote text")
	}
	if r, _, _ := pIsClipboardFormatAvailable.Call(cfUnicodeText); r == 0 {
		return "", errors.New("the clipboard holds no text")
	}
	if err := k.openClipboard(); err != nil {
		return "", err
	}
	defer pCloseClipboard.Call()
	h, _, _ := pGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", errors.New("the clipboard holds no text")
	}
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 {
		return "", errors.New("clipboard: cannot read it")
	}
	defer pGlobalUnlock.Call(h)
	size, _, _ := pGlobalSize.Call(h)
	n := int(size / 2)
	if n > winClipMaxBytes {
		n = winClipMaxBytes
	}
	u := unsafe.Slice((*uint16)(unsafe.Pointer(p)), n)
	for i, c := range u {
		if c == 0 {
			u = u[:i]
			break
		}
	}
	return string(utf16.Decode(u)), nil
}

func (k *winClip) offerText(fetch func() (string, error)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := k.openClipboard(); err != nil {
		return err
	}
	defer pCloseClipboard.Call()
	k.mu.Lock()
	k.offer = nil // EmptyClipboard sends WM_DESTROYCLIPBOARD to a previous offer of ours
	k.mu.Unlock()
	if r, _, err := pEmptyClipboard.Call(); r == 0 {
		return errors.New("clipboard: " + err.Error())
	}
	k.mu.Lock()
	k.offer = &winOffer{fetch: fetch}
	k.mu.Unlock()
	pSetClipboardData.Call(cfUnicodeText, 0) // delayed rendering
	return nil
}

func (k *winClip) close() {
	pPostMessage.Call(k.hwnd, wmClose, 0, 0)
}

func (w *Windows) clip() (*winClip, error) {
	w.clipMu.Lock()
	defer w.clipMu.Unlock()
	if w.cb == nil {
		k, err := newWinClip()
		if err != nil {
			return nil, err
		}
		w.cb = k
	}
	return w.cb, nil
}

// WatchClipboard implements Clipboard.
func (w *Windows) WatchClipboard(changed func()) error {
	k, err := w.clip()
	if err != nil {
		return err
	}
	return k.setWatch(changed)
}

// ReadClipboard implements Clipboard.
func (w *Windows) ReadClipboard() (string, error) {
	k, err := w.clip()
	if err != nil {
		return "", err
	}
	return k.read()
}

// OfferClipboard implements Clipboard.
func (w *Windows) OfferClipboard(fetch func() (string, error)) error {
	k, err := w.clip()
	if err != nil {
		return err
	}
	return k.offerText(fetch)
}
