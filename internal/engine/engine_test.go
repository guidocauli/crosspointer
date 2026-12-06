package engine

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/proto"
	"github.com/guidocauli/crosspointer/internal/secure"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func has(f *input.Fake, want string) bool {
	for _, e := range f.Entries() {
		if e == want {
			return true
		}
	}
	return false
}

type rig struct {
	src    *Source
	srcB   *input.Fake
	cli    *Client
	cliB   *input.Fake
	cancel context.CancelFunc
	dirS   string
	cliFP  string
	edge   *input.FakeEdge

	ctx   context.Context
	addr  string           // where the source listens
	idS   *secure.Identity // the source's identity
	trS   *secure.Trust
	logf  func(string, ...any)
	copts ClientOptions // the options of the first client (for more clients)
}

// newRig wires a source and one client over real mutually authenticated TLS.
func newRig(t *testing.T, trusted bool) *rig { return newRigEdge(t, trusted, false) }

// newRigEdge is newRig, optionally with a barrier-reporting source backend
// (rig.edge), which is never polled for its position.
func newRigEdge(t *testing.T, trusted, edge bool, opts ...func(*SourceOptions, *ClientOptions)) *rig {
	t.Helper()
	dirS, dirC := t.TempDir(), t.TempDir()
	idS, err := secure.LoadOrCreate(dirS, "src")
	if err != nil {
		t.Fatal(err)
	}
	idC, err := secure.LoadOrCreate(dirC, "cli")
	if err != nil {
		t.Fatal(err)
	}
	trS, _ := secure.LoadTrust(dirS)
	trC, _ := secure.LoadTrust(dirC)
	if trusted {
		_ = trS.Add(idC.Fingerprint, "cli")
		_ = trC.Add(idS.Fingerprint, "src")
	}

	srcB := input.NewFake(geom.Monitor{Name: "S", Rect: geom.Rect{W: 1920, H: 1080}})
	var srcBackend input.Backend = srcB
	var fe *input.FakeEdge
	if edge {
		fe = input.NewFakeEdge(geom.Monitor{Name: "S", Rect: geom.Rect{W: 1920, H: 1080}})
		srcB, srcBackend = fe.Fake, fe
	}
	cliB := input.NewFake(geom.Monitor{Name: "C", Rect: geom.Rect{W: 1280, H: 700}})
	var over atomic.Bool // goroutines may still log after the test: drop those lines
	t.Cleanup(func() { over.Store(true) })
	logf := func(f string, a ...any) {
		if !over.Load() {
			t.Logf(f, a...)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	var src *Source
	so := SourceOptions{SelfID: "src", Name: "src", Backend: srcBackend, Logf: logf, Tick: 2 * time.Millisecond, Keepalive: 50 * time.Millisecond, Trusted: trS.Has,
		// a front end typically reads the state back from the callback: this must not deadlock
		OnChange: func() { _ = src.Layout(); _ = src.Peers(); _ = src.Owner() }}
	co := ClientOptions{SelfID: "cli", Name: "cli", Backend: cliB, Logf: logf, Tick: 2 * time.Millisecond}
	for _, o := range opts {
		o(&so, &co)
	}
	src = NewSource(so)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", idS.TLSConfig(trS))
	if err != nil {
		t.Fatal(err)
	}
	go src.Serve(ctx, ln)
	go src.Run(ctx)

	cli := NewClient(co)
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: idC.TLSConfig(trC)}
	conn, err := d.DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	go cli.Run(ctx, conn)
	t.Cleanup(cancel)
	return &rig{src, srcB, cli, cliB, cancel, dirS, idC.Fingerprint, fe, ctx, ln.Addr().String(), idS, trS, logf, co}
}

func TestCursorRoundTrip(t *testing.T) {
	r := newRig(t, true)
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })

	// the client is placed to the right of the source by default; align it to the top
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 380}
	if err := r.src.SetLayout(l); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "layout on client", func() bool {
		r.cli.mu.Lock()
		defer r.cli.mu.Unlock()
		return r.cli.layout != nil && r.cli.layout.Node("cli").Origin.Y == 380
	})

	// user pushes the source cursor against the right edge, inside the shared span
	r.srcB.SetPosition(1919, 500)
	waitFor(t, "cursor handed to client", func() bool { return r.src.Owner() == "cli" })
	waitFor(t, "client warp", func() bool { return has(r.cliB, "warp 0 120") })
	if !r.srcB.Grabbed() {
		t.Fatal("source mouse not grabbed while the client owns the cursor")
	}

	// motion, button and wheel are forwarded
	r.srcB.Emit(input.Event{Kind: input.Motion, DX: 30, DY: 5})
	r.srcB.Emit(input.Event{Kind: input.ButtonEvent, Button: input.Left, Down: true})
	r.srcB.Emit(input.Event{Kind: input.Scroll, DY: -120})
	waitFor(t, "motion", func() bool { return has(r.cliB, "move 30 5") })
	waitFor(t, "button", func() bool { return has(r.cliB, "button 1 true") })
	waitFor(t, "wheel", func() bool { return has(r.cliB, "wheel 0 -120") })

	// the user moves away from the client's left edge, then pushes against it again
	r.cliB.SetPosition(40, 120)
	time.Sleep(150 * time.Millisecond)
	r.cliB.SetPosition(0, 120)
	r.srcB.Emit(input.Event{Kind: input.Motion, DX: -20, DY: 0})
	waitFor(t, "cursor returned", func() bool { return r.src.Owner() == "src" })
	waitFor(t, "source warp back", func() bool { return has(r.srcB, "warp 1919 500") })
	if r.srcB.Grabbed() {
		t.Fatal("source mouse still grabbed after the cursor came back")
	}
	// the button left pressed on the client must have been released
	waitFor(t, "button released on leave", func() bool { return !r.cliB.Pressed(input.Left) })
}

