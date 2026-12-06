//go:build windows

package input

import (
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"
)

// paste reads the clipboard the way a program does, without owning a window.
func paste() (string, bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, _ := pOpenClipboard.Call(0); r == 0 {
		return "", false
	}
	defer pCloseClipboard.Call()
	h, _, _ := pGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", false
	}
	p, _, _ := pGlobalLock.Call(h)
	defer pGlobalUnlock.Call(h)
	size, _, _ := pGlobalSize.Call(h)
	u := unsafe.Slice((*uint16)(unsafe.Pointer(p)), size/2)
	for i, c := range u {
		if c == 0 {
			u = u[:i]
			break
		}
	}
	return string(utf16.Decode(u)), true
}

// appCopy puts a text on the clipboard the way a program does.
func appCopy(text string) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pOpenClipboard.Call(0)
	pEmptyClipboard.Call()
	pSetClipboardData.Call(cfUnicodeText, winGlobalText(text))
	pCloseClipboard.Call()
}

func waitUntil(t *testing.T, ok func() bool, msg string) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestWindowsClipboard(t *testing.T) {
	w, err := NewWindows()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	var seen atomic.Int32
	if err := w.WatchClipboard(func() { seen.Add(1) }); err != nil {
		t.Fatal(err)
	}

	// A program copies: the change is seen and read.
	appCopy("copiato qui ✓")
	waitUntil(t, func() bool { return seen.Load() > 0 }, "the copy was not seen")
	if got, err := w.ReadClipboard(); err != nil || got != "copiato qui ✓" {
		t.Fatalf("read %q, %v", got, err)
	}

	// A remote text is fetched only at paste, once.
	seen.Store(0)
	want := "remoto " + strings.Repeat("è", 300000)
	var fetched atomic.Int32
	if err := w.OfferClipboard(func() (string, error) { fetched.Add(1); return want, nil }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if fetched.Load() != 0 {
		t.Fatal("fetched before paste")
	}
	if seen.Load() != 0 {
		t.Fatal("our own offer was seen as a local copy")
	}
	if _, err := w.ReadClipboard(); err == nil {
		t.Fatal("a remote text was read as local")
	}
	for i := 0; i < 2; i++ {
		got, ok := paste()
		if !ok || got != want {
			t.Fatalf("paste %d: %d bytes, ok=%v", i, len(got), ok)
		}
	}
	if n := fetched.Load(); n != 1 {
		t.Fatalf("fetched %d times", n)
	}

	// An unreachable origin: the paste gets nothing.
	if err := w.OfferClipboard(func() (string, error) { return "", errors.New("gone") }); err != nil {
		t.Fatal(err)
	}
	if got, ok := paste(); ok && got != "" {
		t.Fatalf("pasted %q from a failed fetch", got)
	}
}
