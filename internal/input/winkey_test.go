package input

import "testing"

// the Windows structure sizes are verified on every platform by tests of the
// pure helpers; the real calls are checked in the Wine end to end test
func TestEvdevScanSpecials(t *testing.T) {
	if _, _, ok := EvdevToScan(keyPause); ok {
		t.Fatal("Pause must be injected by virtual key, it has no scan code in the table")
	}
}
