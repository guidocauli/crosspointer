//go:build linux

package input

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// ---- a fake xdg-desktop-portal on a private bus, backed by a real libeis server ----

type fakePortal struct {
	conn *dbus.Conn
	mu   sync.Mutex
	eis  map[string]string // interface -> EIS socket path
	log  []string
	rel  map[string]dbus.Variant
	clip *fakeClip
}

func (f *fakePortal) note(s string) { f.mu.Lock(); f.log = append(f.log, s); f.mu.Unlock() }

func (f *fakePortal) respond(sender dbus.Sender, opts map[string]dbus.Variant, res map[string]dbus.Variant) dbus.ObjectPath {
	tok := opts["handle_token"].Value().(string)
	path := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + strings.ReplaceAll(strings.TrimPrefix(string(sender), ":"), ".", "_") + "/" + tok)
	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = f.conn.Emit(path, ifRequest+".Response", uint32(0), res)
	}()
	return path
}

func sessionOf(opts map[string]dbus.Variant) string {
	return "/org/freedesktop/portal/desktop/session/x/" + opts["session_handle_token"].Value().(string)
}

func (f *fakePortal) fd(iface string) (dbus.UnixFD, *dbus.Error) {
	c, err := net.Dial("unix", f.eis[iface])
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	file, _ := c.(*net.UnixConn).File()
	c.Close()
	// the library duplicates the descriptor while sending; keep it valid until then
	fd := dbus.UnixFD(file.Fd())
	go func() { time.Sleep(time.Second); file.Close() }()
	return fd, nil
}

type fakeRemote struct{ f *fakePortal }

func (r fakeRemote) CreateSession(s dbus.Sender, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	return r.f.respond(s, o, map[string]dbus.Variant{"session_handle": dbus.MakeVariant(sessionOf(o))}), nil
}
func (r fakeRemote) SelectDevices(s dbus.Sender, sess dbus.ObjectPath, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	r.f.note(fmt.Sprintf("SelectDevices types=%v", o["types"].Value()))
	return r.f.respond(s, o, nil), nil
}
func (r fakeRemote) Start(s dbus.Sender, sess dbus.ObjectPath, parent string, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	res := map[string]dbus.Variant{}
	r.f.mu.Lock()
	c := r.f.clip
	r.f.mu.Unlock()
	if c != nil {
		c.mu.Lock()
		res["clipboard_enabled"] = dbus.MakeVariant(c.asked[sess])
		c.mu.Unlock()
	}
	return r.f.respond(s, o, res), nil
}
func (r fakeRemote) ConnectToEIS(sess dbus.ObjectPath, o map[string]dbus.Variant) (dbus.UnixFD, *dbus.Error) {
	return r.f.fd(ifRemote)
}

type fakeCapture struct{ f *fakePortal }

func (r fakeCapture) CreateSession(s dbus.Sender, parent string, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	r.f.note(fmt.Sprintf("CaptureSession capabilities=%v", o["capabilities"].Value()))
	return r.f.respond(s, o, map[string]dbus.Variant{"session_handle": dbus.MakeVariant(sessionOf(o))}), nil
}
func (r fakeCapture) GetZones(s dbus.Sender, sess dbus.ObjectPath, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	zones := []struct {
		W, H uint32
		X, Y int32
	}{{1920, 1080, 0, 0}}
	return r.f.respond(s, o, map[string]dbus.Variant{"zones": dbus.MakeVariant(zones), "zone_set": dbus.MakeVariant(uint32(1))}), nil
}
func (r fakeCapture) SetPointerBarriers(s dbus.Sender, sess dbus.ObjectPath, o map[string]dbus.Variant, bars []map[string]dbus.Variant, zset uint32) (dbus.ObjectPath, *dbus.Error) {
	r.f.note("barriers " + strings.Join(func() (l []string) {
		for _, b := range bars {
			l = append(l, tostr(b["position"].Value()))
		}
		return
	}(), ";"))
	return r.f.respond(s, o, nil), nil
}
func (r fakeCapture) Enable(sess dbus.ObjectPath, o map[string]dbus.Variant) *dbus.Error {
	r.f.note("Enable")
	return nil
}
func (r fakeCapture) Release(sess dbus.ObjectPath, o map[string]dbus.Variant) *dbus.Error {
	r.f.mu.Lock()
	r.f.rel = o
	r.f.mu.Unlock()
	return nil
}
func (r fakeCapture) ConnectToEIS(sess dbus.ObjectPath, o map[string]dbus.Variant) (dbus.UnixFD, *dbus.Error) {
	return r.f.fd(ifCapture)
}

type fakeSession struct{}

func (fakeSession) Close() *dbus.Error { return nil }

func tostr(v any) string { return fmt.Sprint(v) }

