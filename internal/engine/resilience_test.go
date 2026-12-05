package engine

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/guidocauli/crosspointer/internal/input"
)

// flaky is a client backend whose injection fails.
type flaky struct{ *input.Fake }

func (f flaky) Move(dx, dy int) error          { return errors.New("injection failed") }
func (f flaky) Press(input.Button, bool) error { return errors.New("injection failed") }

func TestInjectionErrorsDoNotDisconnect(t *testing.T) {
	r := newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		c.Backend = flaky{c.Backend.(*input.Fake)}
	})
	cross(t, r)
	for i := 0; i < 20; i++ {
		r.srcB.Emit(input.Event{Kind: input.Motion, DX: 1})
		r.srcB.Emit(input.Event{Kind: input.ButtonEvent, Button: input.Left, Down: i%2 == 0})
	}
	time.Sleep(300 * time.Millisecond)
	if len(r.src.Peers()) != 1 || r.src.Owner() != "cli" {
		t.Fatalf("the session ended on an injection error: peers=%d owner=%q", len(r.src.Peers()), r.src.Owner())
	}
}

// slow injects like a compositor that answers once per frame.
type slow struct {
	*input.Fake
	calls *int
	mu    *sync.Mutex
}

func (s slow) Move(dx, dy int) error {
	time.Sleep(15 * time.Millisecond)
	s.mu.Lock()
	*s.calls++
	s.mu.Unlock()
	return s.Fake.Move(dx, dy)
}

func TestSlowBackendDoesNotLag(t *testing.T) {
	var calls int
	var mu sync.Mutex
	r := newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		c.Backend = slow{c.Backend.(*input.Fake), &calls, &mu}
	})
	cross(t, r)
	r.cliB.SetPosition(100, 100)
	start := time.Now()
	for i := 0; i < 200; i++ { // 2 seconds of mouse at 1000 Hz, sent in a burst
		r.srcB.Emit(input.Event{Kind: input.Motion, DX: 2, DY: 1})
		time.Sleep(time.Millisecond)
	}
	waitFor(t, "cursor at the end of the motion", func() bool { x, y, _ := r.cliB.Position(); return x == 500 && y == 300 })
	lag := time.Since(start) - 200*time.Millisecond
	mu.Lock()
	n := calls
	mu.Unlock()
	t.Logf("injected 200 motions with %d calls, %v behind", n, lag)
	if lag > 400*time.Millisecond {
		t.Fatalf("the cursor lags %v behind the mouse", lag)
	}
}

// denied fails to start until it is allowed (permissions fixed while running).
type denied struct {
	*input.Fake
	ok *bool
}

func (d denied) Start() error {
	if !*d.ok {
		return errors.New("open /dev/uinput: permission denied")
	}
	return d.Fake.Start()
}

func TestBackendStartIsRetried(t *testing.T) {
	ok := false
	c := NewClient(ClientOptions{SelfID: "c", Name: "c", Backend: denied{input.NewFake(), &ok}})
	if c.Prepare() == nil {
		t.Fatal("start should fail")
	}
	ok = true // the user fixes the permissions: no restart needed
	if err := c.Prepare(); err != nil {
		t.Fatalf("not retried: %v", err)
	}
}
