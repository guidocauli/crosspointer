//go:build darwin

package input

// New creates the macOS backend.
func New(Options) (Backend, error) { return NewDarwin() }
