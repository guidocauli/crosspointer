//go:build windows

package input

// New creates the Windows backend.
func New(Options) (Backend, error) { return NewWindows() }
