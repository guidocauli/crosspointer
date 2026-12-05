//go:build linux

package secure

import (
	"net"
	"syscall"
	"testing"
	"time"
)

func sockInt(t *testing.T, c net.Conn, level, opt int) int {
	t.Helper()
	sc, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var v int
	var gerr error
	if err := sc.Control(func(fd uintptr) { v, gerr = syscall.GetsockoptInt(int(fd), level, opt) }); err != nil || gerr != nil {
		t.Fatal(err, gerr)
	}
	return v
}

// Both ends of a CrossPointer connection must have the operating system probing
// the link, so a dead peer is noticed even when the program has nothing to send.
func TestKeepAliveOnBothEnds(t *testing.T) {
	id, _ := LoadOrCreate(t.TempDir(), "k")
	ln, err := ListenTLS("127.0.0.1:0", id.TLSConfig(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	acc := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		acc <- c
	}()
	cl, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	srv := <-acc
	defer srv.Close()
	// the accepted side is a tls.Conn: reach the TCP socket below it
	type netConner interface{ NetConn() net.Conn }
	raw := srv.(netConner).NetConn()
	if sockInt(t, raw, syscall.SOL_SOCKET, syscall.SO_KEEPALIVE) != 1 {
		t.Fatal("accepted connection without TCP keepalive")
	}
	if idle := sockInt(t, raw, syscall.IPPROTO_TCP, syscall.TCP_KEEPIDLE); idle != 8 {
		t.Fatalf("keepalive idle %d s, want 8", idle)
	}
	d := TLSDialer(time.Second, id.TLSConfig(nil))
	if d.NetDialer.KeepAliveConfig.Idle != 8*time.Second || !d.NetDialer.KeepAliveConfig.Enable {
		t.Fatalf("dialer keepalive: %+v", d.NetDialer.KeepAliveConfig)
	}
}
