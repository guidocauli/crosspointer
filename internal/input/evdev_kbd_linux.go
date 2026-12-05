//go:build linux

package input

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	keyEnter = 28
	keySpace = 57
)

// evdevKbd is a physical keyboard opened (and exclusively grabbed) while the
// keyboard is shared.
type evdevKbd struct {
	f    *os.File
	name string
}

// probeKeyboard accepts real keyboards: letter keys, Enter and Space, and no
// relative axes (so not a mouse with a few keys).
func probeKeyboard(f *os.File) (string, bool) {
	name := make([]byte, 128)
	if err := ioctl(f, eviocgname(uintptr(len(name))), uintptr(unsafe.Pointer(&name[0]))); err != nil {
		return "", false
	}
	nm := strings.TrimRight(string(name), "\x00")
	if strings.HasPrefix(nm, "crosspointer") {
		return "", false
	}
	types := make([]byte, 4)
	if ioctl(f, eviocgbit(0, uintptr(len(types))), uintptr(unsafe.Pointer(&types[0]))) != nil {
		return "", false
	}
	// a keyboard with a built-in pointer (EV_REL too) is still a keyboard: the
	// mouse probe leaves such devices alone, so it is taken here
	if !testBit(types, evKey) {
		return "", false
	}
	keys := make([]byte, 96)
	if ioctl(f, eviocgbit(evKey, uintptr(len(keys))), uintptr(unsafe.Pointer(&keys[0]))) != nil {
		return "", false
	}
	if !testBit(keys, keyA) || !testBit(keys, keyEnter) || !testBit(keys, keySpace) {
		return "", false
	}
	return nm, true
}

// readKeys turns the raw event stream of a keyboard into KeyEvents (key
// repeats, value 2, are the receiver's business) until the file is closed.
func readKeys(f *os.File, deliver func(Event)) {
	buf := make([]byte, inputEventSize*64)
	for {
		n, err := f.Read(buf)
		if err != nil {
			return
		}
		for off := 0; off+inputEventSize <= n; off += inputEventSize {
			ev := *(*inputEvent)(unsafe.Pointer(&buf[off]))
			if ev.Type != evKey || ev.Value == 2 || ev.Code == 0 || ev.Code >= btnLeft {
				continue
			}
			deliver(Event{Kind: KeyEvent, Key: ev.Code, Down: ev.Value == 1})
		}
	}
}

// SetKeyboardGrab implements Keyboard: every physical keyboard is grabbed
// exclusively (the desktop stops seeing it) and its keys arrive on Events().
func (e *Evdev) SetKeyboardGrab(on bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if on == e.kgrab {
		return nil
	}
	if !on {
		for _, k := range e.kbds {
			k.f.Close() // closing the file drops the exclusive grab
		}
		e.kbds = nil
		e.kgrab = false
		return nil
	}
	paths, _ := filepath.Glob("/dev/input/event*")
	var denied bool
	var opened []*evdevKbd
	var busy []string
	for _, p := range paths {
		f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				denied = true
			}
			continue
		}
		nm, ok := probeKeyboard(f)
		if !ok {
			f.Close()
			continue
		}
		if err := ioctl(f, eviocgrab, 1); err != nil {
			// already grabbed by someone else (keyd, kanata, interception...):
			// its virtual keyboard, which carries the keys, is grabbed instead
			f.Close()
			busy = append(busy, fmt.Sprintf("%q: %v", nm, err))
			continue
		}
		opened = append(opened, &evdevKbd{f: f, name: nm})
	}
	if len(opened) == 0 {
		if denied {
			return errors.New("evdev: no permission to read the keyboards in /dev/input (add the user to the 'input' group or install the udev rule)")
		}
		if len(busy) > 0 {
			return fmt.Errorf("evdev: no keyboard could be captured (%s)", strings.Join(busy, "; "))
		}
		return errors.New("evdev: no keyboard found")
	}
	e.kbds, e.kgrab = opened, true
	for _, k := range opened {
		go readKeys(k.f, e.deliverKey)
	}
	return nil
}

func (e *Evdev) deliverKey(ev Event) {
	e.mu.Lock()
	g := e.kgrab
	e.mu.Unlock()
	if !g {
		return
	}
	select {
	case e.events <- ev:
	default:
	}
}

// Key implements Keyboard through a virtual keyboard created on first use.
// EnableKeyboard makes Start create the virtual keyboard at once (a client that accepts keys).
func (e *Evdev) EnableKeyboard(on bool) { e.wantKeys = on }

func (e *Evdev) Key(code uint16, down bool) error {
	if code == 0 || code >= 249 {
		return ErrUnsupported
	}
	e.mu.Lock()
	if e.kbd == nil {
		k, err := newUinputKbd()
		if err != nil {
			e.mu.Unlock()
			return fmt.Errorf("evdev: %w (is /dev/uinput writable? see the udev rule in the docs)", err)
		}
		e.kbd = k
	}
	k := e.kbd
	e.mu.Unlock()
	v := int32(0)
	if down {
		v = 1
	}
	return k.write(inputEvent{Type: evKey, Code: code, Value: v})
}
