package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/guidocauli/crosspointer/internal/input"
)

// Check is the result of one preliminary test of the connection wizard.
type Check struct {
	Name     string
	OK       bool
	Blocking bool   // when not OK, the wizard cannot go on
	Detail   string // what was found
	Hint     string // what to do when it failed
}

// Env lets tests replace the parts of the system the checks touch.
type Env struct {
	NewBackend func(input.Options) (input.Backend, error)
	Listen     func(addr string) (closer, error)
	IPs        func() []string
}

type closer interface{ Close() error }

// DefaultEnv uses the real system.
func DefaultEnv() Env {
	return Env{
		NewBackend: input.New,
		Listen:     func(a string) (closer, error) { return net.Listen("tcp", a) },
		IPs:        LocalIPs,
	}
}

// NormalizeAddr turns "192.168.1.20" or "host:1234" into HOST:PORT, adding defPort
// when there is none, and refuses anything that cannot be an address.
func NormalizeAddr(s, defPort string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("indirizzo mancante")
	}
	if strings.ContainsAny(s, " \t/\\") {
		return "", fmt.Errorf("indirizzo %q non valido", s)
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		host, port = strings.Trim(s, "[]"), defPort
	}
	if host == "" {
		return "", fmt.Errorf("indirizzo %q senza computer", s)
	}
	if n := parsePort(port); n == 0 {
		return "", fmt.Errorf("porta %q non valida", port)
	}
	return net.JoinHostPort(host, port), nil
}

func parsePort(p string) int {
	n := 0
	for _, r := range p {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
		if n > 65535 {
			return 0
		}
	}
	return n
}

// Preflight runs the tests that must pass before connecting two computers.
// role is RoleSource or RoleClient. It never grabs the mouse.
func Preflight(cfg *Config, role string, env Env) []Check {
	var out []Check
	add := func(c Check) { out = append(out, c) }

	// 1. the network
	if ips := env.IPs(); len(ips) > 0 {
		add(Check{Name: "Rete", OK: true, Detail: "indirizzi: " + strings.Join(ips, ", ")})
	} else {
		add(Check{Name: "Rete", Blocking: true, Detail: "nessuna rete attiva trovata",
			Hint: "Collega il computer alla rete (cavo o Wi-Fi) e ripeti il controllo."})
	}

	// 2. the ports (source: connection and pairing)
	if role == RoleSource {
		for _, p := range []struct{ name, addr string }{{"Porta di collegamento", cfg.Listen}, {"Porta di associazione", cfg.PairAddr}} {
			ln, err := env.Listen(p.addr)
			if err != nil {
				add(Check{Name: p.name, Blocking: true, Detail: fmt.Sprintf("la porta %s non è utilizzabile: %v", PortOf(p.addr, "?"), err),
					Hint: "Un altro programma usa già la porta (forse un'altra copia di CrossPointer in esecuzione): chiudila e ripeti."})
				continue
			}
			ln.Close()
			add(Check{Name: p.name, OK: true, Detail: "TCP " + PortOf(p.addr, "?") + " libera (consentila nel firewall)"})
		}
	}

	// 3. the input backend and the screens
	mons, merr := cfg.ScreenMonitors()
	if merr != nil {
		add(Check{Name: "Schermi", Blocking: true, Detail: merr.Error(), Hint: "Correggi «Dimensione schermo» (es. 1920x1080) o lascialo vuoto."})
		return out
	}
	be, err := env.NewBackend(input.Options{Backend: cfg.Backend, Monitors: mons, Role: role})
	if err != nil {
		add(Check{Name: "Mouse", Blocking: true, Detail: err.Error(), Hint: "Scegli un altro «Backend di input» o consulta il README (permessi, compositore)."})
		return out
	}
	defer be.Close()
	ms, err := be.Monitors()
	if err != nil || len(ms) == 0 {
		d := "nessuno schermo rilevato"
		if err != nil {
			d = err.Error()
		}
		add(Check{Name: "Schermi", Blocking: true, Detail: d, Hint: "Indica la dimensione dello schermo a mano (es. 1920x1080) nelle impostazioni."})
		return out
	}
	var parts []string
	for _, m := range ms {
		parts = append(parts, fmt.Sprintf("%d×%d", m.Rect.W, m.Rect.H))
	}
	add(Check{Name: "Schermi", OK: true, Detail: fmt.Sprintf("%d: %s (adattatore %s)", len(ms), strings.Join(parts, " + "), be.Name())})

	// starting the backend is what reveals missing permissions or an unpatched compositor
	startErr := make(chan error, 1)
	go func() { startErr <- be.Start() }()
	select {
	case err = <-startErr:
	case <-time.After(8 * time.Second):
		err = errors.New("nessuna risposta dal sistema di input")
	}
	if err != nil {
		add(Check{Name: "Controllo del mouse", Blocking: true, Detail: err.Error(),
			Hint: "Di solito mancano i permessi (gruppo «input» e regola udev) o il compositore non è compatibile."})
		return out
	}
	if role == RoleSource {
		if _, _, ok := be.Position(); !ok {
			if _, edge := be.(input.EdgeBackend); !edge {
				add(Check{Name: "Controllo del mouse", Blocking: true, Detail: "la posizione del cursore non è leggibile",
					Hint: "Il mouse non potrebbe passare agli altri computer: usa un altro backend o aggiorna il compositore."})
				return out
			}
		}
	}
	add(Check{Name: "Controllo del mouse", OK: true, Detail: "il sistema di input risponde"})
	return out
}

// Blocked reports whether any check prevents going on.
func Blocked(cs []Check) bool {
	for _, c := range cs {
		if !c.OK && c.Blocking {
			return true
		}
	}
	return false
}

// ApplyWizard validates and stores what the wizard collected. sourceAddr is only
// used for the client role.
func (c *Config) ApplyWizard(role, name, sourceAddr string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("il nome del computer non può essere vuoto")
	}
	if len(name) > 64 {
		return errors.New("il nome del computer è troppo lungo")
	}
	switch role {
	case RoleSource:
	case RoleClient:
		a, err := NormalizeAddr(sourceAddr, "24800")
		if err != nil {
			return err
		}
		sourceAddr = a
	default:
		return fmt.Errorf("ruolo %q sconosciuto", role)
	}
	c.mu.Lock()
	c.Role, c.Name = role, name
	if role == RoleClient {
		c.SourceAddr = sourceAddr
	}
	c.mu.Unlock()
	return c.Save()
}

// DiagnoseClient explains why a client that was started does not get connected:
// it tells apart an unreachable source, a source that is not running and a
// pairing problem, using the last error the client logged.
func DiagnoseClient(ctx context.Context, cfg *Config, lastErr string) string {
	if cfg.SourceAddr == "" {
		return "Manca l'indirizzo della sorgente."
	}
	r := CheckReach(ctx, cfg.SourceAddr, "24800")
	if !r.OK {
		return r.Message
	}
	if lastErr != "" {
		return "La sorgente è raggiungibile ma rifiuta il collegamento: " + lastErr
	}
	return "La sorgente è raggiungibile; il collegamento è in corso."
}
