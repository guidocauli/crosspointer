// Package proto defines the wire format of CrossPointer
// (Guido Cauli <guido.cauli@gmail.com>): length-prefixed frames over TLS.
package proto

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// Version of the wire protocol.
const Version = 1

const maxFrame = 1 << 20

// Type identifies a frame.
type Type uint8

// Frame types.
const (
	THello  Type = 1  // JSON Hello (client -> source, and source -> client reply)
	TLayout Type = 2  // JSON geom.Layout (source -> client)
	TEnter  Type = 3  // int32 x, y: cursor enters this node at local (x,y)
	TLeave  Type = 4  // cursor leaves this node
	TMotion Type = 5  // int32 dx, dy: relative motion
	TButton Type = 6  // uint8 button, uint8 down
	TScroll Type = 7  // int32 dx, dy in 1/120 notch units
	TEdge   Type = 8  // int32 x, y, dir: owner node's cursor pushed against an edge
	TPing   Type = 9  // keepalive
	TBye    Type = 10 // orderly shutdown
)

// Hello is exchanged right after the TLS handshake.
type Hello struct {
	Version  int            `json:"version"`
	NodeID   string         `json:"node_id"`
	Name     string         `json:"name"`
	Monitors []geom.Monitor `json:"monitors,omitempty"`
}

// Conn is a framed, concurrency-safe writer plus a reader.
type Conn struct {
	r  *bufio.Reader
	wm sync.Mutex
	w  *bufio.Writer
}

// NewConn wraps a stream.
func NewConn(rw io.ReadWriter) *Conn {
	return &Conn{r: bufio.NewReaderSize(rw, 16<<10), w: bufio.NewWriterSize(rw, 16<<10)}
}

// Write sends one frame and flushes it.
func (c *Conn) Write(t Type, payload []byte) error {
	if len(payload) > maxFrame {
		return errors.New("proto: frame too large")
	}
	c.wm.Lock()
	defer c.wm.Unlock()
	var hdr [5]byte
	hdr[0] = byte(t)
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if _, err := c.w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := c.w.Write(payload); err != nil {
		return err
	}
	return c.w.Flush()
}

// WriteJSON sends a JSON-encoded frame.
func (c *Conn) WriteJSON(t Type, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Write(t, b)
}

// Read receives the next frame.
func (c *Conn) Read() (Type, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(c.r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("proto: frame of %d bytes exceeds limit", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(c.r, buf); err != nil {
		return 0, nil, err
	}
	return Type(hdr[0]), buf, nil
}

// Ints encodes int32 values big-endian.
func Ints(v ...int) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.BigEndian.PutUint32(b[4*i:], uint32(int32(x)))
	}
	return b
}

// ParseInts decodes exactly n int32 values.
func ParseInts(b []byte, n int) ([]int, error) {
	if len(b) != 4*n {
		return nil, fmt.Errorf("proto: payload is %d bytes, want %d", len(b), 4*n)
	}
	out := make([]int, n)
	for i := range out {
		out[i] = int(int32(binary.BigEndian.Uint32(b[4*i:])))
	}
	return out, nil
}