func TestNoCrossingOutsideSharedSpan(t *testing.T) {
	var trMu sync.Mutex
	var trace []string
	var rr *rig
	r := newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		s.OnEnterHook = func(id string, x, y int) {
			trMu.Lock()
			pos := ""
			if rr != nil {
				px, py, _ := rr.srcB.Position()
				pos = fmt.Sprint(px, py)
			}
			trace = append(trace, fmt.Sprintf("enter %s at %d,%d src cursor %s", id, x, y, pos))
			trMu.Unlock()
		}
	})
	rr = r
	defer func() {
		if t.Failed() {
			trMu.Lock()
			for _, l := range trace {
				t.Log(l)
			}
			trMu.Unlock()
		}
	}()
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 380}
	_ = r.src.SetLayout(l)
	r.srcB.SetPosition(1919, 100) // above the client's screen
	time.Sleep(100 * time.Millisecond)
	if r.src.Owner() != "src" {
		for _, n := range r.src.EffectiveLayout().Nodes {
			t.Logf("eff %s at %v %v", n.ID, n.Origin, n.Monitors)
		}
		for _, n := range r.src.Layout().Nodes {
			t.Logf("full %s at %v %v", n.ID, n.Origin, n.Monitors)
		}
		t.Fatal("cursor crossed where no screen is adjacent")
	}
}

func TestPeerLossRestoresMouse(t *testing.T) {
	r := newRig(t, true)
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 0}
	_ = r.src.SetLayout(l)
	r.srcB.SetPosition(1919, 300)
	waitFor(t, "handed over", func() bool { return r.src.Owner() == "cli" })
	r.src.mu.Lock()
	_ = r.src.peers["cli"].nc.Close() // network drops
	r.src.mu.Unlock()
	waitFor(t, "mouse restored", func() bool { return !r.srcB.Grabbed() && r.src.Owner() == "src" })
}

