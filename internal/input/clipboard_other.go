//go:build !linux

package input

import "fmt"

func newSystemClipboard(be Backend) (Clipboard, func(), error) {
	return nil, nil, fmt.Errorf("the %s input backend cannot reach it", be.Name())
}
