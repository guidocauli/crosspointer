//go:build linux

package input

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// fakeClip plays the desktop's clipboard behind the portal.
type fakeClip struct {
	f       *fakePortal
	mu      sync.Mutex
	asked   map[dbus.ObjectPath]bool
	text    string // what a desktop application copied
	serial  uint32
	written chan string
}

func (c *fakeClip) RequestClipboard(sess dbus.ObjectPath, o map[string]dbus.Variant) *dbus.Error {
	c.mu.Lock()
	c.asked[sess] = true
	c.mu.Unlock()
	return nil
}

func (c *fakeClip) SetSelection(sess dbus.ObjectPath, o map[string]dbus.Variant) *dbus.Error {
	c.f.note("SetSelection")
	go c.f.conn.Emit(portalPath, ifClip+".SelectionOwnerChanged", sess,
		map[string]dbus.Variant{"mime_types": o["mime_types"], "session_is_owner": dbus.MakeVariant(true)})
	return nil
}

func (c *fakeClip) SelectionRead(sess dbus.ObjectPath, mime string) (dbus.UnixFD, *dbus.Error) {
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC); err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	c.mu.Lock()
	text := c.text
	c.mu.Unlock()
	go func() {
		w := os.NewFile(uintptr(p[1]), "w")
		io.WriteString(w, text)
		w.Close()
	}()
	r := os.NewFile(uintptr(p[0]), "r")
	go func() { time.Sleep(time.Second); r.Close() }()
	return dbus.UnixFD(p[0]), nil
}

func (c *fakeClip) SelectionWrite(sess dbus.ObjectPath, serial uint32) (dbus.UnixFD, *dbus.Error) {
	var p [2]int
	if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC); err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	go func() {
		r := os.NewFile(uintptr(p[0]), "r")
		b, _ := io.ReadAll(r)
		r.Close()
		c.written <- string(b)
	}()
	w := os.NewFile(uintptr(p[1]), "w")
	go func() { time.Sleep(time.Second); w.Close() }()
	return dbus.UnixFD(p[1]), nil
}

func (c *fakeClip) SelectionWriteDone(sess dbus.ObjectPath, serial uint32, ok bool) *dbus.Error {
	if !ok {
		c.written <- "<failed>"
	}
	return nil
}

// copy simulates an application of the desktop copying.
func (c *fakeClip) copy(sess dbus.ObjectPath, text string) {
	c.mu.Lock()
	c.text = text
	c.mu.Unlock()
	_ = c.f.conn.Emit(portalPath, ifClip+".SelectionOwnerChanged", sess, map[string]dbus.Variant{
		"mime_types": dbus.MakeVariant([]string{"text/plain;charset=utf-8", "image/png"}), "session_is_owner": dbus.MakeVariant(false)})
}

// paste simulates an application of the desktop pasting our selection.
func (c *fakeClip) paste(sess dbus.ObjectPath) string {
	c.mu.Lock()
	c.serial++
	s := c.serial
	c.mu.Unlock()
	_ = c.f.conn.Emit(portalPath, ifClip+".SelectionTransfer", sess, "text/plain;charset=utf-8", s)
	select {
	case t := <-c.written:
		return t
	case <-time.After(5 * time.Second):
		return "<timeout>"
	}
}

func withFakeClip(t *testing.T, f *fakePortal) *fakeClip {
	c := &fakeClip{f: f, asked: map[dbus.ObjectPath]bool{}, written: make(chan string, 4)}
	if err := f.conn.Export(c, portalPath, ifClip); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.clip = c
	f.mu.Unlock()
	return c
}

func portalClipCase(t *testing.T, p *Portal, fc *fakeClip) {
	t.Helper()
	cb, ok := p.PortalClipboard()
	if !ok {
		t.Fatal("no portal clipboard")
	}
	var seen atomic.Int32
	if err := cb.WatchClipboard(func() { seen.Add(1) }); err != nil {
		t.Fatal(err)
	}
	p.clip.mu.Lock()
	sess := p.clip.session
	p.clip.mu.Unlock()
	fc.mu.Lock()
	asked := fc.asked[sess]
	fc.mu.Unlock()
	if !asked {
		t.Fatalf("RequestClipboard not sent for %s", sess)
	}
	fc.copy(sess, "dal desktop ✓")
	for i := 0; i < 200 && seen.Load() == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if seen.Load() == 0 {
		t.Fatal("the copy was not seen")
	}
	if got, err := cb.ReadClipboard(); err != nil || got != "dal desktop ✓" {
		t.Fatalf("read %q, %v", got, err)
	}
	var fetched atomic.Int32
	want := strings.Repeat("remoto ", 100000)
	if err := cb.OfferClipboard(func() (string, error) { fetched.Add(1); return want, nil }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if fetched.Load() != 0 {
		t.Fatal("fetched before paste")
	}
	if n := seen.Load(); n != 1 {
		t.Fatalf("own selection seen as a copy (%d)", n)
	}
	if _, err := cb.ReadClipboard(); err == nil {
		t.Fatal("remote text read as local")
	}
	for i := 0; i < 2; i++ {
		if got := fc.paste(sess); got != want {
			t.Fatalf("paste %d: %d bytes (%.20q)", i, len(got), got)
		}
	}
	if fetched.Load() != 1 {
		t.Fatalf("fetched %d times", fetched.Load())
	}
}

func TestPortalClipboardClient(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc")
	}
	sock, _, _ := startEIS(t, t.TempDir(), "sender", false)
	f := newFake(t, "", sock)
	fc := withFakeClip(t, f)
	p := NewPortal("client", nil)
	p.EnableClipboard(true)
	defer p.Close()
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	portalClipCase(t, p, fc)
}

func TestPortalClipboardSource(t *testing.T) {
	f := newFake(t, "", "")
	fc := withFakeClip(t, f)
	p := NewPortal("source", nil)
	p.EnableClipboard(true)
	defer p.Close()
	// no capture session needed: the clipboard opens its own RemoteDesktop session
	portalClipCase(t, p, fc)
	if !strings.Contains(f.logged(), "SelectDevices") {
		t.Fatal("no RemoteDesktop session for the clipboard")
	}
}

func TestPortalWithoutClipboard(t *testing.T) {
	f := newFake(t, "", "")
	_ = f
	p := NewPortal("source", nil)
	p.EnableClipboard(true)
	defer p.Close()
	cb, _ := p.PortalClipboard()
	if err := cb.WatchClipboard(func() {}); err == nil {
		t.Fatal("a portal without the clipboard was accepted")
	}
}