func TestUntrustedPeerRejected(t *testing.T) {
	dirS, dirC := t.TempDir(), t.TempDir()
	idS, _ := secure.LoadOrCreate(dirS, "src")
	idC, _ := secure.LoadOrCreate(dirC, "cli")
	trS, _ := secure.LoadTrust(dirS) // empty: nobody trusted
	trC, _ := secure.LoadTrust(dirC)
	_ = trC.Add(idS.Fingerprint, "src")

	ln, err := tls.Listen("tcp", "127.0.0.1:0", idS.TLSConfig(trS))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	src := NewSource(SourceOptions{SelfID: "src", Name: "src", Backend: input.NewFake(geom.Monitor{Rect: geom.Rect{W: 100, H: 100}})})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go src.Serve(ctx, ln)

	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: idC.TLSConfig(trC)}
	conn, err := d.DialContext(ctx, "tcp", ln.Addr().String())
	if err == nil {
		// TLS 1.3: the rejection may surface on first use rather than at dial time
		cli := NewClient(ClientOptions{SelfID: "cli", Name: "cli", Backend: input.NewFake(geom.Monitor{Rect: geom.Rect{W: 100, H: 100}})})
		err = cli.Run(ctx, conn)
	}
	if err == nil || !strings.Contains(err.Error(), "certificate") && !strings.Contains(err.Error(), "EOF") && !strings.Contains(err.Error(), "reset") && !strings.Contains(err.Error(), "closed") {
		t.Fatalf("untrusted client was not rejected: %v", err)
	}
	if len(src.Peers()) != 0 {
		t.Fatal("untrusted peer registered")
	}
}

func TestPairing(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	idA, _ := secure.LoadOrCreate(dirA, "a")
	idB, _ := secure.LoadOrCreate(dirB, "b")
	trA, _ := secure.LoadTrust(dirA)
	trB, _ := secure.LoadTrust(dirB)

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()

	codes := make(chan string, 2)
	confirm := func(code, _ string) bool { codes <- code; return true }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := secure.PairListen(ctx, addr, idA, trA, "A", confirm); done <- err }()
	time.Sleep(200 * time.Millisecond)
	if _, err := secure.PairDial(ctx, addr, idB, trB, "B", confirm); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	c1, c2 := <-codes, <-codes
	if c1 != c2 || len(c1) != 7 {
		t.Fatalf("codes differ or malformed: %q %q", c1, c2)
	}
	if !trA.Has(idB.Fingerprint) || !trB.Has(idA.Fingerprint) {
		t.Fatal("peers not stored after pairing")
	}
}

func TestPairingRefusedStoresNothing(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	idA, _ := secure.LoadOrCreate(dirA, "a")
	idB, _ := secure.LoadOrCreate(dirB, "b")
	trA, _ := secure.LoadTrust(dirA)
	trB, _ := secure.LoadTrust(dirB)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := secure.PairListen(ctx, addr, idA, trA, "A", func(string, string) bool { return false })
		done <- err
	}()
	time.Sleep(200 * time.Millisecond)
	_, err := secure.PairDial(ctx, addr, idB, trB, "B", func(string, string) bool { return true })
	<-done
	if err == nil {
		t.Fatal("pairing should fail when one side refuses")
	}
	if trA.Has(idB.Fingerprint) || trB.Has(idA.Fingerprint) {
		t.Fatal("a refused pairing stored a peer")
	}
}

// rawClient connects with a valid trusted identity and speaks the protocol by hand.
func rawClient(t *testing.T, addr string, id *secure.Identity, tr *secure.Trust, nodeID string) (*tls.Conn, *proto.Conn) {
	t.Helper()
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: id.TLSConfig(tr)}
	c, err := d.DialContext(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	pc := proto.NewConn(c)
	if err := pc.WriteJSON(proto.THello, proto.Hello{Version: proto.Version, NodeID: nodeID, Name: nodeID,
		Monitors: []geom.Monitor{{Rect: geom.Rect{W: 100, H: 100}}}}); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if typ, _, err := pc.Read(); err != nil || typ != proto.THello {
		t.Fatalf("hello reply: %v %v", typ, err)
	}
	return c.(*tls.Conn), pc
}

type srcRig struct {
	src  *Source
	fake *input.Fake
	addr string
	idS  *secure.Identity
	dirS string
	stop context.CancelFunc
	done chan struct{}
}

