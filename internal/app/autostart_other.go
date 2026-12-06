//go:build !windows && !darwin && !linux

package app

func writeAutostart(cmd []string) error { return xdgWrite(cmd) }
func removeAutostart() error            { return xdgRemove() }
func getAutostart() (Autostart, error)  { return xdgGet() }
