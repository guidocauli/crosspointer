//go:build !linux && !windows

package app

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// On macOS and the BSDs: a lock file in the shared temporary directory, and a
// socket next to it for the questions of a second copy.
func instancePaths() (string, string) {
	base := "crosspointer"
	if n := os.Getenv("CROSSPOINTER_INSTANCE"); n != "" { // tests
		base = n
	}
	return filepath.Join("/tmp", base+".lock"), filepath.Join("/tmp", base+".sock")
}

func lockSystem() (net.Listener, func(), error) {
	lock, sock := instancePaths()
	old := syscall.Umask(0)
	f, err := os.OpenFile(lock, os.O_RDWR|os.O_CREATE, 0o666) // shared by every user
	syscall.Umask(old)
	if err != nil {
		return nil, nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, nil, &AlreadyRunning{}
	}
	_ = os.Remove(sock) // left by a copy that crashed: we hold the lock now
	old = syscall.Umask(0)
	ln, err := net.Listen("unix", sock)
	syscall.Umask(old)
	if err != nil {
		ln = nil // the lock still works without the channel
	}
	return ln, func() { _ = os.Remove(sock); f.Close() }, nil
}

func dialHolder() (net.Conn, error) {
	_, sock := instancePaths()
	return net.Dial("unix", sock)
}
