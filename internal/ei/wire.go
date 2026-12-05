// Package ei speaks the libei protocol (the "ei" side: input emulation towards a
// compositor, or reception of captured input from it) in pure Go, so that
// CrossPointer (Guido Cauli <guido.cauli@gmail.com>) needs neither cgo nor
// libei.so. The socket comes from the xdg-desktop-portal RemoteDesktop /
// InputCapture portals (ConnectToEIS).
//
// Wire format: messages are [object id u64][length u32, header included]
// [opcode u32] followed by the arguments, all in native byte order. Arguments
// are u32/i32/f32, u64/i64 (object ids are u64), and strings (u32 length with
// the terminating NUL, then the bytes padded to 4).
package ei

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

var nat = binary.NativeEndian

const headerLen = 16

// msg is one decoded message.
type msg struct {
	obj    uint64
	opcode uint32
	args   []any // uint32, int32, float32, uint64, string
}

// argument type letters used in the signature tables.
const (
	tU32 = 'u'
	tI32 = 'i'
	tF32 = 'f'
	tU64 = 'U'
	tStr = 's'
)

type enc struct{ b []byte }

func (e *enc) u32(v uint32)  { e.b = nat.AppendUint32(e.b, v) }
func (e *enc) i32(v int32)   { e.u32(uint32(v)) }
func (e *enc) f32(v float32) { e.u32(math.Float32bits(v)) }
func (e *enc) u64(v uint64)  { e.b = nat.AppendUint64(e.b, v) }
func (e *enc) str(s string) {
	e.u32(uint32(len(s) + 1))
	e.b = append(e.b, s...)
	e.b = append(e.b, 0)
	for len(e.b)%4 != 0 {
		e.b = append(e.b, 0)
	}
}

// pack builds a complete message from a body encoder.
func pack(obj uint64, opcode uint32, body func(*enc)) []byte {
	e := &enc{b: make([]byte, headerLen, 64)}
	if body != nil {
		body(e)
	}
	nat.PutUint64(e.b[0:], obj)
	nat.PutUint32(e.b[8:], uint32(len(e.b)))
	nat.PutUint32(e.b[12:], opcode)
	return e.b
}

// readMsg reads one message and decodes its arguments with sig (a string of the
// type letters above). A nil sig skips the body (unknown object or opcode).
func readMsg(r io.Reader, sigFor func(obj uint64, opcode uint32) (string, bool)) (*msg, error) {
	var h [headerLen]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	m := &msg{obj: nat.Uint64(h[0:]), opcode: nat.Uint32(h[12:])}
	n := nat.Uint32(h[8:])
	if n < headerLen || n > 1<<20 {
		return nil, fmt.Errorf("ei: bad message length %d", n)
	}
	body := make([]byte, n-headerLen)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	sig, ok := sigFor(m.obj, m.opcode)
	if !ok {
		return m, nil // unknown: skipped, args stay nil
	}
	for _, t := range sig {
		var err error
		var v any
		v, body, err = take(t, body)
		if err != nil {
			return nil, err
		}
		m.args = append(m.args, v)
	}
	return m, nil
}

var errShort = errors.New("ei: truncated message")

func take(t rune, b []byte) (any, []byte, error) {
	switch t {
	case tU32:
		if len(b) < 4 {
			return nil, b, errShort
		}
		return nat.Uint32(b), b[4:], nil
	case tI32:
		if len(b) < 4 {
			return nil, b, errShort
		}
		return int32(nat.Uint32(b)), b[4:], nil
	case tF32:
		if len(b) < 4 {
			return nil, b, errShort
		}
		return math.Float32frombits(nat.Uint32(b)), b[4:], nil
	case tU64:
		if len(b) < 8 {
			return nil, b, errShort
		}
		return nat.Uint64(b), b[8:], nil
	case tStr:
		if len(b) < 4 {
			return nil, b, errShort
		}
		n := int(nat.Uint32(b))
		b = b[4:]
		pad := (n + 3) &^ 3
		if n < 0 || pad > len(b) {
			return nil, b, errShort
		}
		s := ""
		if n > 0 {
			s = string(b[:n-1]) // drop the NUL
		}
		return s, b[pad:], nil
	}
	return nil, b, fmt.Errorf("ei: unknown argument type %q", t)
}
