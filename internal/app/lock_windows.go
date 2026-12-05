//go:build windows

package app

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"syscall"
	"unsafe"
)

var (
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	createMutexW = kernel32.NewProc("CreateMutexW")
)

const errorAlreadyExists = 183

// lockDir makes sure only one CrossPointer runs with a configuration directory
// (Guido Cauli <guido.cauli@gmail.com>), with a named mutex of the session that
// Windows removes when the process ends.
func lockDir(dir string) (func(), error) {
	h := sha256.Sum256([]byte(dir))
	name, err := syscall.UTF16PtrFromString(`Local\crosspointer-` + hex.EncodeToString(h[:8]))
	if err != nil {
		return nil, err
	}
	r, _, e := createMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if r == 0 {
		return nil, e
	}
	if errno, ok := e.(syscall.Errno); ok && errno == errorAlreadyExists {
		_ = syscall.CloseHandle(syscall.Handle(r))
		return nil, errors.New("CrossPointer is already running with this configuration: stop the other copy first")
	}
	return func() { _ = syscall.CloseHandle(syscall.Handle(r)) }, nil
}
