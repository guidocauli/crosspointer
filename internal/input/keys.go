package input

// Physical key codes on the wire are Linux evdev codes (linux/input-event-codes.h).
// This file translates them to the native codes of the other systems: PC scan
// codes (set 1) for Windows and virtual key codes for macOS. Keys are physical:
// the computer that receives them applies its own keyboard layout.

// scan is a Windows scan code; ext marks the 0xE0 prefix.
type scan struct {
	code uint16
	ext  bool
}

// evdevToScan lists evdev code -> PC scan code (set 1).
var evdevToScan = map[uint16]scan{
	1: {0x01, false}, 2: {0x02, false}, 3: {0x03, false}, 4: {0x04, false}, 5: {0x05, false},
	6: {0x06, false}, 7: {0x07, false}, 8: {0x08, false}, 9: {0x09, false}, 10: {0x0a, false},
	11: {0x0b, false}, 12: {0x0c, false}, 13: {0x0d, false}, 14: {0x0e, false}, 15: {0x0f, false},
	16: {0x10, false}, 17: {0x11, false}, 18: {0x12, false}, 19: {0x13, false}, 20: {0x14, false},
	21: {0x15, false}, 22: {0x16, false}, 23: {0x17, false}, 24: {0x18, false}, 25: {0x19, false},
	26: {0x1a, false}, 27: {0x1b, false}, 28: {0x1c, false}, 29: {0x1d, false}, 30: {0x1e, false},
	31: {0x1f, false}, 32: {0x20, false}, 33: {0x21, false}, 34: {0x22, false}, 35: {0x23, false},
	36: {0x24, false}, 37: {0x25, false}, 38: {0x26, false}, 39: {0x27, false}, 40: {0x28, false},
	41: {0x29, false}, 42: {0x2a, false}, 43: {0x2b, false}, 44: {0x2c, false}, 45: {0x2d, false},
	46: {0x2e, false}, 47: {0x2f, false}, 48: {0x30, false}, 49: {0x31, false}, 50: {0x32, false},
	51: {0x33, false}, 52: {0x34, false}, 53: {0x35, false}, 54: {0x36, false}, 55: {0x37, false},
	56: {0x38, false}, 57: {0x39, false}, 58: {0x3a, false}, 59: {0x3b, false}, 60: {0x3c, false},
	61: {0x3d, false}, 62: {0x3e, false}, 63: {0x3f, false}, 64: {0x40, false}, 65: {0x41, false},
	66: {0x42, false}, 67: {0x43, false}, 68: {0x44, false}, 69: {0x45, false}, 70: {0x46, false},
	71: {0x47, false}, 72: {0x48, false}, 73: {0x49, false}, 74: {0x4a, false}, 75: {0x4b, false},
	76: {0x4c, false}, 77: {0x4d, false}, 78: {0x4e, false}, 79: {0x4f, false}, 80: {0x50, false},
	81: {0x51, false}, 82: {0x52, false}, 83: {0x53, false}, 86: {0x56, false}, 87: {0x57, false},
	88: {0x58, false},
	// extended keys
	96: {0x1c, true}, 97: {0x1d, true}, 98: {0x35, true}, 99: {0x37, true}, 100: {0x38, true},
	102: {0x47, true}, 103: {0x48, true}, 104: {0x49, true}, 105: {0x4b, true}, 106: {0x4d, true},
	107: {0x4f, true}, 108: {0x50, true}, 109: {0x51, true}, 110: {0x52, true}, 111: {0x53, true},
	113: {0x20, true}, 114: {0x2e, true}, 115: {0x30, true},
	125: {0x5b, true}, 126: {0x5c, true}, 127: {0x5d, true},
	163: {0x19, true}, 164: {0x22, true}, 165: {0x10, true}, 166: {0x24, true},
}

// Pause (119) has no usable scan code: it is injected and recognised by its
// virtual key. Keys outside evdevToScan are not shared.
const keyPause = 119

var scanToEvdev = func() map[scan]uint16 {
	m := make(map[scan]uint16, len(evdevToScan))
	for k, v := range evdevToScan {
		m[v] = k
	}
	return m
}()

// EvdevToScan returns the PC scan code of an evdev key.
func EvdevToScan(code uint16) (sc uint16, ext, ok bool) {
	s, ok := evdevToScan[code]
	return s.code, s.ext, ok
}

// ScanToEvdev returns the evdev key of a PC scan code.
func ScanToEvdev(sc uint16, ext bool) (uint16, bool) {
	c, ok := scanToEvdev[scan{sc, ext}]
	return c, ok
}

// evdevToMac maps evdev codes to macOS virtual key codes (kVK_*).
var evdevToMac = map[uint16]uint16{
	1: 0x35, 2: 0x12, 3: 0x13, 4: 0x14, 5: 0x15, 6: 0x17, 7: 0x16, 8: 0x1a, 9: 0x1c, 10: 0x19,
	11: 0x1d, 12: 0x1b, 13: 0x18, 14: 0x33, 15: 0x30,
	16: 0x0c, 17: 0x0d, 18: 0x0e, 19: 0x0f, 20: 0x11, 21: 0x10, 22: 0x20, 23: 0x22, 24: 0x1f, 25: 0x23,
	26: 0x21, 27: 0x1e, 28: 0x24, 29: 0x3b,
	30: 0x00, 31: 0x01, 32: 0x02, 33: 0x03, 34: 0x05, 35: 0x04, 36: 0x26, 37: 0x28, 38: 0x25,
	39: 0x29, 40: 0x27, 41: 0x32, 42: 0x38, 43: 0x2a,
	44: 0x06, 45: 0x07, 46: 0x08, 47: 0x09, 48: 0x0b, 49: 0x2d, 50: 0x2e, 51: 0x2b, 52: 0x2f, 53: 0x2c,
	54: 0x3c, 55: 0x43, 56: 0x3a, 57: 0x31, 58: 0x39,
	59: 0x7a, 60: 0x78, 61: 0x63, 62: 0x76, 63: 0x60, 64: 0x61, 65: 0x62, 66: 0x64, 67: 0x65, 68: 0x6d,
	71: 0x59, 72: 0x5b, 73: 0x5c, 74: 0x4e, 75: 0x56, 76: 0x57, 77: 0x58, 78: 0x45, 79: 0x53, 80: 0x54,
	81: 0x55, 82: 0x52, 83: 0x41,
	86: 0x0a, 87: 0x67, 88: 0x6f,
	96: 0x4c, 97: 0x3e, 98: 0x4b, 100: 0x3d,
	102: 0x73, 103: 0x7e, 104: 0x74, 105: 0x7b, 106: 0x7c, 107: 0x77, 108: 0x7d, 109: 0x79,
	110: 0x72, 111: 0x75,
	113: 0x4a, 114: 0x49, 115: 0x48,
	117: 0x51, 125: 0x37, 126: 0x36, 127: 0x6e,
	183: 0x69, 184: 0x6b, 185: 0x71, 186: 0x6a, 187: 0x40, 188: 0x4f, 189: 0x50, 190: 0x5a,
}

var macToEvdev = func() map[uint16]uint16 {
	m := make(map[uint16]uint16, len(evdevToMac))
	for k, v := range evdevToMac {
		m[v] = k
	}
	return m
}()

// EvdevToMac returns the macOS virtual key code of an evdev key.
func EvdevToMac(code uint16) (uint16, bool) { v, ok := evdevToMac[code]; return v, ok }

// MacToEvdev returns the evdev key of a macOS virtual key code.
func MacToEvdev(vk uint16) (uint16, bool) { v, ok := macToEvdev[vk]; return v, ok }
