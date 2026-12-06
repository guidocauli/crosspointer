package discover

import (
	"context"
	"net"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	p := c.LocalAddr().(*net.UDPAddr).Port
	c.Close()
	return p
}

func TestDiscoverFindsTheSource(t *testing.T) {
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Responder(ctx, port, nil, func() Announce {
		return Announce{Name: "desk", ID: "id-desk", FP: "AA:BB", Port: 24800, PairPort: 24801}
	}, nil)
	time.Sleep(100 * time.Millisecond)
	found, err := discover(ctx, []*net.UDPAddr{{IP: net.IPv4(127, 0, 0, 1), Port: port}}, 600*time.Millisecond)
	if err != nil || len(found) != 1 {
		t.Fatalf("%v %v", found, err)
	}
	f := found[0]
	if f.Name != "desk" || f.IP != "127.0.0.1" || f.Addr() != "127.0.0.1:24800" || f.PairAddr() != "127.0.0.1:24801" {
		t.Fatalf("%+v", f)
	}
}

func TestResponderIgnoresJunkAndForeignNetworks(t *testing.T) {
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Responder(ctx, port, nil, func() Announce { return Announce{Name: "x", ID: "i", FP: "f", Port: 1} }, nil)
	time.Sleep(100 * time.Millisecond)
	c, _ := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	defer c.Close()
	for _, q := range []string{"hello", magic + "short", magic + string(make([]byte, 200))} {
		_, _ = c.Write([]byte(q))
	}
	_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, err := c.Read(make([]byte, 100)); err == nil {
		t.Fatalf("answered junk with %d bytes", n)
	}
	if sameNetwork(net.ParseIP("203.0.113.9"), []*net.IPNet{{IP: net.IPv4(192, 168, 1, 0), Mask: net.CIDRMask(24, 32)}}) {
		t.Fatal("a foreign address passed")
	}
}

func TestResponderRateLimits(t *testing.T) {
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Responder(ctx, port, nil, func() Announce { return Announce{Name: "x", ID: "i", FP: "f", Port: 1} }, nil)
	time.Sleep(100 * time.Millisecond)
	c, _ := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	defer c.Close()
	q := []byte(magic + "0123456789abcdef0123456789abcdef")
	for i := 0; i < 50; i++ {
		_, _ = c.Write(q)
	}
	got := 0
	buf := make([]byte, 512)
	for {
		_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if _, err := c.Read(buf); err != nil {
			break
		}
		got++
	}
	if got == 0 || got > 5 {
		t.Fatalf("answers to a burst of 50 questions: %d (want 1..5)", got)
	}
}

func TestPickOnlyTrusted(t *testing.T) {
	fs := []Found{
		{Announce: Announce{ID: "evil", FP: "BAD", Port: 1}, IP: "192.168.1.66"},
		{Announce: Announce{ID: "src", FP: "GOOD", Port: 1}, IP: "127.0.0.1"},
		{Announce: Announce{ID: "src", FP: "GOOD", Port: 1}, IP: "192.168.1.10"},
	}
	trusted := func(fp string) bool { return fp == "GOOD" }
	f, ok := Pick(fs, trusted, "")
	if !ok || f.IP != "192.168.1.10" {
		t.Fatalf("%+v %v", f, ok)
	}
	if _, ok := Pick(fs, trusted, "another-source"); ok {
		t.Fatal("a client bound to another source must not take this one")
	}
	if _, ok := Pick(fs[:1], trusted, ""); ok {
		t.Fatal("an untrusted answer was picked")
	}
}

func TestServedNetsFollowTheListenAddress(t *testing.T) {
	lan := &net.IPNet{IP: net.IPv4(192, 168, 1, 5), Mask: net.CIDRMask(24, 32)}
	lo := &net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)}
	nets := []*net.IPNet{lan, lo}
	if got := servedNets(nets, net.IPv4(127, 0, 0, 1)); len(got) != 1 || got[0] != lo {
		t.Fatalf("listening on loopback answers only loopback: %v", got)
	}
	if got := servedNets(nets, net.IPv4zero); len(got) != 2 {
		t.Fatalf("listening everywhere answers every network: %v", got)
	}
}
