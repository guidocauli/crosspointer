// crosspointerd - Guido Cauli <guido.cauli@gmail.com>
//
// Command line daemon of CrossPointer: shares one mouse between computers as if
// their screens were a single extended desktop.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"github.com/guidocauli/crosspointer/internal/discover"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/guidocauli/crosspointer/internal/app"
	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/secure"
)

const usage = `crosspointerd - Guido Cauli <guido.cauli@gmail.com>

Usage: crosspointerd [-config DIR] [-context NAME] [-debug] COMMAND

Commands:
  crosspointerd source                       run as the computer that owns the mouse
  crosspointerd client                       run as a computer that receives the cursor
  crosspointerd pair listen                  on the source: admit a new client into the group
  crosspointerd pair connect HOST[:PORT]     on a client: ask the source to admit this computer
  crosspointerd id                           show this computer's name, addresses and fingerprint
  crosspointerd check HOST[:PORT]            test whether another computer can be reached
  crosspointerd discover                     list the sources on this network (UDP 24802)
  crosspointerd run                          start in the role saved in the configuration
  crosspointerd autostart on|off|status      start this service in the background at every login
                                             (systemd user unit on Linux, Run key on Windows,
                                             LaunchAgent on macOS)
  crosspointerd context list|current         contexts: independent network scenarios (own identity, computers, layout)
  crosspointerd context new NAME [FROM]      create a context (optionally with the settings of FROM)
  crosspointerd context use|remove NAME      activate / delete a context (a running daemon follows 'use')
  crosspointerd context rename OLD NEW
  crosspointerd context rule NAME [net=CIDR,...] [ssid=NAME,...]   when it switches in by itself
  crosspointerd context auto on|off          switch by itself when the network changes
  crosspointerd hosts                        paired computers with their screens
  crosspointerd trust list|remove FPRINT     manage the paired computers
  crosspointerd layout show                  print the screen layout (source)
  crosspointerd layout place NODE SIDE ANCHOR   put NODE to the left|right|above|below ANCHOR
  crosspointerd config set KEY VALUE         role, name, port, pair_port, source_addr (IP or IP:PORT),
                                             listen, pair_addr, backend, screen, keyboard (on|off),
                                             clipboard (on|off), debug (on|off)
  crosspointerd version

-config DIR sets the configuration directory (default: user config dir/crosspointer);
it must come before the command. -context NAME (or CROSSPOINTER_CONTEXT) pins a context for this run
and disables automatic switching; without it the active context is used.
-debug (or CROSSPOINTER_DEBUG=1, or "config set debug on") also logs the routine events,
such as the cursor moving between computers.
`

// main serves the macOS run loop (clipboard) on the main thread meanwhile.
func main() { input.RunWithMainLoop(realMain) }

