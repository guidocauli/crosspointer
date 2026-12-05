package engine

import (
	"errors"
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
