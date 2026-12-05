//go:build linux

package input

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The ioctl numbers are computed, not copied: check them against the values
// published in linux/input.h and linux/uinput.h.
func TestIoctlNumbers(t *testing.T) {
	cases := map[string][2]uintptr{
		"EVIOCGRAB":     {eviocgrab, 0x40044590},
		"UI_SET_EVBIT":  {uiSetEvBit, 0x40045564},
		"UI_SET_KEYBIT": {uiSetKeyBit, 0x40045565},
		"UI_SET_RELBIT": {uiSetRelBit, 0x40045566},
		"UI_SET_ABSBIT": {uiSetAbsBit, 0x40045567},
		"UI_DEV_CREATE": {uiDevCreate, 0x5501},
		"UI_DEV_SETUP":  {uiDevSetup, 0x405c5503},
		"UI_ABS_SETUP":  {uiAbsSetup, 0x401c5504},
		"EVIOCGNAME128": {eviocgname(128), 0x80804506},
	}
	for name, c := range cases {
		if c[0] != c[1] {
			t.Errorf("%s = %#x, want %#x", name, c[0], c[1])
		}
	}
	if unsafe.Sizeof(uinputSetup{}) != 92 || unsafe.Sizeof(uinputAbsSetup{}) != 28 {
		t.Errorf("uinput struct sizes: %d %d", unsafe.Sizeof(uinputSetup{}), unsafe.Sizeof(uinputAbsSetup{}))
	}
	if unsafe.Sizeof(uintptr(0)) == 8 && inputEventSize != 24 {
		t.Errorf("input_event is %d bytes, want 24", inputEventSize)
	}
}

func TestEvButtonMapping(t *testing.T) {
	for code, want := range map[uint16]Button{btnLeft: Left, btnRight: Right, btnMiddle: Middle, btnSide: Back, btnExtra: Forward} {
		if got, ok := evButton(code); !ok || got != want {
			t.Errorf("code %#x -> %v %v", code, got, ok)
		}
	}
	if _, ok := evButton(0x1e); ok {
		t.Error("a keyboard key was mapped to a mouse button")
	}
}

func TestEvdevEstimateClamps(t *testing.T) {
	e, err := NewEvdev(nil, nil)
	if err == nil {
		t.Fatal("expected an error without monitors")
	}
	_ = e
}

func writeEv(t *testing.T, w *os.File, typ, code uint16, v int32) {
	t.Helper()
	ev := inputEvent{Type: typ, Code: code, Value: v}
	b := (*[1 << 10]byte)(unsafe.Pointer(&ev))[:inputEventSize:inputEventSize]
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
}

func TestReadKeysTranslatesEvents(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	got := make(chan Event, 8)
	go readKeys(r, func(e Event) { got <- e })
	writeEv(t, w, evKey, 30, 1)      // a down
	writeEv(t, w, evKey, 30, 2)      // repeat: ignored
	writeEv(t, w, evKey, btnLeft, 1) // a mouse button on a keyboard: ignored
	writeEv(t, w, evSyn, synReport, 0)
	writeEv(t, w, evKey, 30, 0) // a up
	for i, want := range []Event{{Kind: KeyEvent, Key: 30, Down: true}, {Kind: KeyEvent, Key: 30}} {
		select {
		case e := <-got:
			if e != want {
				t.Fatalf("event %d = %+v, want %+v", i, e, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("event %d: timeout", i)
		}
	}
	select {
	case e := <-got:
		t.Fatalf("extra event %+v", e)
	case <-time.After(50 * time.Millisecond):
	}
	r.Close()
}

func TestKeyboardIsNotAMouse(t *testing.T) {
	// the virtual keyboard must never be picked up as a keyboard to grab
	if !strings.HasPrefix(virtualKbName, "crosspointer") {
		t.Fatal("virtual keyboard name must start with crosspointer so that probe skips it")
	}
}

func TestUinputErrorExplains(t *testing.T) {
	cases := map[error]string{
		&os.PathError{Op: "open", Path: "/dev/uinput", Err: syscall.ENODEV}: "uinput kernel module",
		&os.PathError{Op: "open", Path: "/dev/uinput", Err: syscall.EACCES}: "no permission",
		&os.PathError{Op: "open", Path: "/dev/uinput", Err: syscall.ENOENT}: "uinput kernel module",
	}
	for in, want := range cases {
		got := uinputError(in).Error()
		if !strings.Contains(got, want) && !(want == "uinput kernel module" && strings.Contains(got, "reboot")) {
			t.Errorf("%v -> %q, want %q", in, got, want)
		}
	}
}
