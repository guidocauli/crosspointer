package engine

import (
	"crypto/tls"
	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/secure"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/proto"
)

// counting counts the reads of a fake clipboard (nothing must move before a paste).
type counting struct {
	*input.Fake
	reads *atomic.Int32
}

func (c counting) ReadClipboard() (string, error) {
	c.reads.Add(1)
	return c.Fake.ReadClipboard()
}

func clipRig(t *testing.T) (*rig, *atomic.Int32, *atomic.Int32) {
	var srcReads, cliReads atomic.Int32
	r := newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		s.ShareClipboard, c.ShareClipboard = true, true
		s.Backend = counting{s.Backend.(*input.Fake), &srcReads}
		c.Backend = counting{c.Backend.(*input.Fake), &cliReads}
	})
	return r, &srcReads, &cliReads
}

// back brings the cursor from the client to the source (pushing on its left edge).
func back(t *testing.T, r *rig) {
	t.Helper()
	r.cliB.SetPosition(150, 300)
	time.Sleep(150 * time.Millisecond)
	r.cliB.SetPosition(0, 300)
	waitFor(t, "cursor back on the source", func() bool {
		r.srcB.Emit(input.Event{Kind: input.Motion, DX: -20})
		time.Sleep(10 * time.Millisecond)
		return r.src.Owner() == "src"
	})
}

func TestClipboardSourceToClientOnPaste(t *testing.T) {
	r, srcReads, _ := clipRig(t)
	r.srcB.Copy("password da non spedire")
	cross(t, r)
	waitFor(t, "clipboard offered on the client", func() bool { return r.cliB.OfferCount() > 0 })
	time.Sleep(100 * time.Millisecond)
	if n := srcReads.Load(); n != 0 {
		t.Fatalf("the text moved before any paste (%d reads on the source)", n)
	}
	got, err := r.cliB.Paste()
	if err != nil || got != "password da non spedire" {
		t.Fatalf("paste on the client: %q %v", got, err)
	}
	if srcReads.Load() != 1 {
		t.Fatalf("one paste, %d reads", srcReads.Load())
	}
	// a newer copy on the source is what the next paste gets (same promise)
	r.srcB.Copy("nuovo")
	if got, _ := r.cliB.Paste(); got != "nuovo" {
		t.Fatalf("second paste: %q", got)
	}
}

func TestClipboardClientToSourceOnPaste(t *testing.T) {
	r, _, cliReads := clipRig(t)
	cross(t, r)
	r.cliB.Copy("dal portatile")
	time.Sleep(100 * time.Millisecond)
	back(t, r)
	waitFor(t, "clipboard offered on the source", func() bool { return r.srcB.OfferCount() > 0 })
	if cliReads.Load() != 0 {
		t.Fatal("the text moved before any paste")
	}
	got, err := r.srcB.Paste()
	if err != nil || got != "dal portatile" {
		t.Fatalf("paste on the source: %q %v", got, err)
	}
}

func TestClipboardOffWhenOneSideDoesNotShare(t *testing.T) {
	r := newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		s.ShareClipboard, c.ShareClipboard = true, false
	})
	r.srcB.Copy("segreto")
	cross(t, r)
	time.Sleep(200 * time.Millisecond)
	if r.cliB.OfferCount() != 0 {
		t.Fatal("a client that does not share the clipboard got an offer")
	}
}

func TestClipboardPasteWhenTheOtherSideIsGone(t *testing.T) {
	r, _, _ := clipRig(t)
	cross(t, r)
	r.cliB.Copy("testo")
	time.Sleep(100 * time.Millisecond)
	back(t, r)
	waitFor(t, "offered", func() bool { return r.srcB.OfferCount() > 0 })
	r.src.Kick("cli") // the client leaves
	waitFor(t, "client gone", func() bool { return len(r.src.Peers()) == 0 })
	start := time.Now()
	if _, err := r.srcB.Paste(); err == nil {
		t.Fatal("paste of a text on a computer that left must fail")
	}
	if time.Since(start) > clipTimeout+500*time.Millisecond {
		t.Fatalf("the paste waited %v", time.Since(start))
	}
}

