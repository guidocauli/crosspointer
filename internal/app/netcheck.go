package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"syscall"
	"time"
)

// LocalIPs lists the IPv4 addresses of this computer that another computer on
// the network could use to reach it (loopback, link-local and down interfaces
// are left out).
func LocalIPs() []string {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipn.IP.To4()
			if ip == nil || ip.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, ip.String())
		}
	}
	sort.Strings(out)
	return out
}

// PortOf returns the port of an address such as ":24801" or "host:24800".
func PortOf(addr, def string) string {
	if _, p, err := net.SplitHostPort(addr); err == nil && p != "" {
		return p
	}
	return def
}

// Reach is the outcome of CheckReach.
type Reach struct {
	OK      bool
	Message string // human readable diagnosis (Italian, for the interface)
}

// CheckReach tries a plain TCP connection to addr (adding defPort when none is
// given) and explains the result: it is what tells apart "nobody is listening"
// from "something is blocking the traffic".
func CheckReach(ctx context.Context, addr, defPort string) Reach {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return Reach{Message: "Indirizzo non indicato."}
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, defPort)
	}
	d := net.Dialer{Timeout: 4 * time.Second}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err == nil {
		c.Close()
		return Reach{OK: true, Message: "Raggiungibile: " + addr + " risponde."}
	}
	return Reach{Message: ExplainDial(err, addr)}
}

// ExplainDial turns a connection error into advice the user can act on.
func ExplainDial(err error, addr string) string {
	port := PortOf(addr, "")
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns):
		return fmt.Sprintf("Il nome «%s» non viene risolto. Usa l'indirizzo IP del computer (lo trovi nella scheda «Computer» dell'altro computer).", addr)
	case errors.Is(err, syscall.ECONNREFUSED):
		what := "La Sorgente dev'essere avviata (passo «Avvio e verifica» o pulsante «Avvia»)."
		if port == "24801" {
			what = "La Sorgente dev'essere in attesa di associazione (passo «Associa i computer» → «Attendi un computer»)."
		}
		return fmt.Sprintf("Il computer %s è raggiungibile ma nessun programma ascolta sulla porta %s. %s Poi riprova.", addr, port, what)
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return fmt.Sprintf("Nessuna risposta da %s entro il tempo limite. Cause più frequenti: indirizzo IP sbagliato o computer su un'altra rete; firewall dell'altro computer che blocca la porta TCP %s (su Windows consenti l'accesso quando compare la richiesta; su Linux apri la porta con ufw/firewalld).", addr, port)
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return fmt.Sprintf("Il computer %s non è raggiungibile dalla rete: controlla indirizzo e connessione.", addr)
	}
	return fmt.Sprintf("Connessione a %s non riuscita: %v", addr, err)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout() || errors.Is(err, os.ErrDeadlineExceeded)
}
