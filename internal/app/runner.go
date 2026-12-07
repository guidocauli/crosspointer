package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/guidocauli/crosspointer/internal/discover"
	"net"
	"strconv"
	"time"

	"github.com/guidocauli/crosspointer/internal/engine"
	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/secure"
)

// Runtime is a running Source or Client, observable by the GUI.
type Runtime struct {
	Cfg    *Config
	Source *engine.Source // set when Role == source
	Client *engine.Client // set when Role == client
}

// Callbacks lets a front end observe the runtime.
type Callbacks struct {
	Logf     engine.Logf
	OnChange func()                       // peers, layout or ownership changed
	OnState  func(connected, active bool) // client only
	// OnSourceAddr: the client found its source at a new address (client only).
	OnSourceAddr func(addr string)
}

// Run starts the configured role and blocks until ctx ends or a fatal error occurs.
// started, when not nil, receives the Runtime as soon as it exists.
func Run(ctx context.Context, cfg *Config, cb Callbacks, started func(*Runtime)) error {
	id, err := secure.LoadOrCreate(cfg.Dir(), cfg.Name)
	if err != nil {
		return err
	}
	trust, err := secure.LoadTrust(cfg.Dir())
	if err != nil {
		return err
	}
	mons, err := cfg.ScreenMonitors()
	if err != nil {
		return err
	}
	be, err := input.New(input.Options{Backend: cfg.Backend, Monitors: mons, Role: cfg.Role, Keyboard: cfg.Keyboard, Clipboard: cfg.Clipboard})
	if err != nil {
		return err
	}
	defer be.Close()
	cb.Logf.F("%s, context dir %s", Banner(), cfg.Dir())
	cb.Logf.F("input backend: %s", be.Name())

	var clip input.Clipboard
	if cfg.Clipboard {
		c, done, err := input.NewClipboard(be)
		if err != nil {
			cb.Logf.F("clipboard: not shared: %v", err)
		} else {
			defer done()
			clip = c
		}
	}

	rt := &Runtime{Cfg: cfg}
	switch cfg.Role {
	case RoleSource:
		return runSource(ctx, cfg, cb, rt, id, trust, be, clip, started)
	case RoleClient:
		return runClient(ctx, cfg, cb, rt, id, trust, be, clip, started)
	}
	return fmt.Errorf("unknown role %q", cfg.Role)
}

func runSource(ctx context.Context, cfg *Config, cb Callbacks, rt *Runtime, id *secure.Identity, trust *secure.Trust, be input.Backend, clip input.Clipboard, started func(*Runtime)) error {
	layout := cfg.Layout
	src := engine.NewSource(engine.SourceOptions{
		Debug: cfg.DebugOn(), Clipboard: clip, ShareClipboard: clip != nil, SelfID: cfg.NodeID, Name: cfg.Name, Layout: &layout, Backend: be, ShareKeyboard: cfg.Keyboard, Logf: cb.Logf, Trusted: trust.Has,
		OnChange: func() {
			cfg.SetLayout(rt.Source.Layout())
			cfg.NoteHosts(rt.Source.Peers(), time.Now())
			_ = cfg.Save()
			if cb.OnChange != nil {
				cb.OnChange()
			}
		},
	})
	rt.Source = src
	ln, err := secure.ListenTLS(cfg.Listen, id.TLSConfig(trust))
	if err != nil {
		return err
	}
	defer ln.Close()
	cb.Logf.F("source %q listening on %s (fingerprint %s)", cfg.Name, ln.Addr(), secure.Short(id.Fingerprint))
	if !cfg.NoDiscovery {
		go func() {
			port, _ := strconv.Atoi(cfg.ConnPort())
			pair, _ := strconv.Atoi(cfg.PairPort())
			var bind net.IP
			if h, _, err := net.SplitHostPort(cfg.Listen); err == nil {
				bind = net.ParseIP(h)
			}
			err := discover.Responder(ctx, cfg.DiscoveryUDP(), bind, func() discover.Announce {
				return discover.Announce{Name: cfg.Name, ID: cfg.NodeID, FP: id.Fingerprint, Port: port, PairPort: pair, Version: Version}
			}, cb.Logf.F)
			if err != nil && ctx.Err() == nil {
				cb.Logf.F("discovery: the clients cannot find this source by themselves (%v); they can still use its address", err)
			}
		}()
	}
	if started != nil {
		started(rt)
	}
	errc := make(chan error, 2)
	go func() { errc <- src.Serve(ctx, ln) }()
	go func() { errc <- src.Run(ctx) }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-errc:
		return err
	}
}

