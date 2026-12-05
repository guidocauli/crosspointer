//go:build windows

package app

import (
	"errors"
	"net"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	createMutexW = kernel32.NewProc("CreateMutexW")
)

const errorAlreadyExists = 183

// On Windows: a named mutex in the Global namespace, one for every session
// and user, removed by Windows when the process ends.
func lockSystem() (net.Listener, func(), error) {
	n := "crosspointer-instance"
	if v := os.Getenv("CROSSPOINTER_INSTANCE"); v != "" { // tests
		n = v
	}
	name, err := syscall.UTF16PtrFromString(`Global\` + n)
	if err != nil {
		return nil, nil, err
	}
	r, _, e := createMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if r == 0 {
		return nil, nil, e
	}
	if errno, ok := e.(syscall.Errno); ok && errno == errorAlreadyExists {
		_ = syscall.CloseHandle(syscall.Handle(r))
		return nil, nil, &AlreadyRunning{}
	}
	return nil, func() { _ = syscall.CloseHandle(syscall.Handle(r)) }, nil
}

func dialHolder() (net.Conn, error) { return nil, errors.New("not available on Windows") }
