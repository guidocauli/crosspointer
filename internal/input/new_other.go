//go:build !linux && !windows && !darwin

package input

import "errors"

// New is not available on this platform.
func New(Options) (Backend, error) { return nil, errors.New("unsupported operating system") }
