//go:build linux

package input

import (
	"errors"
	"os"
	"sync"
	"syscall"
	"unsafe"
)

// uinput ioctl numbers (linux/uinput.h).
var (
	uiDevCreate  = ioc(0, 'U', 1, 0)
	uiDevDestroy = ioc(0, 'U', 2, 0)
	uiSetEvBit   = ioc(iocWrite, 'U', 100, 4)
	uiSetKeyBit  = ioc(iocWrite, 'U', 101, 4)
	uiSetRelBit  = ioc(iocWrite, 'U', 102, 4)
	uiSetAbsBit  = ioc(iocWrite, 'U', 103, 4)
	uiDevSetup   = ioc(iocWrite, 'U', 3, unsafe.Sizeof(uinputSetup{}))
	uiAbsSetup   = ioc(iocWrite, 'U', 4, unsafe.Sizeof(uinputAbsSetup{}))
)

type inputID struct{ Bustype, Vendor, Product, Version uint16 }

type uinputSetup struct {
	ID           inputID
	Name         [80]byte
	FFEffectsMax uint32
}

type inputAbsinfo struct{ Value, Minimum, Maximum, Fuzz, Flat, Resolution int32 }

type uinputAbsSetup struct {
	Code    uint16
	_       uint16
	Absinfo inputAbsinfo
}

type uinputDev struct {
	mu sync.Mutex
	f  *os.File
}

func openUinput() (*os.File, error) {
	f, err := os.OpenFile("/dev/uinput", os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func setBit(f *os.File, req uintptr, bit int) error { return ioctl(f, req, uintptr(bit)) }

func finish(f *os.File, name string) (*uinputDev, error) {
	var s uinputSetup
	s.ID = inputID{Bustype: 0x03, Vendor: 0x1209, Product: 0x4d44, Version: 1} // USB
	copy(s.Name[:], name)
	if err := ioctl(f, uiDevSetup, uintptr(unsafe.Pointer(&s))); err != nil {
		f.Close()
		return nil, err
	}
	if err := ioctl(f, uiDevCreate, 0); err != nil {
		f.Close()
		return nil, err
	}
	return &uinputDev{f: f}, nil
}

func newUinputRel() (*uinputDev, error) {
	f, err := openUinput()
	if err != nil {
		return nil, err
	}
	for _, step := range []struct {
		req uintptr
		bit int
	}{
		{uiSetEvBit, evKey}, {uiSetEvBit, evRel}, {uiSetEvBit, evSyn},
		{uiSetKeyBit, btnLeft}, {uiSetKeyBit, btnRight}, {uiSetKeyBit, btnMiddle}, {uiSetKeyBit, btnSide}, {uiSetKeyBit, btnExtra},
		{uiSetRelBit, relX}, {uiSetRelBit, relY}, {uiSetRelBit, relWheel}, {uiSetRelBit, relHWheel},
		{uiSetRelBit, relWheelHi}, {uiSetRelBit, relHWheelHi},
	} {
		if err := setBit(f, step.req, step.bit); err != nil {
			f.Close()
			return nil, err
		}
	}
	return finish(f, virtualName)
}

// newUinputKbd creates a virtual keyboard able to type every key code the
// protocol can carry. It has no EV_REP, so the kernel does not repeat keys: the
// desktop does, from the key-down it received.
func newUinputKbd() (*uinputDev, error) {
	f, err := openUinput()
	if err != nil {
		return nil, err
	}
	for _, step := range []struct {
		req uintptr
		bit int
	}{{uiSetEvBit, evKey}, {uiSetEvBit, evSyn}} {
		if err := setBit(f, step.req, step.bit); err != nil {
			f.Close()
			return nil, err
		}
	}
	for code := 1; code < 249; code++ {
		if err := setBit(f, uiSetKeyBit, code); err != nil {
			f.Close()
			return nil, err
		}
	}
	return finish(f, virtualKbName)
}

func newUinputAbs() (*uinputDev, error) {
	f, err := openUinput()
	if err != nil {
		return nil, err
	}
	for _, step := range []struct {
		req uintptr
		bit int
	}{
		{uiSetEvBit, evKey}, {uiSetEvBit, evAbs}, {uiSetEvBit, evSyn},
		{uiSetKeyBit, btnLeft}, {uiSetAbsBit, absX}, {uiSetAbsBit, absY},
	} {
		if err := setBit(f, step.req, step.bit); err != nil {
			f.Close()
			return nil, err
		}
	}
	for _, code := range []uint16{absX, absY} {
		a := uinputAbsSetup{Code: code, Absinfo: inputAbsinfo{Maximum: absMax}}
		if err := ioctl(f, uiAbsSetup, uintptr(unsafe.Pointer(&a))); err != nil {
			f.Close()
			return nil, err
		}
	}
	return finish(f, virtualAbsNm)
}

// write sends the events followed by a SYN_REPORT in one write.
func (u *uinputDev) write(evs ...inputEvent) error {
	if u == nil {
		return errors.New("uinput device not available")
	}
	evs = append(evs, inputEvent{Type: evSyn, Code: synReport})
	buf := make([]byte, 0, len(evs)*inputEventSize)
	for i := range evs {
		b := (*[1 << 10]byte)(unsafe.Pointer(&evs[i]))[:inputEventSize:inputEventSize]
		buf = append(buf, b...)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	_, err := u.f.Write(buf)
	return err
}

func (u *uinputDev) close() {
	_ = ioctl(u.f, uiDevDestroy, 0)
	u.f.Close()
}