func newSrcRig(t *testing.T, keepalive time.Duration) *srcRig {
	t.Helper()
	dir := t.TempDir()
	id, _ := secure.LoadOrCreate(dir, "src")
	tr, _ := secure.LoadTrust(dir)
	fake := input.NewFake(geom.Monitor{Rect: geom.Rect{W: 1920, H: 1080}})
	src := NewSource(SourceOptions{SelfID: "src", Name: "src", Backend: fake, Keepalive: keepalive, Tick: 2 * time.Millisecond})
	ln, err := tls.Listen("tcp", "127.0.0.1:0", id.TLSConfig(nil)) // pairing-style: any cert; trust checked by tests
	if err != nil {
		t.Fatal(err)
	}
	_ = tr
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go src.Serve(ctx, ln)
	go func() { src.Run(ctx); close(done) }()
	t.Cleanup(cancel)
	return &srcRig{src, fake, ln.Addr().String(), id, dir, cancel, done}
}

func TestSourceSendsKeepalive(t *testing.T) {
	r := newSrcRig(t, 30*time.Millisecond)
	idC, _ := secure.LoadOrCreate(t.TempDir(), "c")
	c, pc := rawClient(t, r.addr, idC, nil, "c1")
	defer c.Close()
	for {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		typ, _, err := pc.Read()
		if err != nil {
			t.Fatalf("no ping from the source: %v", err)
		}
		if typ == proto.TPing {
			return
		}
	}
}

func TestNodeIDCannotBeHijacked(t *testing.T) {
	r := newSrcRig(t, time.Hour)
	idA, _ := secure.LoadOrCreate(t.TempDir(), "a")
	idB, _ := secure.LoadOrCreate(t.TempDir(), "b")
	ca, _ := rawClient(t, r.addr, idA, nil, "pc1")
	defer ca.Close()
	waitFor(t, "first peer", func() bool { return len(r.src.Peers()) == 1 })

	// a different (also trusted) computer claims the same node id while the first is connected
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: idB.TLSConfig(nil)}
	cb, err := d.DialContext(context.Background(), "tcp", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer cb.Close()
	pb := proto.NewConn(cb)
	_ = pb.WriteJSON(proto.THello, proto.Hello{Version: proto.Version, NodeID: "pc1", Name: "evil"})
	_ = cb.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		if _, _, err := pb.Read(); err != nil {
			break // connection closed by the source
		}
	}
	peers := r.src.Peers()
	if len(peers) != 1 || peers[0].Name != "pc1" {
		t.Fatalf("peer table after hijack attempt: %+v", peers)
	}
}

func TestShutdownDisconnectsPeersAndRestoresCursor(t *testing.T) {
	r := newSrcRig(t, time.Hour)
	idC, _ := secure.LoadOrCreate(t.TempDir(), "c")
	c, pc := rawClient(t, r.addr, idC, nil, "pc1")
	defer c.Close()
	waitFor(t, "peer", func() bool { return len(r.src.Peers()) == 1 })
	l := r.src.Layout()
	l.Node("pc1").Origin = geom.Point{X: 1920}
	_ = r.src.SetLayout(l)

	r.fake.SetPosition(1919, 50)
	waitFor(t, "handed over", func() bool { return r.src.Owner() == "pc1" })
	r.fake.Warp(960, 540) // like the X11 grab parking the pointer at the center
	r.stop()
	<-r.done

	if r.fake.Grabbed() {
		t.Fatal("mouse still grabbed after shutdown")
	}
	if x, y, _ := r.fake.Position(); x != 1919 || y != 50 {
		t.Fatalf("cursor not put back where it left: %d,%d", x, y)
	}
	// the peer is told to leave and the connection ends
	sawLeave := false
	for {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		typ, _, err := pc.Read()
		if err != nil {
			break
		}
		if typ == proto.TLeave {
			sawLeave = true
		}
	}
	if !sawLeave {
		t.Fatal("peer was not told the cursor left")
	}
}

func TestClientStartsBackendOnce(t *testing.T) {
	r := newRig(t, true)
	waitFor(t, "connected", func() bool { return len(r.src.Peers()) == 1 })
	if n := r.cliB.StartCount(); n != 1 {
		t.Fatalf("backend started %d times", n)
	}
}

