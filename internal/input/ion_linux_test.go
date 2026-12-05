//go:build linux

package input

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestIONLive runs against a real ION compositor (nested on a virtual X
// server). Enable with CROSSPOINTER_ION_DISPLAY=:97 and XDG_RUNTIME_DIR pointing
// at the compositor's runtime dir; needs xdotool to play the physical mouse.
func TestIONLive(t *testing.T) {
	disp := os.Getenv("CROSSPOINTER_ION_DISPLAY")
	if disp == "" {
		t.Skip("set CROSSPOINTER_ION_DISPLAY (nested ION on Xvfb)")
	}
	b := DetectION()
	if b == nil {
		t.Fatal("no ION found")
	}
	defer b.Close()
	xdo := func(args ...string) {
		c := exec.Command("xdotool", args...)
		c.Env = append(os.Environ(), "DISPLAY="+disp)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("xdotool %v: %v %s", args, err, out)
		}
	}
	ms, err := b.Monitors()
	if err != nil || len(ms) != 1 {
		t.Fatalf("monitors: %v %v", ms, err)
	}
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.Warp(300, 200); err != nil {
		t.Fatal(err)
	}
	if x, y, ok := b.Position(); !ok || x != 300 || y != 200 {
		t.Fatalf("position %d,%d %v", x, y, ok)
	}
	if err := b.Move(15, -5); err != nil {
		t.Fatal(err)
	}
	if x, y, _ := b.Position(); x != 315 || y != 195 {
		t.Fatalf("after move %d,%d", x, y)
	}
	// grabbed: the physical mouse produces events and the cursor stays put
	xdo("mousemove", "640", "400")
	time.Sleep(200 * time.Millisecond)
	px, py, _ := b.Position()
	if err := b.SetGrab(true); err != nil {
		t.Fatal(err)
	}
	// the nested window reports absolute positions: the first one is the baseline
	xdo("mousemove", "500", "300")
	time.Sleep(100 * time.Millisecond)
	xdo("mousemove_relative", "--", "9", "4")
	xdo("click", "3")
	xdo("click", "5")
	var got []Event
	deadline := time.After(2 * time.Second)
	for len(got) < 4 {
		select {
		case e := <-b.Events():
			got = append(got, e)
		case <-deadline:
			t.Fatalf("events so far: %+v", got)
		}
	}
	if got[0].Kind != Motion || got[0].DX != 9 || got[0].DY != 4 {
		t.Errorf("motion: %+v", got[0])
	}
	if got[1].Kind != ButtonEvent || got[1].Button != Right || !got[1].Down || got[2].Down {
		t.Errorf("button: %+v %+v", got[1], got[2])
	}
	if got[3].Kind != Scroll || got[3].DY != -120 {
		t.Errorf("scroll: %+v", got[3])
	}
	if x, y, _ := b.Position(); x != px || y != py {
		t.Errorf("cursor moved while grabbed: %d,%d", x, y)
	}
	if err := b.SetGrab(false); err != nil {
		t.Fatal(err)
	}
	xdo("mousemove_relative", "--", "20", "0")
	time.Sleep(200 * time.Millisecond)
	if x, _, _ := b.Position(); x == px {
		t.Error("mouse still grabbed after release")
	}
}

// Two daemons on one compositor: the newer stream owns the grab, and the older
// one closing must not release it.
func TestIONStreamOwnership(t *testing.T) {
	if os.Getenv("CROSSPOINTER_ION_DISPLAY") == "" {
		t.Skip("set CROSSPOINTER_ION_DISPLAY (nested ION on Xvfb)")
	}
	a, b := DetectION(), DetectION()
	defer b.Close()
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.SetGrab(true); err != nil {
		t.Fatal(err)
	}
	a.Close()
	time.Sleep(200 * time.Millisecond)
	var r struct{ Grabbed bool }
	if err := b.call(map[string]any{"cmd": "share-cursor"}, &r); err != nil || !r.Grabbed {
		t.Fatalf("grab lost when the older stream closed: %+v %v", r, err)
	}
	_ = b.SetGrab(false)
}

// An ION that does not know the share-* commands (built without the patch) must
// be refused at Start with a clear message, not accepted silently.
func TestIONWithoutPatch(t *testing.T) {
	dir := t.TempDir()
	sock := dir + "/corewm.sock"
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					if _, err := r.ReadBytes('\n'); err != nil {
						return
					}
					_, _ = c.Write([]byte(`{"ok":false,"error":"unknown command"}` + "\n"))
				}
			}()
		}
	}()
	i := &ION{sock: sock, ev: make(chan Event, 4), done: make(chan struct{})}
	defer i.Close()
	err = i.Start()
	if err == nil || !strings.Contains(err.Error(), "does not support mouse sharing") {
		t.Fatalf("Start: %v", err)
	}
}

