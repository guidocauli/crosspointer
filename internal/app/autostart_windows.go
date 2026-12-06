//go:build windows

package app

import (
	"errors"
	"strings"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const runValue = "CrossPointer"

// winQuote quotes an argument for a Windows command line.
func winQuote(s string) string { return syscall.EscapeArg(s) }

func writeAutostart(cmd []string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	var q []string
	for _, a := range cmd {
		q = append(q, winQuote(a))
	}
	return k.SetStringValue(runValue, strings.Join(q, " "))
}

func removeAutostart() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(runValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

func getAutostart() (Autostart, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return Autostart{}, nil
		}
		return Autostart{}, err
	}
	defer k.Close()
	v, _, err := k.GetStringValue(runValue)
	if errors.Is(err, registry.ErrNotExist) {
		return Autostart{}, nil
	}
	if err != nil {
		return Autostart{}, err
	}
	args, _ := windowsSplit(v)
	return Autostart{Enabled: true, Command: args}, nil
}

func windowsSplit(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return nil, err
	}
	var argc int32
	argv, err := syscall.CommandLineToArgv(p, &argc)
	if err != nil {
		return nil, err
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(unsafePointer(argv))))
	out := make([]string, argc)
	for i := range out {
		out[i] = syscall.UTF16ToString((*argv[i])[:])
	}
	return out, nil
}
