// Package discover finds the CrossPointer sources on the local network
// (Guido Cauli <guido.cauli@gmail.com>).
//
// A client broadcasts a small UDP question; every running source on the same
// network answers, to that client only, with its name, node id, certificate
// fingerprint and ports. Discovery grants no trust: a client already paired
// takes only a source whose fingerprint it trusts, and the TLS connection
// checks that fingerprint again; a new source still needs the pairing with
// the 6-digit code. So a forged answer can at worst propose an address.
//
// The source answers only to computers of its own subnets, at most a few times
// a second each, with an answer no bigger than needed (no reflection or
// amplification towards third parties).
package discover

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultPort is the UDP port of the discovery.
const DefaultPort = 24802

const (
	magic    = "CROSSPOINTER-DISCOVER 1 "
	maxQuery = 128
)

// Announce is what a source tells about itself.
type Announce struct {
	Name     string `json:"name"`
	ID       string `json:"id"`
	FP       string `json:"fp"`
	Port     int    `json:"port"`      // connection
	PairPort int    `json:"pair_port"` // pairing
	Version  string `json:"version,omitempty"`
}

// Found is a source that answered.
type Found struct {
	Announce
	IP string // where the answer came from
}

// Addr returns IP:port of the connection.
func (f Found) Addr() string { return net.JoinHostPort(f.IP, strconv.Itoa(f.Port)) }

// PairAddr returns IP:port of the pairing.
func (f Found) PairAddr() string { return net.JoinHostPort(f.IP, strconv.Itoa(f.PairPort)) }

// localNets returns the networks of the up interfaces (loopback included, so
// that two copies on one machine find each other).
func localNets() []*net.IPNet {
	var out []*net.IPNet
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				out = append(out, n)
			}
		}
	}
	return out
}

// sameNetwork reports whether ip belongs to one of nets.
func sameNetwork(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// Responder answers the questions of the clients while ctx lives. info is read
// at every answer (the name or the ports may change). bind is the address the
// source listens on: if it is a specific one, only the computers of its network
// get an answer (the others could not connect anyway); nil or 0.0.0.0 means all.
func Responder(ctx context.Context, port int, bind net.IP, info func() Announce, logf func(string, ...any)) error {
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
	if err != nil {
		return err
	}
	go func() { <-ctx.Done(); _ = pc.Close() }()
	var (
		nets    = localNets()
		netsAt  = time.Now()
		recent  = map[string][]time.Time{}
		buf     = make([]byte, 512)
		lastLog time.Time
	)
	for {
		n, from, err := pc.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		q := string(buf[:n])
		if n > maxQuery || !strings.HasPrefix(q, magic) {
			continue
		}
		nonce := strings.TrimSpace(strings.TrimPrefix(q, magic))
		if len(nonce) != 32 {
			continue
		}
		if time.Since(netsAt) > 10*time.Second { // addresses change (DHCP, Wi-Fi)
			nets, netsAt = localNets(), time.Now()
		}
		if !sameNetwork(from.IP, servedNets(nets, bind)) {
			if logf != nil && time.Since(lastLog) > time.Minute {
				lastLog = time.Now()
				logf("discovery: question from %s ignored (not on a network of this computer)", from.IP)
			}
			continue
		}
		// at most 5 answers a second to one address
		k := from.IP.String()
		now := time.Now()
		var keep []time.Time
		for _, t := range recent[k] {
			if now.Sub(t) < time.Second {
				keep = append(keep, t)
			}
		}
		if len(keep) >= 5 {
			recent[k] = keep
			continue
		}
		recent[k] = append(keep, now)
		if len(recent) > 1024 {
			recent = map[string][]time.Time{}
		}
		b, _ := json.Marshal(struct {
			Nonce string `json:"nonce"`
			Announce
		}{nonce, info()})
		_, _ = pc.WriteToUDP(b, from)
	}
}

// targets returns where to send the question: the broadcast address of every
// IPv4 network, the limited broadcast, and the loopback.
func targets(port int) []*net.UDPAddr {
	seen := map[string]bool{}
	var out []*net.UDPAddr
	add := func(ip net.IP) {
		if !seen[ip.String()] {
			seen[ip.String()] = true
			out = append(out, &net.UDPAddr{IP: ip, Port: port})
		}
	}
	for _, n := range localNets() {
		ip := n.IP.To4()
		if ip.IsLoopback() {
			continue
		}
		b := make(net.IP, 4)
		for i := range b {
			b[i] = ip[i] | ^n.Mask[len(n.Mask)-4+i]
		}
		add(b)
	}
	add(net.IPv4bcast)
	add(net.IPv4(127, 0, 0, 1))
	return out
}

// Discover asks the network and collects the answers for wait. The list is
// sorted by name; a source answering on several networks appears once per IP.
func Discover(ctx context.Context, port int, wait time.Duration) ([]Found, error) {
	return discover(ctx, targets(port), wait)
}

func discover(ctx context.Context, to []*net.UDPAddr, wait time.Duration) ([]Found, error) {
	pc, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, err
	}
	defer pc.Close()
	nb := make([]byte, 16)
	if _, err := rand.Read(nb); err != nil {
		return nil, err
	}
	nonce := hex.EncodeToString(nb)
	q := []byte(magic + nonce)
	var sent bool
	send := func() {
		for _, a := range to {
			if _, err := pc.WriteToUDP(q, a); err == nil {
				sent = true
			}
		}
	}
	send()
	if !sent {
		return nil, errors.New("discovery: no network to ask")
	}
	var (
		mu    sync.Mutex
		found = map[string]Found{}
	)
	deadline := time.Now().Add(wait)
	resend := time.Now().Add(wait / 3) // UDP may be lost: ask once more
	buf := make([]byte, 2048)
	for {
		if ctx.Err() != nil {
			break
		}
		now := time.Now()
		if now.After(deadline) {
			break
		}
		if now.After(resend) {
			send()
			resend = deadline
		}
		next := deadline
		if resend.Before(next) {
			next = resend.Add(time.Millisecond)
		}
		_ = pc.SetReadDeadline(next)
		n, from, err := pc.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		var a struct {
			Nonce string `json:"nonce"`
			Announce
		}
		if json.Unmarshal(buf[:n], &a) != nil || a.Nonce != nonce || a.ID == "" || a.FP == "" || a.Port <= 0 || a.Port > 65535 {
			continue
		}
		ip := from.IP.String()
		mu.Lock()
		found[a.ID+"@"+ip] = Found{Announce: a.Announce, IP: ip}
		mu.Unlock()
	}
	var out []Found
	for _, f := range found {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].IP < out[j].IP
	})
	return out, nil
}

// Pick chooses, among the answers, the source a paired client may use: one
// whose fingerprint it trusts (and, when it is bound to one source, that one).
// Loopback answers lose against real networks. ok is false if none fits.
func Pick(found []Found, trusted func(fp string) bool, sourceID string) (Found, bool) {
	var best Found
	ok := false
	for _, f := range found {
		if !trusted(f.FP) || (sourceID != "" && f.ID != sourceID) {
			continue
		}
		if !ok || (net.ParseIP(best.IP).IsLoopback() && !net.ParseIP(f.IP).IsLoopback()) {
			best, ok = f, true
		}
	}
	return best, ok
}

// servedNets narrows nets to the network of bind, when the source listens on
// one address only.
func servedNets(nets []*net.IPNet, bind net.IP) []*net.IPNet {
	if bind == nil || bind.IsUnspecified() {
		return nets
	}
	var out []*net.IPNet
	for _, n := range nets {
		if n.Contains(bind) {
			out = append(out, n)
		}
	}
	return out
}