func runClient(ctx context.Context, cfg *Config, cb Callbacks, rt *Runtime, id *secure.Identity, trust *secure.Trust, be input.Backend, clip input.Clipboard, started func(*Runtime)) error {
	if cfg.SourceAddr == "" && cfg.NoDiscovery {
		return errors.New("source address not set (and looking for the source on the network is off)")
	}
	pinned := ""
	if cfg.SourceIDAddr == cfg.SourceAddr {
		pinned = cfg.SourceID
	}
	cli := engine.NewClient(engine.ClientOptions{
		Debug: cfg.DebugOn(), Clipboard: clip, ShareClipboard: clip != nil, SelfID: cfg.NodeID, Name: cfg.Name, Backend: be, AcceptKeyboard: cfg.Keyboard, Logf: cb.Logf, OnState: cb.OnState,
		SourceID: pinned,
		OnSource: func(id string) {
			cfg.SourceID, cfg.SourceIDAddr = id, cfg.SourceAddr
			_ = cfg.Save()
		},
	})
	rt.Client = cli
	if started != nil {
		started(rt)
	}
	wait := time.Second
	lastLocal := ""
	var (
		failures int       // dials in a row that did not reach the source
		lastLook time.Time // last look on the network
		told     bool
		lookWait = 2 * time.Second
	)
	for ctx.Err() == nil {
		// this computer first: without a working input backend there is no
		// point in connecting (the source would see us come and go every second)
		if err := cli.Prepare(); err != nil {
			if msg := err.Error(); msg != lastLocal {
				lastLocal = msg
				cb.Logf.F("cannot inject input on this computer: %v (trying again every 5 s; nothing else to do once it is fixed)", err)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(5 * time.Second):
			}
			continue
		}
		if lastLocal != "" {
			cb.Logf.F("input backend ready")
			lastLocal = ""
		}
		// no address yet, or the source does not answer where it was: look for
		// it on this network (only a trusted source is taken)
		if cfg.SourceAddr == "" || (failures >= 2 && time.Since(lastLook) > 30*time.Second) {
			lastLook = time.Now()
			if a := findSource(ctx, cfg, trust, cb); a != "" && a != cfg.SourceAddr {
				cb.Logf.F("source found on the network at %s", a)
				cfg.SourceAddr = a
				if cb.OnSourceAddr != nil {
					cb.OnSourceAddr(a)
				}
				if cfg.SourceIDAddr != "" {
					cfg.SourceIDAddr = a // the same source, at its new address
				}
				_ = cfg.Save()
				failures = 0
			}
		}
		if cfg.SourceAddr == "" {
			if !told {
				told = true
				cb.Logf.F("no source address and no trusted source found on the network yet: pair with the source, or set its address (still looking)")
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(lookWait):
			}
			lookWait = min(lookWait*2, 15*time.Second) // soon at first: the source may be starting too
			lastLook = time.Time{}
			continue
		}
		lookWait = 2 * time.Second
		d := secure.TLSDialer(5*time.Second, id.TLSConfig(trust))
		addr, err := cfg.SourceDial()
		if err != nil {
			return fmt.Errorf("source address: %w", err)
		}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			wait, failures = time.Second, 0
			err = cli.Run(ctx, conn)
		} else {
			failures++
		}
		if ctx.Err() != nil {
			return nil
		}
		cb.Logf.F("disconnected from %s: %s (retrying in %s)", cfg.SourceAddr, secure.Explain(err, cfg.Dir()), wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(wait*2, 15*time.Second)
	}
	return nil
}

// findSource looks on the network for the source of this client: one whose
// certificate it trusts (and the one it is bound to, if any). "" if none.
func findSource(ctx context.Context, cfg *Config, trust *secure.Trust, cb Callbacks) string {
	if cfg.NoDiscovery || len(trust.List()) == 0 {
		return ""
	}
	found, err := discover.Discover(ctx, cfg.DiscoveryUDP(), 1500*time.Millisecond)
	if err != nil {
		return ""
	}
	pinned := ""
	if cfg.SourceIDAddr == cfg.SourceAddr {
		pinned = cfg.SourceID
	}
	f, ok := discover.Pick(found, trust.Has, pinned)
	if !ok {
		return ""
	}
	return f.Addr()
}
