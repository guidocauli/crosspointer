package secure

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Pairing (Guido Cauli <guido.cauli@gmail.com>): only the source admits new
// computers into the group. The side that waits (PairListen) is the source and
// accepts only clients; the side that connects (PairDial) is a client and
// accepts only a source. The roles are exchanged before the code is shown, so
// two clients, or two sources, never get as far as trusting each other.

// Roles in the pairing dialogue.
const (
	PairSource = "source"
	PairClient = "client"
)

type pairHello struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

type pairMsg struct {
	OK bool `json:"ok"`
}

// ConfirmFunc shows the code to the human and returns whether they accepted it.
type ConfirmFunc func(code, peerFingerprint string) bool

// PairListen waits for one incoming pairing attempt on addr: run it on the
// source, it admits one client.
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
		name, err := pairOver(c.(*tls.Conn), id, trust, selfName, PairSource, confirm)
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

// PairDial asks the source at addr to admit this client.
func PairDial(ctx context.Context, addr string, id *Identity, trust *Trust, selfName string, confirm ConfirmFunc) (string, error) {
	d := TLSDialer(10*time.Second, id.TLSConfig(nil))
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	return pairOver(c.(*tls.Conn), id, trust, selfName, PairClient, confirm)
}

func pairOver(c *tls.Conn, id *Identity, trust *Trust, selfName, selfRole string, confirm ConfirmFunc) (string, error) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := c.Handshake(); err != nil {
		return "", &handshakeError{err}
	}
	peerFP, err := PeerFingerprint(c)
	if err != nil {
		return "", err
	}
	enc, dec := json.NewEncoder(c), json.NewDecoder(c)
	if err := enc.Encode(pairHello{Name: selfName, Role: selfRole}); err != nil {
		return "", err
	}
	var hello pairHello
	if err := dec.Decode(&hello); err != nil {
		return "", fmt.Errorf("pairing interrupted (is the other computer up to date?): %w", err)
	}
	want := PairClient
	if selfRole == PairClient {
		want = PairSource
	}
	if hello.Role != want {
		switch {
		case hello.Role == "":
			return "", errors.New("the other computer runs an older CrossPointer: update it")
		case selfRole == PairSource:
			return "", fmt.Errorf("%q is a source too: only one source admits computers, set the other one as a client", hello.Name)
		default:
			return "", fmt.Errorf("%q is not the source: only the source admits new computers, connect to the source", hello.Name)
		}
	}
	_ = c.SetDeadline(time.Time{})

	code := PairingCode(id.Fingerprint, peerFP)
	ok := confirm(code, peerFP)

	_ = c.SetDeadline(time.Now().Add(5 * time.Minute))
	if err := enc.Encode(pairMsg{OK: ok}); err != nil {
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
	if err := trust.Add(peerFP, hello.Name); err != nil {
		return "", err
	}
	return hello.Name, nil
}
