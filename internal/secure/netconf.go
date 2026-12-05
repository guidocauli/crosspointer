package secure

import (
	"context"
	"crypto/tls"
	"net"
	"time"
)

// keepAlive makes the operating system probe an idle connection every few
// seconds, so a link that died without a FIN (Wi-Fi roaming, a cable pulled, a
// sleeping computer) is noticed in about 20 s even when the application itself
// has nothing to send, and NAT/firewall entries do not expire in between.
var keepAlive = net.KeepAliveConfig{Enable: true, Idle: 8 * time.Second, Interval: 4 * time.Second, Count: 3}

// ListenTLS listens on addr with TCP keepalive on every accepted connection.
func ListenTLS(addr string, c *tls.Config) (net.Listener, error) {
	lc := net.ListenConfig{KeepAliveConfig: keepAlive}
	l, err := lc.Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, err
	}
	return tls.NewListener(l, c), nil
}

// TLSDialer returns a dialer with TCP keepalive.
func TLSDialer(timeout time.Duration, c *tls.Config) *tls.Dialer {
	return &tls.Dialer{NetDialer: &net.Dialer{Timeout: timeout, KeepAliveConfig: keepAlive}, Config: c}
}
