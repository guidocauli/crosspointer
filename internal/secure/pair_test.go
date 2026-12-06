package secure

import (
	"context"
	"crypto/tls"
	"net"
	"sync/atomic"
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

// pairRoles runs the pairing dialogue between two sides with the given roles.
func pairRoles(t *testing.T, roleA, roleB string) (errA, errB error, ta, tb *Trust, asked *int32) {
	a, _ := LoadOrCreate(t.TempDir(), "a")
	b, _ := LoadOrCreate(t.TempDir(), "b")
	ta, _ = LoadTrust(t.TempDir())
	tb, _ = LoadTrust(t.TempDir())
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	acc := make(chan net.Conn, 1)
	go func() { c, _ := l.Accept(); acc <- c }()
	cb, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ca := <-acc
	var n int32
	yes := func(code, fp string) bool { atomic.AddInt32(&n, 1); return true }
	done := make(chan error, 1)
	go func() {
		_, err := pairOver(tls.Server(ca, a.TLSConfig(nil)), a, ta, "A", roleA, yes)
		done <- err
	}()
	_, errB = pairOver(tls.Client(cb, b.TLSConfig(nil)), b, tb, "B", roleB, yes)
	errA = <-done
	return errA, errB, ta, tb, &n
}

func TestOnlyTheSourceAdmits(t *testing.T) {
	if ea, eb, ta, tb, _ := pairRoles(t, PairSource, PairClient); ea != nil || eb != nil || len(ta.List()) != 1 || len(tb.List()) != 1 {
		t.Fatalf("source+client must pair: %v %v", ea, eb)
	}
	for _, c := range [][2]string{{PairClient, PairClient}, {PairSource, PairSource}} {
		ea, eb, ta, tb, asked := pairRoles(t, c[0], c[1])
		if ea == nil || eb == nil {
			t.Fatalf("%v must be refused: %v %v", c, ea, eb)
		}
		if len(ta.List())+len(tb.List()) != 0 || atomic.LoadInt32(asked) != 0 {
			t.Fatalf("%v: nobody may be trusted nor asked for the code", c)
		}
		t.Logf("%v: %v / %v", c, ea, eb)
	}
}