func realMain() {
	fs := flag.NewFlagSet("crosspointerd", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	dirFlag := fs.String("config", "", "configuration directory")
	ctxFlag := fs.String("context", os.Getenv("CROSSPOINTER_CONTEXT"), "context to use")
	debugFlag := fs.Bool("debug", false, "log routine events too (the cursor moving between computers)")
	_ = fs.Parse(os.Args[1:])
	args := fs.Args()
	if *debugFlag {
		_ = os.Setenv("CROSSPOINTER_DEBUG", "1")
	}
	if len(args) == 0 {
		fs.Usage()
		os.Exit(2)
	}
	if args[0] == "version" || args[0] == "-v" || args[0] == "--version" {
		fmt.Println(app.Banner())
		return
	}
	dir := *dirFlag
	if dir == "" {
		var err error
		if dir, err = app.Dir(); err != nil {
			fatal(err)
		}
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		fatal(err)
	}
	root := dir
	cx, err := app.LoadContexts(root)
	if err != nil {
		fatal(err)
	}
	if args[0] == "context" {
		cmdContext(cx, args[1:])
		return
	}
	env := app.NetEnv{}
	if args[0] == "source" || args[0] == "client" {
		env = cx.NetFor() // only a service needs to look at the network
	}
	cname, err := cx.Resolve(*ctxFlag, env)
	if err != nil {
		fatal(err)
	}
	if dir, err = cx.Dir(cname); err != nil {
		fatal(err)
	}
	cfg, err := app.LoadConfig(dir)
	if err != nil {
		fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch args[0] {
	case "source", "client", "run":
		if !app.HasDisplay() && args[0] == "run" {
			fmt.Fprintln(os.Stderr, "crosspointerd: no graphical session yet")
			os.Exit(app.ExitNoDisplay)
		}
		fmt.Println(app.Banner())
		logf := func(f string, a ...any) { fmt.Printf(f+"\n", a...) }
		role := args[0]
		if role == "run" {
			role = "" // the role saved in the configuration
		}
		serve(ctx, cx, *ctxFlag, cname, role, logf)
	case "autostart":
		cmdAutostart(args[1:])
	case "discover":
		cmdDiscover(ctx, cfg, dir)
	case "id":
		id, err := secure.LoadOrCreate(dir, cfg.Name)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("%s\nname:        %s\nnode id:     %s\nfingerprint: %s\n", app.Banner(), cfg.Name, cfg.NodeID, id.Fingerprint)
		fmt.Printf("context:     %s\nrole:        %s\nconfig dir:  %s\n", cname, cfg.Role, cfg.Dir())
		kb := "off"
		if cfg.Keyboard && cfg.Role == app.RoleClient {
			kb = "on (accepts the source's keystrokes)"
		} else if cfg.Keyboard {
			kb = "on (shares this keyboard with the computer that has the cursor)"
		}
		fmt.Printf("keyboard:    %s\n", kb)
		cb := "off"
		if cfg.Clipboard {
			cb = "on (text copied here can be pasted on the others, moved only when pasted)"
		}
		fmt.Printf("clipboard:   %s\n", cb)
		if tr, err := secure.LoadTrust(cfg.Dir()); err == nil {
			fmt.Printf("paired with: %d computer(s) (crosspointerd trust list)\n", len(tr.List()))
		}
		fmt.Printf("addresses:   %s\n", strings.Join(app.LocalIPs(), ", "))
		fmt.Printf("ports:       pairing TCP %s, connection TCP %s (open them in the firewall)\n",
			app.PortOf(cfg.PairAddr, "24801"), app.PortOf(cfg.Listen, "24800"))
		_ = cfg.Save()
	case "check":
		if len(args) != 2 {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		r := app.CheckReach(ctx, args[1], "24801")
		fmt.Println(r.Message)
		if !r.OK {
			os.Exit(1)
		}
	case "trust":
		cmdTrust(cfg, args[1:])
	case "hosts":
		cmdHosts(cfg)
	case "pair":
		cmdPair(ctx, cfg, args[1:])
	case "layout":
		cmdLayout(cfg, args[1:])
	case "config":
		cmdConfig(cfg, args[1:])
	default:
		fs.Usage()
		os.Exit(2)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "crosspointerd:", err)
	os.Exit(1)
}

func cmdHosts(cfg *app.Config) {
	tr, err := secure.LoadTrust(cfg.Dir())
	if err != nil {
		fatal(err)
	}
	for _, h := range cfg.Enrolled(tr, nil) {
		seen := "never"
		if !h.LastSeen.IsZero() {
			seen = h.LastSeen.Local().Format("2006-01-02 15:04")
		}
		fmt.Printf("%-20s %s  last seen %s\n", h.Name, secure.Short(h.FP), seen)
		for _, m := range h.Monitors {
			fmt.Printf("    %-14s %dx%d at %d,%d\n", m.Name, m.Rect.W, m.Rect.H, m.Rect.X, m.Rect.Y)
		}
	}
}

func cmdTrust(cfg *app.Config, args []string) {
	tr, err := secure.LoadTrust(cfg.Dir())
	if err != nil {
		fatal(err)
	}
	switch {
	case len(args) == 1 && args[0] == "list":
		for _, fp := range tr.List() {
			fmt.Printf("%-24s %s\n", tr.Name(fp), fp)
		}
	case len(args) == 2 && args[0] == "remove":
		for _, fp := range tr.List() {
			if strings.HasPrefix(fp, strings.ToLower(args[1])) {
				name := tr.Name(fp)
				if err := tr.Remove(fp); err != nil {
					fatal(err)
				}
				if id := cfg.ForgetHost(fp); id != "" {
					cfg.DropNode(id)
				}
				if err := cfg.Save(); err != nil {
					fatal(err)
				}
				fmt.Println("removed", name, fp)
				return
			}
		}
		fatal(fmt.Errorf("no trusted computer matches %q", args[1]))
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func cmdPair(ctx context.Context, cfg *app.Config, args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	id, err := secure.LoadOrCreate(cfg.Dir(), cfg.Name)
	if err != nil {
		fatal(err)
	}
	tr, err := secure.LoadTrust(cfg.Dir())
	if err != nil {
		fatal(err)
	}
	in := bufio.NewReader(os.Stdin)
	confirm := func(code, fp string) bool {
		fmt.Printf("\nPairing code: %s\nPeer fingerprint: %s\n", code, secure.Short(fp))
		fmt.Print("Does the other computer show the same code? [y/N] ")
		line, _ := in.ReadString('\n')
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "y")
	}
	_ = cfg.Save()
	var name string
	switch args[0] {
	case "listen":
		if cfg.Role != app.RoleSource {
			fatal(fmt.Errorf("only the source admits new computers: this one is a %s; run 'crosspointerd pair connect SOURCE_IP' here, or make it the source with 'crosspointerd config set role source'", cfg.Role))
		}
		fmt.Printf("waiting for a client on %s ...\n", cfg.PairAddr)
		for _, ip := range app.LocalIPs() {
			if cfg.PairPort() == app.DefaultPairPort {
				fmt.Printf("  on the other computer run:  crosspointerd pair connect %s\n", ip)
			} else {
				fmt.Printf("  on the other computer run:  crosspointerd pair connect %s:%s\n", ip, cfg.PairPort())
			}
		}
		name, err = secure.PairListen(ctx, cfg.PairAddr, id, tr, cfg.Name, confirm)
	case "connect":
		if cfg.Role == app.RoleSource {
			fatal(fmt.Errorf("this computer is the source: it admits the clients with 'crosspointerd pair listen', it does not join other computers"))
		}
		if len(args) != 2 {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		addr, aerr := cfg.PairDial(args[1])
		if aerr != nil {
			fatal(aerr)
		}
		name, err = secure.PairDial(ctx, addr, id, tr, cfg.Name, confirm)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		if args[0] == "connect" {
			a, _ := cfg.PairDial(args[1])
			fmt.Fprintln(os.Stderr, app.ExplainDial(err, a))
		}
		fatal(err)
	}
	fmt.Printf("paired with %s\n", name)
}

func cmdLayout(cfg *app.Config, args []string) {
	switch {
	case len(args) == 1 && args[0] == "show":
		for _, n := range cfg.Layout.Nodes {
			b := n.GlobalBounds()
			fmt.Printf("%-20s id=%s origin=(%d,%d) global=%dx%d at (%d,%d)\n", n.Name, n.ID, n.Origin.X, n.Origin.Y, b.W, b.H, b.X, b.Y)
		}
	case len(args) == 4 && args[0] == "place":
		sides := map[string]geom.Dir{"right": geom.Right, "left": geom.Left, "above": geom.Up, "below": geom.Down}
		side, ok := sides[args[2]]
		if !ok {
			fatal(fmt.Errorf("side must be left, right, above or below"))
		}
		find := func(q string) string {
			for _, n := range cfg.Layout.Nodes {
				if n.ID == q || n.Name == q {
					return n.ID
				}
			}
			fatal(fmt.Errorf("unknown computer %q (connect it once, or see `layout show`)", q))
			return ""
		}
		cfg.Layout.SnapAdjacent(find(args[1]), find(args[3]), side)
		if err := cfg.Layout.Validate(); err != nil {
			fatal(err)
		}
		if err := cfg.Save(); err != nil {
			fatal(err)
		}
		fmt.Println("layout updated; restart the source to apply")
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func cmdConfig(cfg *app.Config, args []string) {
	if len(args) != 3 || args[0] != "set" {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch args[1] {
	case "role":
		cfg.Role = args[2]
	case "name":
		cfg.Name = args[2]
	case "listen":
		cfg.Listen = args[2]
	case "port":
		l, err := app.SetPort(cfg.Listen, args[2])
		if err != nil {
			fatal(err)
		}
		cfg.Listen = l
	case "pair_port":
		l, err := app.SetPort(cfg.PairAddr, args[2])
		if err != nil {
			fatal(err)
		}
		cfg.PairAddr = l
	case "source_addr":
		if _, err := app.NormalizeAddr(args[2], cfg.ConnPort()); err != nil {
			fatal(err)
		}
		cfg.SourceAddr = args[2]
		cfg.SourceID, cfg.SourceIDAddr = "", "" // explicit change: bind to whoever answers there
	case "pair_addr":
		cfg.PairAddr = args[2]
	case "backend":
		cfg.Backend = args[2]
	case "debug":
		switch strings.ToLower(args[2]) {
		case "on", "true", "yes", "1":
			cfg.Debug = true
		case "off", "false", "no", "0":
			cfg.Debug = false
		default:
			fatal(fmt.Errorf("debug: expected on or off"))
		}
	case "keyboard":
		switch strings.ToLower(args[2]) {
		case "on", "true", "yes", "1":
			cfg.Keyboard = true
		case "off", "false", "no", "0":
			cfg.Keyboard = false
		default:
			fatal(fmt.Errorf("keyboard: expected on or off"))
		}
	case "clipboard":
		switch strings.ToLower(args[2]) {
		case "on", "true", "yes", "1":
			cfg.Clipboard = true
		case "off", "false", "no", "0":
			cfg.Clipboard = false
		default:
			fatal(fmt.Errorf("clipboard: expected on or off"))
		}
	case "screen":
		cfg.Screen = args[2]
		if _, err := cfg.ScreenMonitors(); err != nil {
			fatal(err)
		}
	default:
		fatal(fmt.Errorf("unknown key %q", args[1]))
	}
	if err := cfg.Save(); err != nil {
		fatal(err)
	}
	fmt.Println("ok")
}

// serve runs the role in the chosen context and follows the active context: when
// another process (the GUI, "context use") or a network change selects another
// one, the service restarts in it. pinned disables the switching.
func serve(ctx context.Context, cx *app.Contexts, pinned, name, role string, logf func(string, ...any)) {
	inst, err := app.AcquireInstance(app.KindDaemon)
	if err != nil {
		fmt.Fprintln(os.Stderr, "crosspointerd:", err)
		os.Exit(3) // the systemd unit does not restart on this code (RestartPreventExitStatus=3)
	}
	defer inst.Release()
	for {
		dir, err := cx.Dir(name)
		if err != nil {
			fatal(err)
		}
		cfg, err := app.LoadConfig(dir)
		if err != nil {
			fatal(err)
		}
		if role != "" {
			cfg.Role = role
		}
		_ = cfg.Save()
		logf("context: %s", name)
		rctx, cancel := context.WithCancel(ctx)
		next := make(chan string, 1)
		go func() {
			next <- app.WatchContexts(rctx.Done(), cx.Root(), pinned, name, 3*time.Second, nil)
		}()
		errc := make(chan error, 1)
		go func() { errc <- app.Run(rctx, cfg, app.Callbacks{Logf: logf}, nil) }()
		select {
		case to := <-next:
			if to == "" {
				cancel()
				<-errc
				return
			}
			cancel()
			<-errc
			logf("switching context: %s -> %s", name, to)
			cx, err = app.LoadContexts(cx.Root())
			if err != nil {
				fatal(err)
			}
			name, role = to, "" // the new context has its own role
		case err := <-errc:
			cancel()
			if err != nil {
				fatal(err)
			}
			return
		}
	}
}

func cmdContext(cx *app.Contexts, args []string) {
	bad := func() {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if len(args) == 0 {
		bad()
	}
	must := func(err error) {
		if err != nil {
			fatal(err)
		}
	}
	switch {
	case args[0] == "list" && len(args) == 1:
		for _, it := range cx.Items {
			mark := " "
			if it.Name == cx.Active {
				mark = "*"
			}
			rule := ""
			if len(it.Nets)+len(it.SSIDs) > 0 {
				rule = fmt.Sprintf("  nets=%s ssid=%s", strings.Join(it.Nets, ","), strings.Join(it.SSIDs, ","))
			}
			fmt.Printf("%s %s%s\n", mark, it.Name, rule)
		}
		if cx.NoAuto {
			fmt.Println("(automatic switching by network: off)")
		}
	case args[0] == "current" && len(args) == 1:
		fmt.Println(cx.Active)
	case args[0] == "new" && (len(args) == 2 || len(args) == 3):
		from := ""
		if len(args) == 3 {
			from = args[2]
		}
		must(cx.Create(args[1], from))
		fmt.Println("created", args[1])
	case args[0] == "use" && len(args) == 2:
		must(cx.Use(args[1]))
		fmt.Println("active context:", args[1])
	case args[0] == "remove" && len(args) == 2:
		must(cx.Remove(args[1]))
		fmt.Println("removed", args[1])
	case args[0] == "rename" && len(args) == 3:
		must(cx.Rename(args[1], args[2]))
		fmt.Println("renamed", args[1], "->", args[2])
	case args[0] == "auto" && len(args) == 2 && (args[1] == "on" || args[1] == "off"):
		cx.NoAuto = args[1] == "off"
		must(cx.Save())
		fmt.Println("automatic switching:", args[1])
	case args[0] == "rule" && len(args) >= 2:
		var nets, ssids []string
		for _, a := range args[2:] {
			switch k, v, _ := strings.Cut(a, "="); k {
			case "net":
				nets = strings.Split(v, ",")
			case "ssid":
				ssids = strings.Split(v, ",")
			default:
				bad()
			}
		}
		if len(args) == 2 { // no arguments: use the current network
			e := app.CurrentNet()
			nets, ssids = e.NetBlocks(), nil
			if e.SSID != "" {
				ssids = []string{e.SSID}
			}
			fmt.Printf("current network: nets=%s ssid=%s\n", strings.Join(nets, ","), e.SSID)
		}
		must(cx.SetRule(args[1], nets, ssids))
		fmt.Println("rule set for", args[1])
	default:
		bad()
	}
}

func cmdAutostart(args []string) {
	if len(args) != 1 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch args[0] {
	case "status":
		a, err := app.GetAutostart()
		if err != nil {
			fatal(err)
		}
		if !a.Enabled {
			fmt.Println("start at login: off")
			return
		}
		fmt.Println("start at login: on:", strings.Join(a.Command, " "))
	case "on":
		exe, err := os.Executable()
		if err == nil {
			exe, err = filepath.EvalSymlinks(exe)
		}
		if err != nil {
			fatal(err)
		}
		if err := app.SetAutostart(true, []string{exe, "run"}); err != nil {
			fatal(err)
		}
		fmt.Println("start at login: on (from the next login; the GUI can replace it with its own)")
	case "off":
		if err := app.SetAutostart(false, nil); err != nil {
			fatal(err)
		}
		fmt.Println("start at login: off")
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func cmdDiscover(ctx context.Context, cfg *app.Config, dir string) {
	tr, err := secure.LoadTrust(dir)
	if err != nil {
		fatal(err)
	}
	found, err := discover.Discover(ctx, cfg.DiscoveryUDP(), 2*time.Second)
	if err != nil {
		fatal(err)
	}
	if len(found) == 0 {
		fmt.Println("no source answered on this network (is it running? UDP port", cfg.DiscoveryUDP(), "open?)")
		return
	}
	for _, f := range found {
		state := "new: pair with 'crosspointerd pair connect " + f.IP + "'"
		if tr.Has(f.FP) {
			state = "paired"
		}
		fmt.Printf("%-20s %-22s fingerprint %s  (%s)\n", f.Name, f.Addr(), secure.Short(f.FP), state)
	}
}