// startEIS builds and runs the libeis test server of the ei package.
func startEIS(t *testing.T, dir, mode string, gated bool) (sock string, lines chan string, stdin io.WriteCloser) {
	t.Helper()
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc non disponibile")
	}
	if exec.Command("pkg-config", "--exists", "libeis-1.0").Run() != nil {
		t.Skip("libeis non disponibile")
	}
	bin := filepath.Join(dir, "eis_"+mode)
	flags, _ := exec.Command("pkg-config", "--cflags", "--libs", "libeis-1.0").Output()
	args := append([]string{"-o", bin, "../ei/testdata/eis_server.c"}, strings.Fields(string(flags))...)
	if out, err := exec.Command("gcc", args...).CombinedOutput(); err != nil {
		t.Fatalf("gcc: %v\n%s", err, out)
	}
	sock = filepath.Join(dir, "eis_"+mode+".sock")
	a := []string{sock, mode}
	if gated {
		a = append(a, "gate")
	}
	cmd := exec.Command(bin, a...)
	out, _ := cmd.StdoutPipe()
	stdin, _ = cmd.StdinPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	lines = make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	if l := <-lines; l != "READY" {
		t.Fatalf("eis: %q", l)
	}
	return
}

func newFake(t *testing.T, capture, remote string) *fakePortal {
	t.Helper()
	for _, tool := range []string{"gcc", "dbus-daemon"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " non disponibile")
		}
	}
	if exec.Command("pkg-config", "--exists", "libeis-1.0").Run() != nil {
		t.Skip("libeis non disponibile")
	}
	cmd := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address=1")
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	addr, _ := bufio.NewReader(out).ReadString('\n')
	addr = strings.TrimSpace(addr)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", addr)
	if len(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) == 0 {
		t.Fatal("no bus")
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	f := &fakePortal{conn: conn, eis: map[string]string{ifCapture: capture, ifRemote: remote}}
	_ = conn.Export(fakeRemote{f}, portalPath, ifRemote)
	_ = conn.Export(fakeCapture{f}, portalPath, ifCapture)
	if _, err := conn.RequestName(portalName, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	return f
}

func waitLine(t *testing.T, lines chan string, want string) {
	t.Helper()
	for {
		select {
		case l := <-lines:
			if strings.HasPrefix(l, want) {
				if l != want {
					t.Fatalf("got %q, want %q", l, want)
				}
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout waiting for %q", want)
		}
	}
}

func TestPortalClientInjects(t *testing.T) {
	dir := t.TempDir()
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc")
	}
	sock, lines, _ := startEIS(t, dir, "sender", false)
	newFake(t, "", sock)
	p := NewPortal("client", nil)
	defer p.Close()
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	ms, err := p.Monitors()
	if err != nil || len(ms) != 1 || ms[0].Rect != (geom.Rect{W: 1920, H: 1080}) {
		t.Fatalf("monitors %v %v", ms, err)
	}
	if err := p.Move(4, -2); err != nil {
		t.Fatal(err)
	}
	waitLine(t, lines, "MOTION 4.00 -2.00")
	if err := p.Warp(100, 200); err != nil {
		t.Fatal(err)
	}
	waitLine(t, lines, "ABS 100.00 200.00")
	if x, y, ok := p.Position(); !ok || x != 100 || y != 200 {
		t.Fatalf("position %d,%d", x, y)
	}
	if err := p.Press(Right, true); err != nil {
		t.Fatal(err)
	}
	waitLine(t, lines, "BUTTON 273 1")
	if err := p.Wheel(0, 120); err != nil { // up
		t.Fatal(err)
	}
	waitLine(t, lines, "SCROLL 0 -120")
}

func TestPortalSourceCaptures(t *testing.T) {
	dir := t.TempDir()
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc")
	}
	sock, _, stdin := startEIS(t, dir, "receiver", true)
	f := newFake(t, sock, "")
	p := NewPortal("source", nil)
	defer p.Close()
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	if ms, _ := p.Monitors(); len(ms) != 1 || ms[0].Rect.W != 1920 {
		t.Fatalf("zones %v", ms)
	}
	if err := p.SetBarriers([]geom.Segment{{X1: 1919, Y1: 0, X2: 1919, Y2: 1079, Dir: geom.Right}}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	log := strings.Join(f.log, "|")
	f.mu.Unlock()
	if !strings.Contains(log, "Enable") {
		t.Fatalf("not enabled: %s", log)
	}
	// the compositor reports the cursor touching barrier 1
	sess := string(p.capS)
	_ = f.conn.Emit(dbus.ObjectPath(sess), ifCapture+".Activated", dbus.ObjectPath(sess), map[string]dbus.Variant{
		"activation_id":   dbus.MakeVariant(uint32(7)),
		"barrier_id":      dbus.MakeVariant(uint32(1)),
		"cursor_position": dbus.MakeVariant([]float64{1919, 500}),
	})
	select {
	case a := <-p.Activations():
		if a.X != 1919 || a.Y != 500 || a.Dir != geom.Right {
			t.Fatalf("activation %+v", a)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no activation")
	}
	if err := p.SetGrab(true); err != nil {
		t.Fatal(err)
	}
	_, _ = stdin.Write([]byte("go\n"))
	want := []Event{
		{Kind: Motion, DX: 5, DY: -3},
		{Kind: ButtonEvent, Button: Left, Down: true},
		{Kind: ButtonEvent, Button: Left, Down: false},
		{Kind: Scroll, DY: -120},
	}
	for i, w := range want {
		select {
		case e := <-p.Events():
			if e != w {
				t.Fatalf("event %d: %+v, want %+v", i, e, w)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("event %d missing", i)
		}
	}
	if err := p.SetGrab(false); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	rel := f.rel
	f.mu.Unlock()
	if rel["activation_id"].Value() != uint32(7) {
		t.Fatalf("release %v", rel)
	}
	if pos, _ := rel["cursor_position"].Value().([]float64); len(pos) != 2 || pos[0] != 1916 || pos[1] != 500 {
		t.Fatalf("release position %v", rel["cursor_position"])
	}
}

func (f *fakePortal) logged() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.log, "|")
}

func TestPortalClientKeys(t *testing.T) {
	dir := t.TempDir()
	sock, lines, _ := startEIS(t, dir, "sender", false)
	f := newFake(t, "", sock)
	p := NewPortal("client", nil)
	p.EnableKeyboard(true)
	defer p.Close()
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.logged(), "SelectDevices types=3") {
		t.Fatalf("the keyboard must be requested with the pointer: %s", f.logged())
	}
	var kb Keyboard = p
	if err := kb.Key(30, true); err != nil {
		t.Fatal(err)
	}
	waitLine(t, lines, "KEY 30 1")
	if err := kb.Key(30, false); err != nil {
		t.Fatal(err)
	}
	waitLine(t, lines, "KEY 30 0")
	if err := kb.SetKeyboardGrab(true); err != ErrUnsupported {
		t.Fatalf("a client cannot capture: %v", err)
	}
}