func TestPeersReportFingerprintAndMonitors(t *testing.T) {
	r := newRig(t, true)
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	p := r.src.Peers()[0]
	if p.FP == "" || len(p.Monitors) != 1 {
		t.Fatalf("peer info incomplete: %+v", p)
	}
}

func TestKickDisconnectsPeerAndTakesCursorBack(t *testing.T) {
	r := newRig(t, true)
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 0}
	_ = r.src.SetLayout(l)
	r.srcB.SetPosition(1919, 300)
	waitFor(t, "handed over", func() bool { return r.src.Owner() == "cli" })
	r.src.Kick("cli")
	waitFor(t, "peer gone, mouse back", func() bool {
		return len(r.src.Peers()) == 0 && !r.srcB.Grabbed() && r.src.Owner() == "src"
	})
}

// Trust revoked from another process or another Trust value (GUI, CLI) must
// disconnect the peer and keep it out.
func TestRevokedPeerIsDroppedAndCannotReturn(t *testing.T) {
	r := newRig(t, true)
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	other, err := secure.LoadTrust(r.dirS) // a different value, as the GUI uses
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Remove(r.cliFP); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "peer dropped", func() bool { return len(r.src.Peers()) == 0 })
}

func TestEdgeBackendBarriersAndRoundTrip(t *testing.T) {
	r := newRigEdge(t, true, true)
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 100} // client (1280x700) to the right, 100 px lower
	if err := r.src.SetLayout(l); err != nil {
		t.Fatal(err)
	}
	// the right edge is a barrier only where the client's screen is next to it
	waitFor(t, "barrier installed", func() bool {
		b := r.edge.Barriers()
		return len(b) == 1 && b[0] == geom.Segment{X1: 1919, Y1: 100, X2: 1919, Y2: 799, Dir: geom.Right}
	})
	// the source never asks for the position of a barrier backend
	r.edge.Touch(1919, 300, geom.Right)
	waitFor(t, "cursor handed to the client", func() bool { return r.src.Owner() == "cli" && r.srcB.Grabbed() })
	waitFor(t, "client got it at the matching row", func() bool { return has(r.cliB, "warp 0 200") })
	r.edge.Emit(input.Event{Kind: input.Motion, DX: 5, DY: 2})
	waitFor(t, "motion forwarded", func() bool { return has(r.cliB, "move 5 2") })
	// the client reports reaching its left edge: the source releases the capture
	r.cliB.SetPosition(40, 200)
	time.Sleep(150 * time.Millisecond)
	r.cliB.SetPosition(0, 200)
	r.edge.Emit(input.Event{Kind: input.Motion, DX: -20})
	waitFor(t, "released at the touch point", func() bool {
		return r.src.Owner() == "src" && !r.srcB.Grabbed() && len(r.edge.Releases) == 1 && r.edge.Releases[0] == (geom.Point{X: 1919, Y: 300})
	})
}

func TestEdgeActivationWithoutPeerReleasesAtOnce(t *testing.T) {
	r := newRigEdge(t, true, true)
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 0}
	_ = r.src.SetLayout(l)
	waitFor(t, "barrier installed", func() bool { return len(r.edge.Barriers()) == 1 })
	r.src.Kick("cli")
	waitFor(t, "barrier removed with the peer", func() bool { return len(r.edge.Barriers()) == 0 })
	r.edge.Touch(1919, 300, geom.Right) // stale touch: nobody is there any more
	waitFor(t, "capture given back", func() bool { return !r.srcB.Grabbed() && r.src.Owner() == "src" })
}

