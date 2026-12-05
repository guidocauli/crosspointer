// Package secure implements the identity, trust store and mutually
// authenticated TLS of CrossPointer (Guido Cauli <guido.cauli@gmail.com>).
//
// Every node owns a self-signed certificate. Peers are authenticated by pinning
// the SHA-256 fingerprint of that certificate. A new peer is admitted through a
// pairing step in which both humans compare a short code derived from the two
// fingerprints (a man in the middle would produce different codes on each side).
package secure

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Identity is the local certificate and its fingerprint.
type Identity struct {
	Cert        tls.Certificate
	Fingerprint string
}

// FingerprintOf returns the colon-less lowercase hex SHA-256 of a DER certificate.
func FingerprintOf(der []byte) string {
	s := sha256.Sum256(der)
	return hex.EncodeToString(s[:])
}

// Short renders a fingerprint in grouped form for display.
func Short(fp string) string {
	if len(fp) < 16 {
		return fp
	}
	return strings.ToUpper(fp[:4] + "-" + fp[4:8] + "-" + fp[8:12] + "-" + fp[12:16])
}

// LoadOrCreate loads cert.pem/key.pem from dir, creating them on first use.
func LoadOrCreate(dir, name string) (*Identity, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if _, err := os.Stat(certPath); errors.Is(err, os.ErrNotExist) {
		if err := generate(certPath, keyPath, name); err != nil {
			return nil, err
		}
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, err
	}
	return &Identity{Cert: pair, Fingerprint: FingerprintOf(pair.Certificate[0])}, nil
}

func generate(certPath, keyPath, name string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "crosspointer-" + name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(20, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return err
	}
	return os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
}

// TrustedPeer is an approved peer.
type TrustedPeer struct {
	Name  string    `json:"name"`
	Added time.Time `json:"added"`
}

// Trust is the persistent set of approved fingerprints.
type Trust struct {
	path  string
	mu    sync.RWMutex
	stamp fileStamp              // of trust.json as last read or written
	Peers map[string]TrustedPeer `json:"peers"` // fingerprint -> peer
}

// fileStamp identifies a version of the trust file, so that changes made by
// another process or another Trust value (the GUI, the CLI) are picked up.
type fileStamp struct {
	mod  time.Time
	size int64
}

func stampOf(path string) fileStamp {
	if st, err := os.Stat(path); err == nil {
		return fileStamp{st.ModTime(), st.Size()}
	}
	return fileStamp{}
}

// reload re-reads trust.json when it changed on disk since this value last saw it.
func (t *Trust) reload() {
	cur := stampOf(t.path)
	t.mu.RLock()
	same := cur == t.stamp
	t.mu.RUnlock()
	if same {
		return
	}
	fresh := struct {
		Peers map[string]TrustedPeer `json:"peers"`
	}{}
	if b, err := os.ReadFile(t.path); err == nil {
		if json.Unmarshal(b, &fresh) != nil {
			return // half-written or damaged: keep what we have
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return
	}
	if fresh.Peers == nil {
		fresh.Peers = map[string]TrustedPeer{}
	}
	t.mu.Lock()
	t.Peers, t.stamp = fresh.Peers, cur
	t.mu.Unlock()
}

// LoadTrust reads trust.json from dir (missing file = empty store).
func LoadTrust(dir string) (*Trust, error) {
	t := &Trust{path: filepath.Join(dir, "trust.json"), Peers: map[string]TrustedPeer{}}
	b, err := os.ReadFile(t.path)
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, t); err != nil {
		return nil, err
	}
	if t.Peers == nil {
		t.Peers = map[string]TrustedPeer{}
	}
	t.stamp = stampOf(t.path)
	return t, nil
}

// Has reports whether fp is trusted.
func (t *Trust) Has(fp string) bool {
	t.reload()
	t.mu.RLock()
	defer t.mu.RUnlock()
	_, ok := t.Peers[fp]
	return ok
}

// Name returns the stored name of a trusted fingerprint.
func (t *Trust) Name(fp string) string {
	t.reload()
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.Peers[fp].Name
}

