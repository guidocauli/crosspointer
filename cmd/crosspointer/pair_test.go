//go:build !race

// Fyne's test driver runs fyne.Do on the calling goroutine instead of one UI
// thread, so the race detector flags these tests even though the real driver
// serialises the same calls: they run without -race (as in the CI).

package main

import (
	"context"
	"fyne.io/fyne/v2"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"

	mdapp "github.com/guidocauli/crosspointer/internal/app"
	"github.com/guidocauli/crosspointer/internal/secure"
)

func newTestUI(t *testing.T, role string) *ui {
	t.Helper()
	a := test.NewApp()
	root := t.TempDir()
	cx, _ := mdapp.LoadContexts(root)
	cfg, _ := mdapp.LoadConfig(root)
	cfg.Role, cfg.Name = role, "gui-"+role
	cfg.PairAddr = "127.0.0.1:24871"
	_ = cfg.Save()
	w := test.NewWindow(nil)
	u := &ui{cfg: cfg, win: w, app: a, seen: map[string]string{}, cx: cx, ctxName: "default", quitCh: make(chan struct{})}
	w.SetContent(u.build())
	u.confirmPair = func(code, fp string) bool { return true }
	return u
}

func waitText(t *testing.T, what string, f func() string, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	read := func() string { // on the UI thread, where the widgets change
		var v string
		fyne.DoAndWait(func() { v = f() })
		return v
	}
	for time.Now().Before(deadline) {
		if strings.Contains(read(), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: %q does not contain %q", what, read(), want)
}

// The source admits a client from the normal window (not only from the wizard).
func TestPairFromTheMainWindow(t *testing.T) {
	u := newTestUI(t, mdapp.RoleSource)
	if u.listenBtn.Hidden || u.addArea == nil {
		t.Fatal("the source must show «Accetta un nuovo client»")
	}
	test.Tap(u.listenBtn)
	waitText(t, "waiting", func() string { return u.pairStatus.want }, "In attesa di un client")
	waitText(t, "busy", func() string {
		if u.listenBtn.Disabled() && !u.pairStop.Hidden {
			return "busy"
		}
		return "free"
	}, "busy")

	// a client joins
	cdir := t.TempDir()
	cid, _ := secure.LoadOrCreate(cdir, "laptop")
	ctr, _ := secure.LoadTrust(cdir)
	var name string
	var err error
	for i := 0; i < 50; i++ { // the port opens a moment after the status text
		name, err = secure.PairDial(context.Background(), "127.0.0.1:24871", cid, ctr, "laptop", func(string, string) bool { return true })
		if err == nil || !strings.Contains(err.Error(), "refused") {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if err != nil || name != "gui-source" {
		t.Fatalf("client side: %q %v", name, err)
	}
	waitText(t, "paired", func() string { return u.pairStatus.want }, "Associato con laptop")
	tr, _ := secure.LoadTrust(u.cfg.Dir())
	if !tr.Has(cid.Fingerprint) {
		t.Fatal("the client is not among the trusted computers")
	}
	waitText(t, "buttons back", func() string {
		if u.listenBtn.Disabled() {
			return "busy"
		}
		return "free"
	}, "free")
}

func TestPairCanBeCancelled(t *testing.T) {
	u := newTestUI(t, mdapp.RoleSource)
	test.Tap(u.listenBtn)
	waitText(t, "waiting", func() string { return u.pairStatus.want }, "In attesa")
	test.Tap(u.pairStop)
	waitText(t, "cancelled", func() string { return u.pairStatus.want }, "annullata")
	// the port is free again: a new wait starts
	test.Tap(u.listenBtn)
	waitText(t, "waiting again", func() string { return u.pairStatus.want }, "In attesa")
	test.Tap(u.pairStop)
}

func TestClientProposesItsSource(t *testing.T) {
	u0 := newTestUI(t, mdapp.RoleClient)
	u0.cfg.SourceAddr = "192.168.1.20:24800"
	_ = u0.cfg.Save()
	u := &ui{cfg: u0.cfg, win: u0.win, app: u0.app, seen: map[string]string{}, cx: u0.cx, ctxName: "default", quitCh: make(chan struct{})}
	u.win.SetContent(u.build())
	if u.pairAddr.Text != "192.168.1.20" {
		t.Fatalf("pairing address: %q", u.pairAddr.Text)
	}
	if !u.listenBtn.Visible() == false && u.addArea.Objects[0] != u.pairHelpCli {
		t.Fatal("a client shows the join page")
	}
}
