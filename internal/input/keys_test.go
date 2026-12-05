package input

import "testing"

func TestKeyTablesRoundTrip(t *testing.T) {
	for code := range evdevToScan {
		sc, ext, _ := EvdevToScan(code)
		if back, ok := ScanToEvdev(sc, ext); !ok || back != code {
			t.Errorf("evdev %d -> scan %#x ext=%v -> %d", code, sc, ext, back)
		}
	}
	for code := range evdevToMac {
		vk, _ := EvdevToMac(code)
		if back, ok := MacToEvdev(vk); !ok || back != code {
			t.Errorf("evdev %d -> mac %#x -> %d", code, vk, back)
		}
	}
}

func TestKeyTablesKnownKeys(t *testing.T) {
	// evdev: A=30, Enter=28, Left Ctrl=29, Right Ctrl=97, Left=105, Meta=125, F1=59
	cases := []struct {
		code uint16
		sc   uint16
		ext  bool
		mac  uint16
	}{
		{30, 0x1e, false, 0x00}, {28, 0x1c, false, 0x24}, {29, 0x1d, false, 0x3b},
		{97, 0x1d, true, 0x3e}, {105, 0x4b, true, 0x7b}, {125, 0x5b, true, 0x37}, {59, 0x3b, false, 0x7a},
		{57, 0x39, false, 0x31}, {1, 0x01, false, 0x35}, {14, 0x0e, false, 0x33},
	}
	for _, c := range cases {
		if sc, ext, ok := EvdevToScan(c.code); !ok || sc != c.sc || ext != c.ext {
			t.Errorf("scan of %d = %#x ext=%v ok=%v", c.code, sc, ext, ok)
		}
		if vk, ok := EvdevToMac(c.code); !ok || vk != c.mac {
			t.Errorf("mac of %d = %#x ok=%v", c.code, vk, ok)
		}
	}
}

func TestKeyTablesNoDuplicates(t *testing.T) {
	seen := map[scan]uint16{}
	for k, v := range evdevToScan {
		if o, dup := seen[v]; dup {
			t.Errorf("scan %v used by %d and %d", v, o, k)
		}
		seen[v] = k
	}
	m := map[uint16]uint16{}
	for k, v := range evdevToMac {
		if o, dup := m[v]; dup {
			t.Errorf("mac %#x used by %d and %d", v, o, k)
		}
		m[v] = k
	}
}