// List returns the trusted peers sorted by name.
func (t *Trust) List() (fps []string) {
	t.reload()
	t.mu.RLock()
	defer t.mu.RUnlock()
	for fp := range t.Peers {
		fps = append(fps, fp)
	}
	sort.Slice(fps, func(i, j int) bool { return t.Peers[fps[i]].Name < t.Peers[fps[j]].Name })
	return fps
}

// Add trusts fp under the given name and saves the store.
func (t *Trust) Add(fp, name string) error {
	t.reload()
	t.mu.Lock()
	t.Peers[fp] = TrustedPeer{Name: name, Added: time.Now().UTC()}
	t.mu.Unlock()
	return t.save()
}

// Remove revokes fp and saves the store.
func (t *Trust) Remove(fp string) error {
	t.reload()
	t.mu.Lock()
	delete(t.Peers, fp)
	t.mu.Unlock()
	return t.save()
}

func (t *Trust) save() error {
	t.mu.RLock()
	b, err := json.MarshalIndent(t, "", "  ")
	t.mu.RUnlock()
	if err != nil {
		return err
	}
	tmp := t.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, t.path); err != nil {
		return err
	}
	t.mu.Lock()
	t.stamp = stampOf(t.path)
	t.mu.Unlock()
	return nil
}

// PeerFingerprint extracts the pinned fingerprint of the remote end.
func PeerFingerprint(c *tls.Conn) (string, error) {
	st := c.ConnectionState()
	if len(st.PeerCertificates) == 0 {
		return "", errors.New("no peer certificate")
	}
	return FingerprintOf(st.PeerCertificates[0].Raw), nil
}

// TLSConfig builds a TLS 1.3 configuration with mutual authentication.
// With a nil trust store (pairing mode) every peer certificate is accepted at
// the TLS level; the caller must then verify the peer through PairingCode.
// Otherwise only fingerprints present in the trust store are accepted.
func (id *Identity) TLSConfig(trust *Trust) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{id.Cert},
		MinVersion:   tls.VersionTLS13,
		ClientAuth:   tls.RequireAnyClientCert,
		// Certificates are self-signed: the usual chain/hostname verification is
		// replaced by fingerprint pinning in VerifyPeerCertificate below.
		InsecureSkipVerify: true, //nolint:gosec
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("peer presented no certificate")
			}
			if trust == nil {
				return nil
			}
			if fp := FingerprintOf(raw[0]); !trust.Has(fp) {
				return fmt.Errorf("peer %s is not trusted", Short(fp))
			}
			return nil
		},
	}
}

// PairingCode derives the six digit code both humans must compare.
func PairingCode(fpA, fpB string) string {
	if fpA > fpB {
		fpA, fpB = fpB, fpA
	}
	s := sha256.Sum256([]byte("crosspointer-pairing-v1|" + fpA + "|" + fpB))
	n := (uint32(s[0])<<16 | uint32(s[1])<<8 | uint32(s[2])) % 1000000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

// Explain adds advice to the TLS errors that mean "the two computers are not
// paired with each other": the text names which side lacks the other's
// fingerprint and what to do. Other errors are returned unchanged.
func Explain(err error, dir string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	where := ""
	if dir != "" {
		where = " (archivio: " + filepath.Join(dir, "trust.json") + ")"
	}
	switch {
	case strings.Contains(msg, "is not trusted"):
		return msg + " — questo computer non ha associato l'altro" + where + ". Associali di nuovo (scheda «Computer» → «Attendi» da una parte e «Associa» dall'altra), usando lo stesso utente e la stessa cartella di configurazione con cui poi avvii il programma."
	case strings.Contains(msg, "bad certificate"), strings.Contains(msg, "certificate required"):
		return msg + " — l'altro computer rifiuta questo: non lo ha associato (o lo ha rimosso dall'elenco). Controlla l'elenco «Computer associati» dell'altro computer e, se manca, ripeti l'associazione."
	}
	return msg
}
