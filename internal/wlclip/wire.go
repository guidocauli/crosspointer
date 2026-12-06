//go:build linux

// Package wlclip reaches the clipboard of a Wayland compositor through the
// data-control protocol (ext-data-control-v1 or wlr-data-control-unstable-v1):
// ION/Core:WM, Niri, Sway, Hyprland, KDE. It speaks the Wayland wire
// protocol directly, without libwayland.
//
// CrossPointer - Guido Cauli <guido.cauli@gmail.com>
package wlclip

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// conn is a Wayland client connection: it sends requests and splits the
// incoming stream into events.
type conn struct {
	c *net.UnixConn

	wmu    sync.Mutex
	nextID uint32

	rbuf []byte
	fds  []int
}

func dial() (*conn, error) {
	name := os.Getenv("WAYLAND_DISPLAY")
	if name == "" {
		return nil, errors.New("not a Wayland session")
	}
	path := name
	if !filepath.IsAbs(name) {
		dir := os.Getenv("XDG_RUNTIME_DIR")
		if dir == "" {
			return nil, errors.New("XDG_RUNTIME_DIR is not set")
		}
		path = filepath.Join(dir, name)
	}
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	return &conn{c: c, nextID: 2}, nil
}

func (c *conn) close() { c.c.Close() }

func (c *conn) newID() uint32 {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	id := c.nextID
	c.nextID++
	return id
}

// msg builds a request.
type msg struct {
	b   []byte
	fds []int
}

func (m *msg) uint(v uint32) *msg {
	m.b = binary.LittleEndian.AppendUint32(m.b, v)
	return m
}

func (m *msg) str(s string) *msg {
	n := len(s) + 1
	m.uint(uint32(n))
	m.b = append(m.b, s...)
	m.b = append(m.b, 0)
	for n%4 != 0 {
		m.b = append(m.b, 0)
		n++
	}
	return m
}

func (m *msg) fd(fd int) *msg { m.fds = append(m.fds, fd); return m }

// send writes the request opcode op of object id.
func (c *conn) send(id uint32, op uint16, m *msg) error {
	if m == nil {
		m = &msg{}
	}
	h := make([]byte, 8, 8+len(m.b))
	binary.LittleEndian.PutUint32(h, id)
	binary.LittleEndian.PutUint32(h[4:], uint32(8+len(m.b))<<16|uint32(op))
	h = append(h, m.b...)
	var oob []byte
	if len(m.fds) > 0 {
		oob = syscall.UnixRights(m.fds...)
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, _, err := c.c.WriteMsgUnix(h, oob, nil)
	return err
}

// event is one message from the compositor.
type event struct {
	id   uint32
	op   uint16
	args []byte
	c    *conn
}

func (e *event) uint() uint32 {
	if len(e.args) < 4 {
		return 0
	}
	v := binary.LittleEndian.Uint32(e.args)
	e.args = e.args[4:]
	return v
}

func (e *event) str() string {
	n := int(e.uint())
	if n == 0 || n > len(e.args) {
		return ""
	}
	s := string(e.args[:n-1])
	p := (n + 3) &^ 3
	if p > len(e.args) {
		p = len(e.args)
	}
	e.args = e.args[p:]
	return s
}

// fd takes the next file descriptor received with the stream.
func (e *event) fd() (int, error) {
	if len(e.c.fds) == 0 {
		return -1, errors.New("wayland: a file descriptor is missing")
	}
	fd := e.c.fds[0]
	e.c.fds = e.c.fds[1:]
	return fd, nil
}

// next reads the next event (only from the reading goroutine).
func (c *conn) next() (*event, error) {
	for {
		if len(c.rbuf) >= 8 {
			size := int(binary.LittleEndian.Uint32(c.rbuf[4:]) >> 16)
			if size < 8 {
				return nil, fmt.Errorf("wayland: bad message size %d", size)
			}
			if len(c.rbuf) >= size {
				e := &event{
					id:   binary.LittleEndian.Uint32(c.rbuf),
					op:   uint16(binary.LittleEndian.Uint32(c.rbuf[4:])),
					args: append([]byte(nil), c.rbuf[8:size]...),
					c:    c,
				}
				c.rbuf = c.rbuf[size:]
				return e, nil
			}
		}
		buf := make([]byte, 4096)
		oob := make([]byte, syscall.CmsgSpace(28*4))
		n, oobn, _, _, err := c.c.ReadMsgUnix(buf, oob)
		if err != nil {
			return nil, err
		}
		if oobn > 0 {
			if cms, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
				for _, cm := range cms {
					if fds, err := syscall.ParseUnixRights(&cm); err == nil {
						c.fds = append(c.fds, fds...)
					}
				}
			}
		}
		if n == 0 {
			return nil, errors.New("wayland: the compositor closed the connection")
		}
		c.rbuf = append(c.rbuf, buf[:n]...)
	}
}
