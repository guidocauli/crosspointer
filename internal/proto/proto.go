// Package proto defines the wire format of CrossPointer
// (Guido Cauli <guido.cauli@gmail.com>): length-prefixed frames over TLS.
package proto

import (
	"bufio"
	"bytes"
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
	TPing   Type = 9  // keepalive; a payload, if any, is echoed in a TPong
	TBye    Type = 10 // orderly shutdown
	TPong   Type = 12 // answer to a TPing with a payload (to measure the round trip)
	TKey    Type = 11 // uint16 key code (Linux evdev, big-endian), uint8 down: keyboard event
	// Clipboard, moved only when pasted: an announcement says where the last copy
	// is, a request asks for it when an application pastes, the data answers.
	TClipAnnounce Type = 13 // JSON ClipAnnounce
	TClipRequest  Type = 14 // JSON ClipRequest
	TClipData     Type = 15 // JSON ClipData
)

// Hello is exchanged right after the TLS handshake.
type Hello struct {
	Version  int            `json:"version"`
	NodeID   string         `json:"node_id"`
	Name     string         `json:"name"`
	Monitors []geom.Monitor `json:"monitors,omitempty"`
	// Keyboard: from a client, "I accept keystrokes from the source"; from the
	// source, "I share my keyboard".
	Keyboard bool `json:"keyboard,omitempty"`
	// Clipboard: this side shares the clipboard (both sides must).
	Clipboard bool `json:"clipboard,omitempty"`
	// Role is "source" or "client": there is exactly one source, and two
	// computers claiming to be one must not talk to each other.
	Role string `json:"role,omitempty"`
}

// Roles carried in Hello.Role.
const (
	RoleSource = "source"
	RoleClient = "client"
)

// Key encodes a TKey payload.
func Key(code uint16, down bool) []byte {
	d := byte(0)
	if down {
		d = 1
	}
	return []byte{byte(code >> 8), byte(code), d}
}

// ParseKey decodes a TKey payload.
func ParseKey(b []byte) (code uint16, down bool, err error) {
	if len(b) != 3 {
		return 0, false, fmt.Errorf("proto: key frame is %d bytes, want 3", len(b))
	}
	return uint16(b[0])<<8 | uint16(b[1]), b[2] == 1, nil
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
	if len(payload) > frameLimit(t) {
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
	if int64(n) > int64(frameLimit(Type(hdr[0]))) {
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

// MaxClip is the largest clipboard text moved (bytes).
const MaxClip = 4 << 20

// ClipAnnounce says that node Origin holds the newest clipboard, version Seq.
type ClipAnnounce struct {
	Origin string `json:"origin"`
	Seq    uint64 `json:"seq"`
}

// ClipRequest asks for the clipboard of Origin (answered with ClipData, same Req).
type ClipRequest struct {
	Req    uint32 `json:"req"`
	Origin string `json:"origin"`
	Seq    uint64 `json:"seq"`
}

// ClipData answers a ClipRequest. On the wire (TClipData) it is a JSON
// header without the text, a zero byte, then the text as it is: JSON would
// inflate it (escapes) past the frame limit.
type ClipData struct {
	Req  uint32 `json:"req"`
	OK   bool   `json:"ok"`
	Text string `json:"-"`
	Err  string `json:"err,omitempty"`
}

// frameLimit is the largest payload of a frame of type t.
func frameLimit(t Type) int {
	if t == TClipData {
		return MaxClip + 4096
	}
	return maxFrame
}

// EncodeClipData builds the payload of a TClipData frame.
func EncodeClipData(d ClipData) []byte {
	h, _ := json.Marshal(d)
	b := make([]byte, 0, len(h)+1+len(d.Text))
	b = append(append(h, 0), d.Text...)
	return b
}

// DecodeClipData parses the payload of a TClipData frame.
func DecodeClipData(b []byte) (ClipData, error) {
	var d ClipData
	i := bytes.IndexByte(b, 0)
	if i < 0 {
		return d, errors.New("proto: clipboard data without header")
	}
	if err := json.Unmarshal(b[:i], &d); err != nil {
		return d, err
	}
	d.Text = string(b[i+1:])
	return d, nil
}
