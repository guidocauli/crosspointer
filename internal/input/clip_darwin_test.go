//go:build darwin

package input

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	code := 0
	RunWithMainLoop(func() { code = m.Run() })
	os.Exit(code)
}

func pb(t *testing.T, name, stdin string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(out)
}

func TestDarwinClipboard(t *testing.T) {
	if _, err := exec.LookPath("pbpaste"); err != nil {
		t.Skip("no pbpaste")
	}
	d, _ := NewDarwin()
	defer d.Close()
	var seen atomic.Int32
	if err := d.WatchClipboard(func() { seen.Add(1) }); err != nil {
		t.Fatal(err)
	}
	pb(t, "pbcopy", "copiato qui ✓")
	for i := 0; i < 50 && seen.Load() == 0; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if seen.Load() == 0 {
		t.Fatal("the copy was not seen")
	}
	if got, err := d.ReadClipboard(); err != nil || got != "copiato qui ✓" {
		t.Fatalf("read %q, %v", got, err)
	}

	seen.Store(0)
	var fetched atomic.Int32
	if err := d.OfferClipboard(func() (string, error) { fetched.Add(1); return "remoto ✓", nil }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if fetched.Load() != 0 || seen.Load() != 0 {
		t.Fatalf("before paste: fetched %d, seen %d", fetched.Load(), seen.Load())
	}
	if got := pb(t, "pbpaste", ""); got != "remoto ✓" {
		t.Fatalf("pbpaste gave %q (fetched %d)", got, fetched.Load())
	}
	if got := pb(t, "pbpaste", ""); got != "remoto ✓" || fetched.Load() != 1 {
		t.Fatalf("second paste %q, fetched %d", got, fetched.Load())
	}
}