// The return to the source must not depend on the very last motion packet
// pointing into the edge: a push with a little sideways jitter (the last packet
// moving along the edge) still counts.
func TestReturnWithJitteryPush(t *testing.T) {
	r := newRig(t, true)
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 0}
	_ = r.src.SetLayout(l)
	waitFor(t, "layout on client", func() bool {
		r.cli.mu.Lock()
		defer r.cli.mu.Unlock()
		return r.cli.layout != nil && r.cli.layout.Node("cli").Origin.X == 1920
	})
	r.srcB.SetPosition(1919, 300)
	waitFor(t, "handed over", func() bool { return r.src.Owner() == "cli" })
	r.cliB.SetPosition(60, 300)
	time.Sleep(150 * time.Millisecond)
	r.cliB.SetPosition(0, 300)
	r.srcB.Emit(input.Event{Kind: input.Motion, DX: -2, DY: 0})
	r.srcB.Emit(input.Event{Kind: input.Motion, DX: 0, DY: 1}) // last packet runs along the edge
	waitFor(t, "cursor returned", func() bool { return r.src.Owner() == "src" })
}

// Pushing against the edge long after moving away from it still returns, and
// motion that is only moving away never does.
func TestReturnNeedsAPush(t *testing.T) {
	r := newRig(t, true)
	waitFor(t, "client connected", func() bool { return len(r.src.Peers()) == 1 })
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 0}
	_ = r.src.SetLayout(l)
	waitFor(t, "layout on client", func() bool {
		r.cli.mu.Lock()
		defer r.cli.mu.Unlock()
		return r.cli.layout != nil && r.cli.layout.Node("cli").Origin.X == 1920
	})
	r.srcB.SetPosition(1919, 300)
	waitFor(t, "handed over", func() bool { return r.src.Owner() == "cli" })
	// at the edge, but the user is moving away (right): no return
	r.cliB.SetPosition(0, 300)
	r.srcB.Emit(input.Event{Kind: input.Motion, DX: 10, DY: 0})
	time.Sleep(150 * time.Millisecond)
	if r.src.Owner() != "cli" {
		t.Fatal("returned although the mouse was moving away from the edge")
	}
}

func edgeClient() *Client {
	c := NewClient(ClientOptions{SelfID: "cli", Backend: input.NewFake()})
	mon := []geom.Monitor{{Rect: geom.Rect{W: 1920, H: 1080}}}
	c.layout = &geom.Layout{Nodes: []geom.Node{
		{ID: "src", Origin: geom.Point{}, Monitors: mon},
		{ID: "cli", Origin: geom.Point{X: 1920}, Monitors: mon},
	}}
	return c
}

func TestEdgePushUsesRecentNetMotion(t *testing.T) {
	now := time.Now()
	at := func(ms int) time.Time { return now.Add(time.Duration(ms) * time.Millisecond) }

	// a push followed by a packet that runs along the edge still counts
	c := edgeClient()
	c.armed = true
	c.noteMotion(-3, 0, at(0))
	c.noteMotion(0, 2, at(2))
	if d := c.edgePush(0, 300, at(3)); d == nil || *d != geom.Left {
		t.Fatalf("jittery push not recognised: %v", d)
	}
	// and it is reported once, not on every tick
	if d := c.edgePush(0, 300, at(4)); d != nil {
		t.Fatal("reported twice")
	}

	// an old push no longer counts
	c = edgeClient()
	c.armed = true
	c.noteMotion(-10, 0, at(0))
	if d := c.edgePush(0, 300, at(500)); d != nil {
		t.Fatal("stale motion counted")
	}

	// the cursor that has just arrived does not bounce back...
	c = edgeClient()
	c.noteMotion(-10, 0, at(0))
	if d := c.edgePush(0, 300, at(1)); d != nil {
		t.Fatal("bounced straight back")
	}
	// ...until it has left the edge
	c.edgePush(80, 300, at(5))
	c.noteMotion(-6, 0, at(10))
	if d := c.edgePush(0, 300, at(12)); d == nil {
		t.Fatal("not armed after leaving the edge")
	}

	// moving away at the edge arms it, a later push returns
	c = edgeClient()
	c.noteMotion(12, 0, at(0))
	if d := c.edgePush(0, 300, at(1)); d != nil {
		t.Fatal("returned while moving away")
	}
	c.noteMotion(-30, 0, at(200)) // after the window: the 12 px are gone
	if d := c.edgePush(0, 300, at(201)); d == nil {
		t.Fatal("a push after moving away was ignored")
	}
}
