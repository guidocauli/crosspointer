//go:build !linux

package app

// ExitNoDisplay is the exit code of a copy started without a graphical session.
const ExitNoDisplay = 4

// HasDisplay: Windows and macOS start it inside the user's session.
func HasDisplay() bool { return true }
