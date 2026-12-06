//go:build !darwin

package input

// RunWithMainLoop runs f. Only macOS needs the main thread for the clipboard.
func RunWithMainLoop(f func()) { f() }
