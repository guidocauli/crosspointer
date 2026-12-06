//go:build linux

package input

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Two clipboard connections on one X server: one offers like CrossPointer
// does, the other reads like a pasting application.
func TestX11ClipboardLazyOffer(t *testing.T) {
	startXvfb(t)
	a, err := NewX11()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := NewX11()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	var aSeen, bSeen atomic.Int32
	if err := a.WatchClipboard(func() { aSeen.Add(1) }); err != nil {
		t.Fatal(err)
	}
	if err := b.WatchClipboard(func() { bSeen.Add(1) }); err != nil {
		t.Fatal(err)
	}

	for _, size := range []int{12, 1 << 20} { // small, then large (INCR both ways)
		want := strings.Repeat("città €✓ ", size/12+1)[:0]
		want = strings.Repeat("x", size-len("città €"))
		want = "città €" + want
		var fetched atomic.Int32
		if err := a.OfferClipboard(func() (string, error) { fetched.Add(1); return want, nil }); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return bSeen.Load() > 0 }, "b did not see the new owner")
		if fetched.Load() != 0 {
			t.Fatal("the text was fetched before anyone pasted")
		}
		for i := 0; i < 2; i++ {
			got, err := b.ReadClipboard()
			if err != nil {
				t.Fatalf("size %d: %v", size, err)
			}
			if got != want {
				t.Fatalf("size %d: got %d bytes, want %d", size, len(got), len(want))
			}
		}
		if n := fetched.Load(); n != 1 {
			t.Fatalf("fetched %d times, want 1", n)
		}
		if _, err := a.ReadClipboard(); err == nil {
			t.Fatal("the owner of a remote text read it as local")
		}
		bSeen.Store(0)
	}
	time.Sleep(100 * time.Millisecond)
	if n := aSeen.Load(); n != 0 {
		t.Fatalf("own offers reported as local copies: %d", n)
	}

	// b now offers: a sees a local copy and reads it.
	if err := b.OfferClipboard(func() (string, error) { return "dal client", nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return aSeen.Load() > 0 }, "a did not see the copy")
	if got, err := a.ReadClipboard(); err != nil || got != "dal client" {
		t.Fatalf("a read %q, %v", got, err)
	}

	// A failing fetch gives the pasting application nothing, quickly.
	if err := a.OfferClipboard(func() (string, error) { return "", errFake }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return bSeen.Load() > 0 }, "b did not see the new owner")
	if _, err := b.ReadClipboard(); err == nil {
		t.Fatal("read succeeded although the fetch failed")
	}
}

var errFake = errorString("unreachable")

type errorString string

func (e errorString) Error() string { return string(e) }

func waitFor(t *testing.T, ok func() bool, msg string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(msg)
}
