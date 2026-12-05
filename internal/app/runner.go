package app

import (
	"context"
	"errors"
	"fmt"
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
}

// Run starts the configured role and blocks until ctx ends or a fatal error occurs.
// started, when not nil, receives the Runtime as soon as it exists.
func Run(ctx context.Context, cfg *Config, cb Callbacks, started func(*Runtime)) error {
	unlock, err := lockDir(cfg.Dir())
	if err != nil {
		return err
	}
	defer unlock()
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
	be, err := input.New(input.Options{Backend: cfg.Backend, Monitors: mons, Role: cfg.Role, Keyboard: cfg.Keyboard})
	if err != nil {
		return err
	}
	defer be.Close()
	cb.Logf.F("%s, context dir %s", Banner(), cfg.Dir())
	cb.Logf.F("input backend: %s", be.Name())

	rt := &Runtime{Cfg: cfg}
	switch cfg.Role {
	case RoleSource:
		return runSource(ctx, cfg, cb, rt, id, trust, be, started)
	case RoleClient:
		return runClient(ctx, cfg, cb, rt, id, trust, be, started)
	}
	return fmt.Errorf("unknown role %q", cfg.Role)
}

func runSource(ctx context.Context, cfg *Config, cb Callbacks, rt *Runtime, id *secure.Identity, trust *secure.Trust, be input.Backend, started func(*Runtime)) error {
	layout := cfg.Layout
	src := engine.NewSource(engine.SourceOptions{
		Debug: cfg.DebugOn(), SelfID: cfg.NodeID, Name: cfg.Name, Layout: &layout, Backend: be, ShareKeyboard: cfg.Keyboard, Logf: cb.Logf, Trusted: trust.Has,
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

func runClient(ctx context.Context, cfg *Config, cb Callbacks, rt *Runtime, id *secure.Identity, trust *secure.Trust, be input.Backend, started func(*Runtime)) error {
	if cfg.SourceAddr == "" {
		return errors.New("source address not set")
	}
	pinned := ""
	if cfg.SourceIDAddr == cfg.SourceAddr {
		pinned = cfg.SourceID
	}
	cli := engine.NewClient(engine.ClientOptions{
		Debug: cfg.DebugOn(), SelfID: cfg.NodeID, Name: cfg.Name, Backend: be, AcceptKeyboard: cfg.Keyboard, Logf: cb.Logf, OnState: cb.OnState,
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
		d := secure.TLSDialer(5*time.Second, id.TLSConfig(trust))
		addr, err := cfg.SourceDial()
		if err != nil {
			return fmt.Errorf("source address: %w", err)
		}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			wait = time.Second
			err = cli.Run(ctx, conn)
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
