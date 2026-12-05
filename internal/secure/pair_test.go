package secure

import (
	"context"
	"net"
	"testing"
	"time"
)

// A reachability probe (plain TCP connect and close) or garbage on the pairing
// port must not end the wait for the real computer.
func TestPairListenSurvivesProbes(t *testing.T) {
	a, _ := LoadOrCreate(t.TempDir(), "source")
	b, _ := LoadOrCreate(t.TempDir(), "client")
	ta, _ := LoadTrust(t.TempDir())
	tb, _ := LoadTrust(t.TempDir())

	// find a free port for the listener
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	yes := func(code, fp string) bool { return true }
	type res struct {
		name string
		err  error
	}
	done := make(chan res, 1)
	go func() {
		n, err := PairListen(ctx, addr, a, ta, "source", yes)
		done <- res{n, err}
	}()
	var probe net.Conn
	for i := 0; i < 50; i++ { // wait for the listener
		if probe, err = net.Dial("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close() // plain connect and close
	g, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = g.Write([]byte("GET / HTTP/1.0\r\n\r\n")) // not TLS at all
	g.Close()
	select {
	case r := <-done:
		t.Fatalf("PairListen ended on a probe: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	name, err := PairDial(ctx, addr, b, tb, "client", yes)
	if err != nil || name != "source" {
		t.Fatalf("dial: %q %v", name, err)
	}
	r := <-done
	if r.err != nil || r.name != "client" {
		t.Fatalf("listen: %+v", r)
	}
	if !ta.Has(b.Fingerprint) || !tb.Has(a.Fingerprint) {
		t.Fatal("not trusted on both sides")
	}
}
