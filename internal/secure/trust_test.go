package secure

import (
	"crypto/tls"
	"strings"
	"testing"
)

func TestTrustFollowsChangesOnDisk(t *testing.T) {
	dir := t.TempDir()
	a, _ := LoadTrust(dir) // e.g. the running source
	b, _ := LoadTrust(dir) // e.g. the GUI or the CLI
	if err := b.Add("AAAA", "one"); err != nil {
		t.Fatal(err)
	}
	if !a.Has("AAAA") || a.Name("AAAA") != "one" {
		t.Fatal("a did not see the peer added through b")
	}
	if err := a.Add("BBBB", "two"); err != nil {
		t.Fatal(err)
	}
	if !b.Has("AAAA") || !b.Has("BBBB") {
		t.Fatal("b lost or missed entries")
	}
	if err := b.Remove("AAAA"); err != nil {
		t.Fatal(err)
	}
	if a.Has("AAAA") || !a.Has("BBBB") || len(a.List()) != 1 {
		t.Fatalf("revocation not seen: %v", a.List())
	}
}

func TestExplainUnpaired(t *testing.T) {
	a, err := LoadOrCreate(t.TempDir(), "a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreate(t.TempDir(), "b")
	if err != nil {
		t.Fatal(err)
	}
	empty, _ := LoadTrust(t.TempDir())
	ln, err := tls.Listen("tcp", "127.0.0.1:0", b.TLSConfig(empty))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			_ = c.(*tls.Conn).Handshake()
			c.Close()
		}
	}()
	// a does not trust b: the dial fails locally with "not trusted"
	_, err = tls.Dial("tcp", ln.Addr().String(), a.TLSConfig(empty))
	if err == nil {
		t.Fatal("unpaired dial succeeded")
	}
	if msg := Explain(err, "/x"); !strings.Contains(msg, "non ha associato") || !strings.Contains(msg, "/x/trust.json") {
		t.Fatalf("explain: %s", msg)
	}
}
