package engine

import (
	"encoding/binary"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/proto"
	"github.com/guidocauli/crosspointer/internal/secure"
)

// A 1000 Hz mouse must not become 1000 packets a second, and a key must still
// go out at once, after the motion that came before it.
func TestMotionIsPacedKeysAreNot(t *testing.T) {
	r := newSrcRig(t, time.Hour)
	id, _ := secure.LoadOrCreate(t.TempDir(), "c1")
	c, pc := rawClient(t, r.addr, id, nil, "c1")
	defer c.Close()
	waitFor(t, "c1 connected", func() bool { return len(r.src.Peers()) == 1 })
	r.fake.SetPosition(1919, 50)
	waitFor(t, "cursor on c1", func() bool { return r.src.Owner() == "c1" })

	var mu sync.Mutex
	var motions, sumX int
	var order []string
	go func() {
		for {
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			typ, b, err := pc.Read()
			if err != nil {
				return
			}
			mu.Lock()
			switch typ {
			case proto.TMotion:
				v, _ := proto.ParseInts(b, 2)
				motions++
				sumX += v[0]
				order = append(order, "m")
			case proto.TButton:
				order = append(order, "B")
			}
			mu.Unlock()
		}
	}()
	start := time.Now()
	for i := 0; i < 500; i++ { // half a second at 1000 Hz
		r.fake.Emit(input.Event{Kind: input.Motion, DX: 1})
		time.Sleep(time.Millisecond)
	}
	r.fake.Emit(input.Event{Kind: input.Motion, DX: 7})
	r.fake.Emit(input.Event{Kind: input.ButtonEvent, Button: input.Left, Down: true})
	elapsed := time.Since(start)
	waitFor(t, "every motion delivered", func() bool { mu.Lock(); defer mu.Unlock(); return sumX == 507 })
	mu.Lock()
	defer mu.Unlock()
	limit := int(elapsed/motionEvery) + 5
	t.Logf("500 motions in %v -> %d frames (limit %d)", elapsed.Round(time.Millisecond), motions, limit)
	if motions > limit {
		t.Fatalf("motion not paced: %d frames", motions)
	}
	o := strings.Join(order, "")
	if !strings.HasSuffix(o, "mB") {
		t.Fatalf("the button must follow the motion before it: ...%s", o[max(0, len(o)-10):])
	}
}

func TestRoundTripMeasured(t *testing.T) {
	var mu sync.Mutex
	var log []string
	r := newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		s.Debug = true
		s.Keepalive = 50 * time.Millisecond
		s.Logf = func(f string, a ...any) {
			mu.Lock()
			log = append(log, f)
			mu.Unlock()
		}
	})
	_ = r
	waitFor(t, "round trip logged", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, l := range log {
			if strings.HasPrefix(l, "round trip to") {
				return true
			}
		}
		return false
	})
	_ = binary.BigEndian
}