func TestPortalClientWithoutKeyboardRefuses(t *testing.T) {
	dir := t.TempDir()
	sock, _, _ := startEIS(t, dir, "sender", false)
	f := newFake(t, "", sock)
	p := NewPortal("client", nil)
	defer p.Close()
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.logged(), "SelectDevices types=2") {
		t.Fatalf("pointer only expected: %s", f.logged())
	}
	if err := p.Key(30, true); err != ErrUnsupported {
		t.Fatalf("Key without keyboard: %v", err)
	}
}

func portalSourceKeys(t *testing.T, forward bool) []Event {
	dir := t.TempDir()
	sock, _, stdin := startEIS(t, dir, "receiver", true)
	f := newFake(t, sock, "")
	p := NewPortal("source", nil)
	p.EnableKeyboard(true)
	t.Cleanup(func() { p.Close() })
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.logged(), "CaptureSession capabilities=3") {
		t.Fatalf("the keyboard must be captured with the pointer: %s", f.logged())
	}
	if err := p.SetBarriers([]geom.Segment{{X1: 1919, Y1: 0, X2: 1919, Y2: 1079, Dir: geom.Right}}); err != nil {
		t.Fatal(err)
	}
	sess := string(p.capS)
	_ = f.conn.Emit(dbus.ObjectPath(sess), ifCapture+".Activated", dbus.ObjectPath(sess), map[string]dbus.Variant{
		"activation_id":   dbus.MakeVariant(uint32(7)),
		"barrier_id":      dbus.MakeVariant(uint32(1)),
		"cursor_position": dbus.MakeVariant([]float64{1919, 500}),
	})
	<-p.Activations()
	if err := p.SetGrab(true); err != nil {
		t.Fatal(err)
	}
	if err := p.SetKeyboardGrab(forward); err != nil {
		t.Fatal(err)
	}
	_, _ = stdin.Write([]byte("go\n"))
	var got []Event
	deadline := time.After(2 * time.Second)
	for {
		select {
		case e := <-p.Events():
			got = append(got, e)
			if e.Kind == Scroll && !forward {
				time.Sleep(200 * time.Millisecond) // let the keys that follow be dropped
				for len(p.Events()) > 0 {
					got = append(got, <-p.Events())
				}
				return got
			}
			if e.Kind == KeyEvent && !e.Down {
				return got
			}
		case <-deadline:
			return got
		}
	}
}

func TestPortalSourceForwardsKeys(t *testing.T) {
	got := portalSourceKeys(t, true)
	n := len(got)
	if n < 2 || got[n-2] != (Event{Kind: KeyEvent, Key: 30, Down: true}) || got[n-1] != (Event{Kind: KeyEvent, Key: 30}) {
		t.Fatalf("events: %+v", got)
	}
}

func TestPortalSourceDropsKeysWhenNotForwarding(t *testing.T) {
	for _, e := range portalSourceKeys(t, false) {
		if e.Kind == KeyEvent {
			t.Fatalf("a key leaked: %+v", e)
		}
	}
}
