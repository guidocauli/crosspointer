package engine

import (
	"testing"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/input"
)

func keysOn(share, accept bool) func(*SourceOptions, *ClientOptions) {
	return func(s *SourceOptions, c *ClientOptions) { s.ShareKeyboard, c.AcceptKeyboard = share, accept }
}

// cross hands the cursor to the client and waits for it to arrive.
func cross(t *testing.T, r *rig) {
	t.Helper()
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 0}
	if err := r.src.SetLayout(l); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	r.srcB.SetPosition(1919, 300)
	waitFor(t, "cursor handed to client", func() bool { return r.src.Owner() == "cli" })
}

func TestKeyboardFollowsTheMouse(t *testing.T) {
	r := newRigEdge(t, true, false, keysOn(true, true))
	cross(t, r)
	waitFor(t, "keyboard captured", func() bool { return r.srcB.KeyboardGrabbed() })

	r.srcB.Emit(input.Event{Kind: input.KeyEvent, Key: 42, Down: true}) // shift
	r.srcB.Emit(input.Event{Kind: input.KeyEvent, Key: 30, Down: true}) // a
	r.srcB.Emit(input.Event{Kind: input.KeyEvent, Key: 30, Down: false})
	waitFor(t, "keys on the client", func() bool {
		return has(r.cliB, "key 42 true") && has(r.cliB, "key 30 true") && has(r.cliB, "key 30 false")
	})

	// the cursor goes back: keys held on the client are released, the keyboard returns local
	r.cliB.SetPosition(40, 120)
	time.Sleep(150 * time.Millisecond)
	r.cliB.SetPosition(0, 120)
	r.srcB.Emit(input.Event{Kind: input.Motion, DX: -20})
	waitFor(t, "shift released on the client", func() bool { return has(r.cliB, "key 42 false") })
	waitFor(t, "keyboard local again", func() bool { return !r.srcB.KeyboardGrabbed() })
}

func TestKeyboardOffByDefault(t *testing.T) {
	for name, o := range map[string]func(*SourceOptions, *ClientOptions){
		"source does not share":  keysOn(false, true),
		"client does not accept": keysOn(true, false),
		"default":                func(*SourceOptions, *ClientOptions) {},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRigEdge(t, true, false, o)
			cross(t, r)
			if r.srcB.KeyboardGrabbed() {
				t.Fatal("the keyboard must stay local")
			}
			r.srcB.Emit(input.Event{Kind: input.KeyEvent, Key: 30, Down: true}) // dropped: not grabbed
			time.Sleep(50 * time.Millisecond)
			for _, e := range r.cliB.Entries() {
				if len(e) > 3 && e[:3] == "key" {
					t.Fatalf("a key reached the client: %s", e)
				}
			}
		})
	}
}

func TestKeyboardClientRefusesInjection(t *testing.T) {
	// a source that shares to a client that does not accept never grabs, and a
	// forged key frame is not injected either
	r := newRigEdge(t, true, false, keysOn(true, false))
	cross(t, r)
	if err := r.cli.handle(11, []byte{0, 30, 1}); err != nil {
		t.Fatal(err)
	}
	for _, e := range r.cliB.Entries() {
		if len(e) > 3 && e[:3] == "key" {
			t.Fatalf("injected despite the refusal: %s", e)
		}
	}
}

func TestKeyboardEmergencyRelease(t *testing.T) {
	r := newRigEdge(t, true, false, keysOn(true, true))
	cross(t, r)
	waitFor(t, "keyboard captured", func() bool { return r.srcB.KeyboardGrabbed() })
	r.srcB.Emit(input.Event{Kind: input.KeyEvent, Key: 29, Down: true}) // Left Ctrl
	r.srcB.Emit(input.Event{Kind: input.KeyEvent, Key: 56, Down: true}) // Left Alt
	r.srcB.Emit(input.Event{Kind: input.KeyEvent, Key: 70, Down: true}) // Scroll Lock
	waitFor(t, "cursor back", func() bool { return r.src.Owner() == "src" })
	waitFor(t, "keyboard back", func() bool { return !r.srcB.KeyboardGrabbed() })
	waitFor(t, "mouse back", func() bool { return !r.srcB.Grabbed() })
}

func TestKeyboardReleasedWhenPeerLost(t *testing.T) {
	r := newRigEdge(t, true, false, keysOn(true, true))
	cross(t, r)
	waitFor(t, "keyboard captured", func() bool { return r.srcB.KeyboardGrabbed() })
	r.src.Kick("cli")
	waitFor(t, "keyboard back", func() bool { return !r.srcB.KeyboardGrabbed() })
}