// A mock ION that speaks the keyboard commands: the backend must turn the
// compositor's key events into KeyEvents and its Key calls into share-key.
func TestIONKeyboardMock(t *testing.T) {
	dir := t.TempDir()
	sock := dir + "/corewm.sock"
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cmds := make(chan string, 16)
	stream := make(chan net.Conn, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadBytes('\n')
					if err != nil {
						return
					}
					l := string(line)
					cmds <- strings.TrimSpace(l)
					if strings.Contains(l, `"share-stream"`) {
						stream <- c
					}
					_, _ = c.Write([]byte(`{"ok":true}` + "\n"))
				}
			}()
		}
	}()
	i := &ION{sock: sock, ev: make(chan Event, 8), done: make(chan struct{})}
	defer i.Close()
	if err := i.Start(); err != nil {
		t.Fatal(err)
	}
	var kb Keyboard = i
	if err := kb.SetKeyboardGrab(true); err != nil {
		t.Fatal(err)
	}
	if err := kb.Key(30, true); err != nil {
		t.Fatal(err)
	}
	var seen []string
	for len(seen) < 3 {
		select {
		case c := <-cmds:
			seen = append(seen, c)
		case <-time.After(time.Second):
			t.Fatalf("commands so far: %v", seen)
		}
	}
	if !strings.Contains(seen[1], `"share-keys"`) || !strings.Contains(seen[1], `"on":true`) {
		t.Errorf("grab command: %s", seen[1])
	}
	if !strings.Contains(seen[2], `"share-key"`) || !strings.Contains(seen[2], `"code":30`) || !strings.Contains(seen[2], `"down":true`) {
		t.Errorf("key command: %s", seen[2])
	}
	// events pushed by the compositor on the stream
	sc := <-stream
	_, _ = sc.Write([]byte(`{"event":"key","code":30,"down":true}` + "\n" + `{"event":"key","code":0,"down":true}` + "\n" + `{"event":"key","code":42,"down":false}` + "\n"))
	for _, want := range []Event{{Kind: KeyEvent, Key: 30, Down: true}, {Kind: KeyEvent, Key: 42}} {
		select {
		case e := <-i.Events():
			if e != want {
				t.Fatalf("event %+v, want %+v", e, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("no event %+v", want)
		}
	}
}

// TestIONKeysLive: keys typed on the nested compositor's window arrive on the
// stream while the keyboard is captured, and share-key is accepted.
func TestIONKeysLive(t *testing.T) {
	disp := os.Getenv("CROSSPOINTER_ION_DISPLAY")
	if disp == "" {
		t.Skip("set CROSSPOINTER_ION_DISPLAY (nested ION on Xvfb)")
	}
	b := DetectION()
	if b == nil {
		t.Fatal("no ION found")
	}
	defer b.Close()
	xdo := func(args ...string) {
		c := exec.Command("xdotool", args...)
		c.Env = append(os.Environ(), "DISPLAY="+disp)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("xdotool %v: %v %s", args, err, out)
		}
	}
	// the nested window needs the X input focus to receive keys
	loc := exec.Command("xdotool", "getmouselocation", "--shell")
	loc.Env = append(os.Environ(), "DISPLAY="+disp)
	out, err := loc.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "WINDOW=") {
			xdo("windowfocus", strings.TrimPrefix(l, "WINDOW="))
		}
	}
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.SetKeyboardGrab(true); err != nil {
		t.Fatal(err)
	}
	xdo("keydown", "a")
	xdo("keyup", "a")
	for _, want := range []Event{{Kind: KeyEvent, Key: 30, Down: true}, {Kind: KeyEvent, Key: 30}} {
		select {
		case e := <-b.Events():
			if e != want {
				t.Fatalf("event %+v, want %+v", e, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no event %+v", want)
		}
	}
	if err := b.SetKeyboardGrab(false); err != nil {
		t.Fatal(err)
	}
	xdo("key", "b")
	select {
	case e := <-b.Events():
		t.Fatalf("event after the release: %+v", e)
	case <-time.After(300 * time.Millisecond):
	}
	// injection goes through the compositor's key path
	if err := b.Key(30, true); err != nil {
		t.Fatal(err)
	}
	if err := b.Key(30, false); err != nil {
		t.Fatal(err)
	}
	if err := b.Key(0, true); err == nil {
		t.Fatal("code 0 must be refused")
	}
}