// addClient connects one more client (id) with a fake backend, like the first.
func addClient(t *testing.T, r *rig, id string) (*Client, *input.Fake) {
	t.Helper()
	dir := t.TempDir()
	idC, err := secure.LoadOrCreate(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	trC, _ := secure.LoadTrust(dir)
	_ = r.trS.Add(idC.Fingerprint, id)
	_ = trC.Add(r.idS.Fingerprint, "src")
	b := input.NewFake(geom.Monitor{Name: id, Rect: geom.Rect{W: 1280, H: 700}})
	o := r.copts
	o.SelfID, o.Name, o.Backend = id, id, b
	c := NewClient(o)
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: idC.TLSConfig(trC)}
	conn, err := d.DialContext(r.ctx, "tcp", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	go c.Run(r.ctx, conn)
	return c, b
}

// A copy on one client is pasted on another: the source passes it along.
func TestClipboardBetweenTwoClients(t *testing.T) {
	r := newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		s.ShareClipboard, c.ShareClipboard = true, true
	})
	_, b2 := addClient(t, r, "cli2")
	waitFor(t, "two clients", func() bool { return len(r.src.Peers()) == 2 })
	// src | cli | cli2 in a row
	l := r.src.Layout()
	l.Node("cli").Origin = geom.Point{X: 1920, Y: 0}
	l.Node("cli2").Origin = geom.Point{X: 3200, Y: 0}
	if err := r.src.SetLayout(l); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	r.srcB.SetPosition(1919, 300)
	waitFor(t, "cursor on cli", func() bool { return r.src.Owner() == "cli" })
	r.cliB.Copy("da cli a cli2")
	time.Sleep(100 * time.Millisecond)
	// cli pushes on its right edge: the cursor goes to cli2
	r.cliB.SetPosition(600, 300) // away from the edge first: then the push counts
	time.Sleep(150 * time.Millisecond)
	r.cliB.SetPosition(1279, 300)
	waitFor(t, "cursor on cli2", func() bool {
		r.srcB.Emit(input.Event{Kind: input.Motion, DX: 20})
		time.Sleep(10 * time.Millisecond)
		return r.src.Owner() == "cli2"
	})
	waitFor(t, "offered on cli2", func() bool { return b2.OfferCount() > 0 })
	got, err := b2.Paste()
	if err != nil || got != "da cli a cli2" {
		t.Fatalf("paste on cli2: %q %v", got, err)
	}
}

// A large text full of characters that JSON escapes still fits.
func TestClipboardLargeText(t *testing.T) {
	r, _, _ := clipRig(t)
	big := strings.Repeat("<&>\"\\\x01è", (3<<20)/10)
	r.srcB.Copy(big)
	cross(t, r)
	waitFor(t, "clipboard offered on the client", func() bool { return r.cliB.OfferCount() > 0 })
	got, err := r.cliB.Paste()
	if err != nil || got != big {
		t.Fatalf("paste: %d bytes of %d, %v", len(got), len(big), err)
	}
	r.srcB.Copy(strings.Repeat("x", proto.MaxClip+1))
	if _, err := r.cliB.Paste(); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("an oversized text: %v", err)
	}
}

// A copy made where the cursor is not is promised at once where it is.
func TestClipboardNewCopyReachesTheCursorAtOnce(t *testing.T) {
	r, _, _ := clipRig(t)
	cross(t, r)
	n := r.cliB.OfferCount()
	r.srcB.Copy("copiato da un programma della sorgente")
	waitFor(t, "a new promise on the client", func() bool { return r.cliB.OfferCount() > n })
}

// A copy made while the client was away is announced when it comes back.
func TestClipboardCopyWhileDisconnected(t *testing.T) {
	r := newRigEdge(t, true, false, func(s *SourceOptions, c *ClientOptions) {
		s.ShareClipboard, c.ShareClipboard = true, true
	})
	dir := t.TempDir()
	idC, _ := secure.LoadOrCreate(dir, "cli2")
	trC, _ := secure.LoadTrust(dir)
	_ = r.trS.Add(idC.Fingerprint, "cli2")
	_ = trC.Add(r.idS.Fingerprint, "src")
	b := input.NewFake(geom.Monitor{Name: "cli2", Rect: geom.Rect{W: 1280, H: 700}})
	o := r.copts
	o.SelfID, o.Name, o.Backend = "cli2", "cli2", b
	c := NewClient(o)
	dial := func() {
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: idC.TLSConfig(trC)}
		conn, err := d.DialContext(r.ctx, "tcp", r.addr)
		if err != nil {
			t.Fatal(err)
		}
		go c.Run(r.ctx, conn)
	}
	dial()
	waitFor(t, "cli2 connected", func() bool { return len(r.src.Peers()) == 2 })
	r.src.Kick("cli2")
	waitFor(t, "cli2 gone", func() bool { return len(r.src.Peers()) == 1 })
	time.Sleep(100 * time.Millisecond)
	b.Copy("copiato mentre era scollegato")
	dial()
	waitFor(t, "cli2 back", func() bool { return len(r.src.Peers()) == 2 })
	// the source now promises the text of cli2
	waitFor(t, "announced", func() bool {
		r.src.mu.Lock()
		defer r.src.mu.Unlock()
		return r.src.clipLatest.origin == "cli2"
	})
}
