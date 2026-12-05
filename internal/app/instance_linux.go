package app

import (
	"errors"
	"net"
	"os"
	"syscall"
)

// On Linux the lock is an abstract unix socket: one name for the whole system
// (every user), no file to clean up, freed by the kernel when the process ends.
var instanceName = "@crosspointer-instance"

func lockSystem() (net.Listener, func(), error) {
	if n := os.Getenv("CROSSPOINTER_INSTANCE"); n != "" { // tests
		instanceName = "@" + n
	}
	ln, err := net.Listen("unix", instanceName)
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			return nil, nil, &AlreadyRunning{}
		}
		return nil, nil, err
	}
	return ln, func() {}, nil
}

func dialHolder() (net.Conn, error) { return net.Dial("unix", instanceName) }
