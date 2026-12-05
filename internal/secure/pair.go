package secure

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type pairMsg struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

// ConfirmFunc shows the code to the human and returns whether they accepted it.
type ConfirmFunc func(code, peerFingerprint string) bool

// PairListen waits for one incoming pairing attempt on addr.
func PairListen(ctx context.Context, addr string, id *Identity, trust *Trust, selfName string, confirm ConfirmFunc) (string, error) {
	ln, err := ListenTLS(addr, id.TLSConfig(nil))
	if err != nil {
		return "", err
	}
	defer ln.Close()
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			return "", err
		}
		name, err := pairOver(c.(*tls.Conn), id, trust, selfName, confirm)
		var hs *handshakeError
		if errors.As(err, &hs) && ctx.Err() == nil {
			// a reachability probe, a port scan or a broken client: it must not
			// end the wait for the real computer
			continue
		}
		return name, err
	}
}

// handshakeError is a connection that never got to the pairing dialogue.
type handshakeError struct{ err error }

func (e *handshakeError) Error() string { return e.err.Error() }
func (e *handshakeError) Unwrap() error { return e.err }

// PairDial starts a pairing attempt towards addr.
func PairDial(ctx context.Context, addr string, id *Identity, trust *Trust, selfName string, confirm ConfirmFunc) (string, error) {
	d := TLSDialer(10*time.Second, id.TLSConfig(nil))
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	return pairOver(c.(*tls.Conn), id, trust, selfName, confirm)
}

func pairOver(c *tls.Conn, id *Identity, trust *Trust, selfName string, confirm ConfirmFunc) (string, error) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := c.Handshake(); err != nil {
		return "", &handshakeError{err}
	}
	_ = c.SetDeadline(time.Time{})
	peerFP, err := PeerFingerprint(c)
	if err != nil {
		return "", err
	}
	code := PairingCode(id.Fingerprint, peerFP)
	ok := confirm(code, peerFP)

	_ = c.SetDeadline(time.Now().Add(5 * time.Minute))
	enc, dec := json.NewEncoder(c), json.NewDecoder(c)
	if err := enc.Encode(pairMsg{Name: selfName, OK: ok}); err != nil {
		return "", err
	}
	var theirs pairMsg
	if err := dec.Decode(&theirs); err != nil {
		return "", fmt.Errorf("pairing interrupted: %w", err)
	}
	if !ok {
		return "", errors.New("pairing refused locally")
	}
	if !theirs.OK {
		return "", errors.New("pairing refused by the other side")
	}
	if err := trust.Add(peerFP, theirs.Name); err != nil {
		return "", err
	}
	return theirs.Name, nil
}
