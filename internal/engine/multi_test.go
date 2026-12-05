package engine

import (
	"context"
	"crypto/tls"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/proto"
	"github.com/guidocauli/crosspointer/internal/secure"
)

func TestManyClientsCloseUpWhenOneLeaves(t *testing.T) {
	r := newSrcRig(t, time.Hour)
	var conns []*tls.Conn
	for _, n := range []string{"c1", "c2", "c3"} {
		id, _ := secure.LoadOrCreate(t.TempDir(), n)
		c, _ := rawClient(t, r.addr, id, nil, n)
		defer c.Close()
		conns = append(conns, c)
		want := len(conns)
		waitFor(t, n+" connected", func() bool { return len(r.src.Peers()) == want })
	}
	e := r.src.EffectiveLayout()
	if e.Node("c1").Origin.X != 1920 || e.Node("c2").Origin.X != 2020 || e.Node("c3").Origin.X != 2120 {
		t.Fatalf("three clients in a row: %+v", e.Nodes)
	}

	conns[0].Close() // c1 goes away
	waitFor(t, "c1 gone", func() bool { return len(r.src.Peers()) == 2 })
	waitFor(t, "screens closed up", func() bool {
		e := r.src.EffectiveLayout()
		return e.Node("c1") == nil && e.Node("c2").Origin.X == 1920 && e.Node("c3").Origin.X == 2020
	})
	// the cursor can travel from the source straight to c2 now
	if cr, ok := r.src.EffectiveLayout().Neighbor("src", 1919, 50, geom.Right); !ok || cr.NodeID != "c2" {
		t.Fatalf("source edge leads to %v %v", cr, ok)
	}
	// the user's arrangement is kept: c1 would come back to its seat
	if r.src.Layout().Node("c1") == nil || r.src.Layout().Node("c2").Origin.X != 2020 {
		t.Fatalf("the saved layout must keep every computer where it was: %+v", r.src.Layout().Nodes)
	}
	id, _ := secure.LoadOrCreate(t.TempDir(), "c1")
	c, _ := rawClient(t, r.addr, id, nil, "c1")
	defer c.Close()
	waitFor(t, "c1 back in its seat", func() bool {
		e := r.src.EffectiveLayout()
		return e.Node("c1") != nil && e.Node("c1").Origin.X == 1920 && e.Node("c2").Origin.X == 2020
	})
}

func TestTwoSourcesRefused(t *testing.T) {
	r := newSrcRig(t, time.Hour)
	id, _ := secure.LoadOrCreate(t.TempDir(), "other")
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: id.TLSConfig(nil)}
	c, err := d.DialContext(context.Background(), "tcp", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pc := proto.NewConn(c)
	_ = pc.WriteJSON(proto.THello, proto.Hello{Version: proto.Version, NodeID: "src2", Name: "src2", Role: proto.RoleSource})
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		if typ, _, err := pc.Read(); err != nil || typ == proto.THello {
			if typ == proto.THello {
				t.Fatal("the source answered another source")
			}
			break
		}
	}
	if n := len(r.src.Peers()); n != 0 {
		t.Fatalf("a source was accepted as a peer: %d", n)
	}
}

func TestClientBoundToOneSource(t *testing.T) {
	var connected atomic.Bool
	r := newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		c.SourceID = "someone-else"
		c.OnState = func(conn, active bool) {
			if conn {
				connected.Store(true)
			}
		}
	})
	time.Sleep(300 * time.Millisecond)
	if connected.Load() {
		t.Fatal("the client accepted a source it is not bound to")
	}
	_ = r
}

func TestClientLearnsItsSource(t *testing.T) {
	var got atomic.Value
	newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		c.OnSource = func(id string) { got.Store(id) }
	})
	waitFor(t, "source learned", func() bool { return got.Load() == "src" })
}
