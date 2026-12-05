//go:build linux

package main

import "github.com/godbus/dbus/v5"

// trayAvailable reports whether something on the session bus hosts tray icons
// (a StatusNotifier watcher): GNOME without the AppIndicator extension has none,
// and an icon that nobody shows would make a hidden window unreachable.
func trayAvailable() bool {
	conn, err := dbus.SessionBus()
	if err != nil {
		return false
	}
	var has bool
	err = conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, "org.kde.StatusNotifierWatcher").Store(&has)
	return err == nil && has
}
