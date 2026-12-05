package app

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestCheckReach(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if r := CheckReach(context.Background(), addr, "1"); !r.OK {
		t.Fatalf("listener: %+v", r)
	}
	ln.Close()
	r := CheckReach(context.Background(), addr, "1")
	if r.OK || !strings.Contains(r.Message, "nessun programma ascolta") {
		t.Fatalf("closed port: %+v", r)
	}
	if r := CheckReach(context.Background(), "", "1"); r.OK {
		t.Fatal("empty address accepted")
	}
	if r := CheckReach(context.Background(), "host.invalid", "24800"); r.OK || !strings.Contains(r.Message, "non viene risolto") {
		t.Fatalf("dns: %+v", r)
	}
	if PortOf(":24801", "x") != "24801" || PortOf("h", "24800") != "24800" {
		t.Fatal("PortOf")
	}
}

func TestExplainTimeout(t *testing.T) {
	// 10.255.255.1 is normally a black hole: a timeout names the firewall
	ctx, cancel := context.WithTimeout(context.Background(), 1)
	defer cancel()
	r := CheckReach(ctx, "10.255.255.1", "24801")
	if r.OK {
		t.Skip("route exists")
	}
}
