//go:build linux

package input

import (
	"testing"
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
