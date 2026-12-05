//go:build !windows

package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// lockDir makes sure only one CrossPointer runs with a configuration
// directory (Guido Cauli <guido.cauli@gmail.com>): two copies with the same
// identity, e.g. the GUI and the crosspointerd service, would keep replacing
// each other's connection. The lock goes away with the process.
func lockDir(dir string) (func(), error) {
	p := filepath.Join(dir, "running.lock")
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		b := make([]byte, 32)
		n, _ := f.ReadAt(b, 0)
		f.Close()
		who := strings.TrimSpace(string(b[:n]))
		if _, e := strconv.Atoi(who); e == nil {
			who = "pid " + who
		} else {
			who = "another process"
		}
		return nil, fmt.Errorf("CrossPointer is already running with this configuration (%s): stop it first (the GUI, or 'systemctl --user stop crosspointerd@source' / '@client')", who)
	}
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return func() { _ = f.Truncate(0); f.Close() }, nil
}
