// crosspointer - Guido Cauli <guido.cauli@gmail.com>
//
// Graphical front end of CrossPointer: share one mouse between computers as if
// their screens were a single extended desktop.
package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/guidocauli/crosspointer/internal/discover"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	mdapp "github.com/guidocauli/crosspointer/internal/app"
	"github.com/guidocauli/crosspointer/internal/engine"
	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/secure"
)

type ui struct {
	cfg     *mdapp.Config
	cx      *mdapp.Contexts
	ctxName string
	pinned  string // --context NAME: no switching by network or by other processes
	swMu    sync.Mutex
	quitCh  chan struct{}
	quitOne sync.Once
	ctxSel  *widget.Select
	ctxNote *widget.Label
	trayCtx *fyne.MenuItem
	win     fyne.Window
	app     fyne.App
	wiz     *wizard
	conn    atomic.Bool

	trayMenu  *fyne.Menu
	trayRun   *fyne.MenuItem
	hintShown atomic.Bool
	seen      map[string]string // peers connected at the last refresh (id -> name)

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
	rt     *mdapp.Runtime
	log    []string

	role                     *widget.RadioGroup
	name                     *widget.Entry
	listen                   *widget.Entry
	sourceAddr               *widget.Entry // host of the source
	sourcePort               *widget.Entry
	pairPort                 *widget.Entry
	addArea                  *fyne.Container
	listenBtn                *widget.Button
	connectBtn               *widget.Button
	pairHelpSrc, pairHelpCli *widget.Label
	pairCliRow               *fyne.Container
	pairListenPort           *widget.Entry
	tabs                     *container.AppTabs
	compTabs                 *container.AppTabs
	pairCancel               context.CancelFunc
	pairStop                 *widget.Button
	confirmPair              func(code, fp string) bool // tests: answers in place of the dialog
	form                     *widget.Form
	checkBtn                 *widget.Button
	findBtn                  *widget.Button
	backend                  *widget.Select
	keyboard                 *widget.Check
	clipboard                *widget.Check
	optMin                   *widget.Check
	optAuto                  *widget.Check
	optNotify                *widget.Check
	optDebug                 *widget.Check
	optLogin                 *widget.Check
	screen                   *widget.Entry
	startBtn                 *widget.Button
	status                   *widget.Label
	peers                    *selText
	logBox                   *selText
	lv                       *layoutView
	layoutNote               *widget.Label
	pairAddr                 *widget.Entry
	pairStatus               *selText
	trustList                *widget.List
	hosts                    []mdapp.HostView
	selfInfo                 *selText
	reachLabel               *selText
	selfNet                  *selText
	pairReach                *selText
}

func main() {
	inst, err := mdapp.AcquireInstance(mdapp.KindGUI)
	if err != nil {
		var ar *mdapp.AlreadyRunning
		if errors.As(err, &ar) && ar.Kind == mdapp.KindGUI && mdapp.AskShow() {
			return // the window already open comes to the front
		}
		fmt.Fprintln(os.Stderr, "crosspointer:", err)
		showFatal(err)
		os.Exit(1)
	}
	defer inst.Release()
	root, err := mdapp.Dir()
	if err != nil {
		panic(err)
	}
	cx, err := mdapp.LoadContexts(root)
	if err != nil {
		panic(err)
	}
	pinned := os.Getenv("CROSSPOINTER_CONTEXT")
	for i, a := range os.Args[1:] {
		if (a == "--context" || a == "-context") && i+2 < len(os.Args) {
			pinned = os.Args[i+2]
		}
	}
	cname, err := cx.Resolve(pinned, cx.NetFor())
	if err != nil {
		fmt.Fprintln(os.Stderr, "crosspointer:", err)
		os.Exit(1)
	}
	dir, err := cx.Dir(cname)
	if err != nil {
		panic(err)
	}
	cfg, err := mdapp.LoadConfig(dir)
	if err != nil {
		panic(err)
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "id":
			id, err := secure.LoadOrCreate(dir, cfg.Name)
			if err != nil {
				fmt.Fprintln(os.Stderr, "crosspointer:", err)
				os.Exit(1)
			}
			fmt.Printf("%s\nname:        %s\nfingerprint: %s\naddresses:   %s\n", mdapp.Banner(), cfg.Name, id.Fingerprint, strings.Join(mdapp.LocalIPs(), ", "))
			return
		case "version", "-version", "--version":
			fmt.Println(mdapp.Banner())
			return
		}
	}
	minimized := cfg.StartMinimized
	background := false
	for _, a := range os.Args[1:] {
		switch a {
		case "--minimized", "-m":
			minimized = true
		case "--background":
			// started at the login: hidden in the tray, sharing at once
			background, minimized = true, true
		}
	}
	if background && !mdapp.HasDisplay() {
		// the session has not handed its display to systemd yet: it tries again
		fmt.Fprintln(os.Stderr, "crosspointer: no graphical session yet")
		os.Exit(mdapp.ExitNoDisplay)
	}
	a := fyneapp.NewWithID("it.guidocauli.crosspointer")
	w := a.NewWindow(mdapp.Banner())
	a.SetIcon(appIcon())
	u := &ui{cfg: cfg, win: w, app: a, seen: map[string]string{}, cx: cx, ctxName: cname, pinned: pinned, quitCh: make(chan struct{})}
	w.SetContent(container.NewBorder(u.ctxHeader(), nil, nil, nil, u.build()))
	u.syncContextUI()
	go u.watchContexts()
	w.Resize(fyne.NewSize(860, 600))
	w.SetOnClosed(func() { u.closeQuit(); u.stop() })
	hasTray := u.setupTray()
	inst.OnShow(u.showWindow)
	firstRun := false
	if tr, err := secure.LoadTrust(dir); err == nil && len(tr.List()) == 0 {
		firstRun = true
		time.AfterFunc(400*time.Millisecond, func() { fyne.Do(u.openWizard) }) // first run: nobody paired yet
	}
	if (cfg.AutoRun || background) && !firstRun {
		a.Lifecycle().SetOnStarted(func() { u.start() })
	}
	if minimized && hasTray && !firstRun {
		a.Run() // the window stays in the tray until «Mostra CrossPointer»
		return
	}
	w.ShowAndRun()
}

// keyboardLabel words the keyboard option for the chosen role.
func (u *ui) keyboardLabel() {
	if strings.HasPrefix(u.role.Selected, "Sorgente") {
		u.keyboard.Text = "Condividi la tastiera con il computer dove si trova il mouse"
	} else {
		u.keyboard.Text = "Accetta la tastiera della sorgente (digita su questo computer)"
	}
	u.keyboard.Refresh()
}

func (u *ui) build() fyne.CanvasObject {
	u.status = widget.NewLabel("Fermo")
	u.peers = newSelText()

	u.role = widget.NewRadioGroup([]string{"Sorgente (ha il mouse)", "Client (riceve il cursore)"}, nil)
	u.role.Required = true // one of the two, always: clicking the chosen one does not clear it
	if u.cfg.Role == mdapp.RoleSource {
		u.role.SetSelected("Sorgente (ha il mouse)")
	} else {
		u.role.SetSelected("Client (riceve il cursore)")
	}
	u.name = widget.NewEntry()
	u.name.SetText(u.cfg.Name)
	u.listen = newPortEntry(mdapp.PortOf(u.cfg.Listen, defConnPort))
	u.sourceAddr = widget.NewEntry()
	u.sourceAddr.SetText(hostOf(u.cfg.SourceAddr))
	u.sourceAddr.SetPlaceHolder("vuoto: cercata sulla rete")
	u.sourcePort = newPortEntry(mdapp.PortOf(u.cfg.SourceAddr, defConnPort))
	u.backend = widget.NewSelect([]string{"auto", "x11", "evdev", "ion", "portal"}, nil)
	u.backend.SetSelected(u.cfg.Backend)
	u.screen = widget.NewEntry()
	u.screen.SetText(u.cfg.Screen)
	u.screen.SetPlaceHolder("es. 1920x1080 (solo Wayland senza adattatore)")
	u.keyboard = widget.NewCheck("", nil)
	u.keyboard.SetChecked(u.cfg.Keyboard)
	u.clipboard = widget.NewCheck("Condividi gli appunti (testo copiato qui, incollato altrove)", nil)
	u.clipboard.SetChecked(u.cfg.Clipboard)
	opt := func(text string, on bool, set func(bool)) *widget.Check {
		c := widget.NewCheck(text, func(v bool) { set(v); _ = u.cfg.Save() })
		c.SetChecked(on)
		return c
	}
	u.optMin = opt("Parti ridotto nell'area di notifica (tray)", u.cfg.StartMinimized, func(v bool) { u.cfg.StartMinimized = v })
	u.optAuto = opt("Avvia la condivisione all'apertura", u.cfg.AutoRun, func(v bool) { u.cfg.AutoRun = v })
	u.optLogin = widget.NewCheck("Avvia CrossPointer in background all'accesso al sistema", nil)
	if as, err := mdapp.GetAutostart(); err == nil {
		u.optLogin.SetChecked(as.Enabled)
	}
	u.optLogin.OnChanged = u.setLoginStart
	u.optDebug = opt("Messaggi di debug nel log (passaggi del cursore), dal prossimo avvio", u.cfg.Debug, func(v bool) { u.cfg.Debug = v })
	u.optNotify = opt("Mostra notifiche sul desktop (collegamenti e errori)", !u.cfg.NoNotify, func(v bool) { u.cfg.NoNotify = !v })
	u.startBtn = widget.NewButton("Avvia", u.toggle)
	u.startBtn.Importance = widget.HighImportance

	u.form = widget.NewForm()
	u.logBox = newSelLog(6)
	copyLog := widget.NewButton("Copia log", func() { u.win.Clipboard().SetContent(u.logBox.want) })
	u.reachLabel = newSelText()
	u.checkBtn = widget.NewButton("Verifica connessione", func() {
		addr, err := joinAddr(u.sourceAddr, u.sourcePort)
		if err != nil {
			u.reachLabel.SetText(err.Error())
			return
		}
		u.checkReach(addr, defConnPort, u.reachLabel)
	})
	u.findBtn = widget.NewButton("Cerca...", func() {
		u.findSources(func(f discover.Found) {
			u.sourceAddr.SetText(f.IP)
			u.sourcePort.SetText(strconv.Itoa(f.Port))
		})
	})
	u.role.OnChanged = func(string) { u.roleChanged() }
	u.roleChanged()

	advanced := widget.NewForm(
		widget.NewFormItem("Backend di input", u.backend),
		widget.NewFormItem("Dimensione schermo", u.screen),
		widget.NewFormItem("All'avvio", container.NewVBox(u.optLogin, u.optMin, u.optAuto)),
		widget.NewFormItem("Notifiche", u.optNotify),
		widget.NewFormItem("Debug", u.optDebug),
	)
	optBtn := widget.NewButton("Opzioni avanzate...", func() {
		d := dialog.NewCustom("Opzioni avanzate", "Chiudi", advanced, u.win)
		d.Resize(fyne.NewSize(560, advanced.MinSize().Height+90))
		d.Show()
	})
	guideText := "1. Scheda «Computer», «Aggiungi un computer»: associa i computer (la sorgente «Accetta un nuovo client», il client «Chiede l'ingresso»).\n" +
		"2. Sul computer con il mouse scegli «Sorgente» e premi «Avvia».\n" +
		"3. Sugli altri scegli «Client», scrivi l'indirizzo della sorgente e premi «Avvia».\n" +
		"4. Scheda «Disposizione»: trascina i computer come sono sulla scrivania."
	helpBtn := widget.NewButton("Come si usa", func() { dialog.ShowInformation("Come si usa", guideText, u.win) })
	wizBtn := widget.NewButton("Configurazione guidata...", u.openWizard)

	u.status.TextStyle = fyne.TextStyle{Bold: true}
	top := container.NewVBox(
		container.NewBorder(nil, nil, container.NewHBox(u.startBtn, u.status), container.NewHBox(wizBtn, copyLog)),
		u.peers, widget.NewSeparator(), u.form, u.reachLabel,
		container.NewHBox(widget.NewButton("Aggiungi un computer...", u.showAddComputer), optBtn, helpBtn), widget.NewSeparator())
	statusTab := container.NewVScroll(container.NewBorder(top, nil, nil, nil, u.logBox))

	u.lv = newLayoutView()
	u.lv.SetLayout(&u.cfg.Layout, u.cfg.NodeID)
	u.lv.OnChange = u.layoutEdited
	u.layoutNote = widget.NewLabel("Trascina un computer accanto a un altro: il cursore passa dai bordi che si toccano.")
	layoutTab := container.NewBorder(u.layoutNote, nil, nil, nil, u.lv)

	u.pairAddr = widget.NewEntry()
	u.pairAddr.SetPlaceHolder("indirizzo IP della sorgente, es. 192.168.1.20")
	if h := hostOf(u.cfg.SourceAddr); h != "" {
		u.pairAddr.SetText(h) // the source this client already points to
	}
	u.pairPort = newPortEntry(mdapp.PortOf(u.cfg.PairAddr, defPairPort))
	u.pairStatus = newSelText()
	pairTab := u.buildPairTab()

	u.tabs = container.NewAppTabs(
		container.NewTabItem("Stato", statusTab),
		container.NewTabItem("Disposizione", layoutTab),
		container.NewTabItem("Computer", pairTab),
	)
	return u.tabs
}

// ---- run / stop ----------------------------------------------------------

func (u *ui) toggle() {
	u.mu.Lock()
	running := u.cancel != nil
	u.mu.Unlock()
	if running {
		u.stop()
		return
	}
	u.start()
}

func (u *ui) start() {
	u.cfg.Name = strings.TrimSpace(u.name.Text)
	if strings.HasPrefix(u.role.Selected, "Sorgente") {
		l, err := listenAddr(u.cfg.Listen, u.listen.Text)
		if err != nil {
			dialog.ShowError(err, u.win)
			return
		}
		u.cfg.Listen = l
	} else if strings.TrimSpace(u.sourceAddr.Text) == "" {
		u.cfg.SourceAddr = "" // the client looks for its source on the network
	} else {
		a, err := joinAddr(u.sourceAddr, u.sourcePort)
		if err != nil {
			dialog.ShowError(fmt.Errorf("indirizzo della sorgente: %w", err), u.win)
			return
		}
		if a != u.cfg.SourceAddr {
			u.cfg.SourceID, u.cfg.SourceIDAddr = "", "" // another source: bind to it
		}
		u.cfg.SourceAddr = a
	}
	u.cfg.Backend = u.backend.Selected
	u.cfg.Screen = strings.TrimSpace(u.screen.Text)
	u.cfg.Keyboard = u.keyboard.Checked
	u.cfg.Clipboard = u.clipboard.Checked
	if strings.HasPrefix(u.role.Selected, "Sorgente") {
		u.cfg.Role = mdapp.RoleSource
	} else {
		u.cfg.Role = mdapp.RoleClient
	}
	if _, err := u.cfg.ScreenMonitors(); err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	if err := u.cfg.Save(); err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	u.mu.Lock()
	u.cancel, u.done = cancel, done
	u.mu.Unlock()
	u.startBtn.SetText("Ferma")
	u.updateTray(true)
	u.setStatus("Avvio...")
	go func() {
		defer close(done)
		err := mdapp.Run(ctx, u.cfg, mdapp.Callbacks{
			Logf:     u.logf,
			OnChange: u.refresh,
			OnSourceAddr: func(addr string) {
				fyne.Do(func() { // keep the fields in line: the next Avvia must not restore the old address
					u.sourceAddr.SetText(hostOf(addr))
					u.sourcePort.SetText(mdapp.PortOf(addr, defConnPort))
				})
			},
			OnState: func(connected, active bool) {
				if was := u.conn.Swap(connected); was != connected {
					if connected {
						u.notify("CrossPointer", "Collegato alla sorgente")
					} else {
						u.notify("CrossPointer", "Collegamento alla sorgente perso: nuovo tentativo in corso")
					}
				}
				switch {
				case active:
					u.setStatus("Il cursore è su questo computer")
				case connected:
					u.setStatus("Collegato alla sorgente")
				default:
					u.setStatus("Non collegato, nuovo tentativo in corso")
				}
			},
		}, func(rt *mdapp.Runtime) {
			u.mu.Lock()
			u.rt = rt
			u.mu.Unlock()
			if rt.Source != nil {
				u.setStatus("In ascolto")
			}
			u.refresh()
		})
		u.mu.Lock()
		u.cancel, u.rt = nil, nil
		u.mu.Unlock()
		u.updateTray(false)
		if err != nil {
			u.notify("CrossPointer: errore", err.Error())
		}
		fyne.Do(func() {
			u.startBtn.SetText("Avvia")
			if err != nil {
				u.status.SetText("Errore")
				dialog.ShowError(err, u.win)
			} else {
				u.status.SetText("Fermo")
			}
			u.peers.SetText("")
			u.lv.SetOnline(nil)
		})
		u.reloadTrust()
	}()
}

func (u *ui) stop() {
	u.mu.Lock()
	cancel, done := u.cancel, u.done
	u.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

func (u *ui) setStatus(s string) { fyne.Do(func() { u.status.SetText(s) }) }

func (u *ui) logf(format string, args ...any) {
	line := time.Now().Format("15:04:05 ") + fmt.Sprintf(format, args...)
	u.mu.Lock()
	u.log = append(u.log, line)
	if len(u.log) > 300 {
		u.log = u.log[len(u.log)-300:]
	}
	text := strings.Join(u.log, "\n")
	u.mu.Unlock()
	fyne.Do(func() { u.logBox.SetText(text) })
}

// refresh redraws peers and layout from the running Source.
func (u *ui) refresh() {
	u.mu.Lock()
	rt := u.rt
	u.mu.Unlock()
	if rt == nil || rt.Source == nil {
		return
	}
	l := rt.Source.Layout()
	var names []string
	peers := rt.Source.Peers()
	online := map[string]bool{}
	for _, p := range peers {
		names = append(names, p.Name)
		online[p.ID] = true
	}
	u.notifyPeers(peers)
	owner := rt.Source.Owner()
	ownerName := owner
	if n := l.Node(owner); n != nil {
		ownerName = n.Name
	}
	text := "Computer collegati: " + strings.Join(names, ", ")
	if len(names) == 0 {
		text = "Nessun computer collegato"
	}
	text += "  |  cursore su: " + ownerName
	fyne.Do(func() {
		u.peers.SetText(text)
		u.lv.SetLayout(l, u.cfg.NodeID)
		u.lv.SetOnline(online)
	})
	u.reloadTrust()
}

// layoutEdited applies a layout the user arranged by dragging.
func (u *ui) layoutEdited(l *geom.Layout) {
	u.mu.Lock()
	rt := u.rt
	u.mu.Unlock()
	if rt != nil && rt.Source != nil {
		if err := rt.Source.SetLayout(l); err != nil {
			dialog.ShowError(err, u.win)
		}
		return
	}
	u.cfg.SetLayout(l)
	_ = u.cfg.Save()
}

// ---- computers (enrollment) ----------------------------------------------

// monSummary describes a list of monitors in one line.
func monSummary(ms []geom.Monitor) string {
	if len(ms) == 0 {
		return "schermi non ancora rilevati"
	}
	var parts []string
	for _, m := range ms {
		parts = append(parts, fmt.Sprintf("%d×%d", m.Rect.W, m.Rect.H))
	}
	noun := "schermo"
	if len(ms) > 1 {
		noun = "schermi"
	}
	return fmt.Sprintf("%d %s: %s", len(ms), noun, strings.Join(parts, " + "))
}

func (u *ui) buildPairTab() fyne.CanvasObject {
	// this computer
	u.selfInfo = newSelText()
	detect := widget.NewButton("Rileva schermi", u.detectLocal)
	u.selfNet = newSelText()
	u.selfNet.TextStyle = fyne.TextStyle{Monospace: true}
	copyFP := widget.NewButton("Copia impronta", func() {
		if id, err := secure.LoadOrCreate(u.cfg.Dir(), u.cfg.Name); err == nil {
			u.win.Clipboard().SetContent(id.Fingerprint)
		}
	})
	selfBox := container.NewVBox(u.selfInfo, u.selfNet, container.NewHBox(detect, copyFP))
	u.showSelfNet()

	// enrollment
	u.listenBtn = widget.NewButton("Accetta un nuovo client", func() { u.pair(true) })
	u.listenBtn.Importance = widget.HighImportance
	u.connectBtn = widget.NewButton("Chiedi l'ingresso alla sorgente", func() { u.pair(false) })
	u.connectBtn.Importance = widget.HighImportance
	u.pairHelpSrc = widget.NewLabel("Solo la sorgente ammette nuovi computer nel gruppo.\n" +
		"1. Premi «Accetta un nuovo client»: compare l'indirizzo di questo computer.\n" +
		"2. Sul client, scheda «Computer» › «Aggiungi un computer», scrivi quell'indirizzo e premi «Chiedi l'ingresso alla sorgente».\n" +
		"3. Su entrambi compare un codice: se è lo stesso, conferma.\n" +
		"La porta di associazione (24801 se non la cambi) dev'essere raggiungibile (firewall).")
	u.pairHelpSrc.Wrapping = fyne.TextWrapWord
	u.pairHelpCli = widget.NewLabel("Solo la sorgente ammette nuovi computer nel gruppo.\n" +
		"1. Sulla sorgente premi «Accetta un nuovo client».\n" +
		"2. Qui scrivi l'indirizzo della sorgente (o usa «Cerca la sorgente...») e premi «Chiedi l'ingresso alla sorgente».\n" +
		"3. Su entrambi compare un codice: se è lo stesso, conferma.")
	u.pairHelpCli.Wrapping = fyne.TextWrapWord
	u.pairReach = newSelText()
	reachBtn := widget.NewButton("Verifica raggiungibilità", func() {
		a, err := joinAddr(u.pairAddr, u.pairPort)
		if err != nil {
			u.pairReach.SetText(err.Error())
			return
		}
		u.checkReach(a, defPairPort, u.pairReach)
	})
	u.pairListenPort = newPortEntry(mdapp.PortOf(u.cfg.PairAddr, defPairPort))
	u.pairStop = widget.NewButton("Annulla", func() {
		u.mu.Lock()
		c := u.pairCancel
		u.mu.Unlock()
		if c != nil {
			c()
		}
	})
	u.pairStop.Hide()
	findPair := widget.NewButton("Cerca la sorgente...", func() {
		u.findSources(func(f discover.Found) {
			u.pairAddr.SetText(f.IP)
			u.pairPort.SetText(strconv.Itoa(f.PairPort))
		})
	})
	u.pairCliRow = container.NewVBox(hostPortRow(u.pairAddr, u.pairPort), container.NewHBox(u.connectBtn, findPair, reachBtn), u.pairReach)
	u.addArea = container.NewVBox()
	u.refreshAddTab()
	addBox := u.addArea

	u.trustList = widget.NewList(
		func() int { return len(u.hosts) },
		func() fyne.CanvasObject {
			title := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			return container.NewBorder(nil, nil, nil, widget.NewButton("Rimuovi", nil),
				container.NewVBox(title, widget.NewLabel("")))
		},
		func(i widget.ListItemID, o fyne.CanvasObject) {
			if i >= len(u.hosts) {
				return
			}
			h := u.hosts[i]
			c := o.(*fyne.Container)
			lines := c.Objects[0].(*fyne.Container)
			state := "non collegato"
			if h.Online {
				state = "collegato"
			}
			lines.Objects[0].(*widget.Label).SetText(fmt.Sprintf("%s  ·  %s", h.Name, state))
			detail := monSummary(h.Monitors) + "  ·  impronta " + secure.Short(h.FP)
			if !h.LastSeen.IsZero() && !h.Online {
				detail += "  ·  visto " + h.LastSeen.Local().Format("02/01/2006 15:04")
			}
			lines.Objects[1].(*widget.Label).SetText(detail)
			c.Objects[1].(*widget.Button).OnTapped = func() { u.removeHost(h) }
		})
	u.reloadTrust()
	u.detectLocal()
	addMore := widget.NewButton("Aggiungi un computer...", u.showAddComputer)
	known := container.NewBorder(
		container.NewBorder(nil, nil, widget.NewLabelWithStyle("Computer associati", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), addMore),
		nil, nil, nil, u.trustList)
	u.compTabs = container.NewAppTabs(
		container.NewTabItem("Associati", known),
		container.NewTabItem("Aggiungi un computer", container.NewVScroll(addBox)),
		container.NewTabItem("Questo computer", container.NewVScroll(selfBox)))
	return u.compTabs
}

// detectLocal reads this computer's screens (in the background) and shows them.
func (u *ui) detectLocal() {
	u.selfInfo.SetText("Rilevamento degli schermi...")
	go func() {
		ms, be, err := u.cfg.DetectLocalMonitors()
		fyne.Do(func() {
			if err != nil {
				u.selfInfo.SetText("Schermi non rilevabili: " + err.Error())
				return
			}
			u.selfInfo.SetText(fmt.Sprintf("%s  ·  %s  ·  adattatore: %s", u.cfg.Name, monSummary(ms), be))
		})
	}()
}

func (u *ui) removeHost(h mdapp.HostView) {
	dialog.ShowConfirm("Rimuovere "+h.Name+"?",
		"Il computer non potrà più collegarsi e sparisce dalla disposizione.", func(ok bool) {
			if !ok {
				return
			}
			tr, err := secure.LoadTrust(u.cfg.Dir())
			if err != nil {
				dialog.ShowError(err, u.win)
				return
			}
			if err := tr.Remove(h.FP); err != nil {
				dialog.ShowError(err, u.win)
				return
			}
			u.mu.Lock()
			rt := u.rt
			u.mu.Unlock()
			if rt != nil && rt.Source != nil {
				l := rt.Source.Layout()
				if h.NodeID != "" {
					nodes := l.Nodes[:0]
					for _, n := range l.Nodes {
						if n.ID != h.NodeID {
							nodes = append(nodes, n)
						}
					}
					l.Nodes = nodes
					_ = rt.Source.SetLayout(l)
					rt.Source.Kick(h.NodeID)
				}
			}
			id := u.cfg.ForgetHost(h.FP)
			if rt == nil || rt.Source == nil {
				if id != "" {
					u.cfg.DropNode(id)
				}
				_ = u.cfg.Save()
				u.lv.SetLayout(&u.cfg.Layout, u.cfg.NodeID)
			}
			u.reloadTrust()
			u.refresh()
		}, u.win)
}

// onlineIDs returns the ids of the connected computers.
func (u *ui) onlineIDs() map[string]bool {
	u.mu.Lock()
	rt := u.rt
	u.mu.Unlock()
	on := map[string]bool{}
	if rt != nil && rt.Source != nil {
		for _, p := range rt.Source.Peers() {
			on[p.ID] = true
		}
	}
	return on
}

func (u *ui) reloadTrust() {
	tr, err := secure.LoadTrust(u.cfg.Dir())
	if err != nil {
		return
	}
	hosts := u.cfg.Enrolled(tr, u.onlineIDs())
	fyne.Do(func() {
		u.hosts = hosts
		u.trustList.Refresh()
	})
}

func (u *ui) pair(listen bool) {
	u.mu.Lock()
	busy := u.pairCancel != nil
	u.mu.Unlock()
	if busy {
		return // one pairing at a time
	}
	var addr string
	if listen {
		l, err := listenAddr(u.cfg.PairAddr, u.pairListenPort.Text)
		if err != nil {
			dialog.ShowError(err, u.win)
			return
		}
		u.cfg.PairAddr = l
	} else {
		a, err := joinAddr(u.pairAddr, u.pairPort)
		if err != nil {
			dialog.ShowInformation("Associazione", "Indirizzo della sorgente: "+err.Error(), u.win)
			return
		}
		addr = a
	}
	u.cfg.Name = strings.TrimSpace(u.name.Text)
	_ = u.cfg.Save()
	id, err := secure.LoadOrCreate(u.cfg.Dir(), u.cfg.Name)
	if err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	tr, err := secure.LoadTrust(u.cfg.Dir())
	if err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	if listen {
		var ips []string
		for _, ip := range mdapp.LocalIPs() {
			ips = append(ips, ip+":"+mdapp.PortOf(u.cfg.PairAddr, "24801"))
		}
		u.pairStatus.SetText("In attesa di un client. Sul client scrivi uno di questi indirizzi: " + strings.Join(ips, "  oppure  "))
	} else {
		u.pairStatus.SetText("Connessione alla sorgente " + addr + " ...")
	}
	confirm := u.confirmPair
	if confirm == nil {
		confirm = u.askCode
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	u.mu.Lock()
	u.pairCancel = cancel
	u.mu.Unlock()
	u.pairBusy(true)
	go func() {
		defer func() {
			cancel()
			u.mu.Lock()
			u.pairCancel = nil
			u.mu.Unlock()
			fyne.Do(func() { u.pairBusy(false) })
		}()
		var name string
		var err error
		if listen {
			name, err = secure.PairListen(ctx, u.cfg.PairAddr, id, tr, u.cfg.Name, confirm)
		} else {
			name, err = secure.PairDial(ctx, addr, id, tr, u.cfg.Name, confirm)
		}
		fyne.Do(func() {
			if err != nil {
				msg := err.Error()
				if ctx.Err() == context.Canceled {
					u.pairStatus.SetText("Associazione annullata.")
					return
				}
				if !listen {
					msg = mdapp.ExplainDial(err, addr)
				} else if strings.Contains(msg, "address already in use") {
					msg = "La porta " + mdapp.PortOf(u.cfg.PairAddr, "24801") + " è già in uso (un'altra associazione in corso?)."
				}
				u.pairStatus.SetText("Associazione non riuscita: " + msg)
				return
			}
			u.pairStatus.SetText("Associato con " + name)
		})
		u.reloadTrust()
	}()
}

// showSelfNet shows what the other computers need to reach this one.
func (u *ui) showSelfNet() {
	fp := "-"
	if id, err := secure.LoadOrCreate(u.cfg.Dir(), u.cfg.Name); err == nil {
		fp = id.Fingerprint
	}
	ips := strings.Join(mdapp.LocalIPs(), ", ")
	if ips == "" {
		ips = "nessuna rete trovata"
	}
	u.selfNet.SetText(fmt.Sprintf("Indirizzi:  %s\nPorte:      associazione TCP %s, collegamento TCP %s\nImpronta:   %s\nCartella:   %s",
		ips, mdapp.PortOf(u.cfg.PairAddr, "24801"), mdapp.PortOf(u.cfg.Listen, "24800"), fp, u.cfg.Dir()))
}

// checkReach tests the TCP connection to addr in the background and shows why it fails.
func (u *ui) checkReach(addr, defPort string, out *selText) {
	out.SetText("Verifica in corso...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		r := mdapp.CheckReach(ctx, addr, defPort)
		fyne.Do(func() { out.SetText(r.Message) })
	}()
}

// isConnected tells whether the client is connected to its source.
func (u *ui) isConnected() bool { return u.conn.Load() }

// lastLog returns the last n lines of the log.
func (u *ui) lastLog(n int) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	l := u.log
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

// lastDisconnect returns the reason of the latest "disconnected from" log line.
func (u *ui) lastDisconnect() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	for i := len(u.log) - 1; i >= 0; i-- {
		if _, after, ok := strings.Cut(u.log[i], "disconnected from "); ok {
			return after
		}
	}
	return ""
}

// notifyPeers tells the user when a computer joins or leaves the source.
func (u *ui) notifyPeers(peers []engine.PeerInfo) {
	now := map[string]string{}
	for _, p := range peers {
		now[p.ID] = p.Name
	}
	u.mu.Lock()
	old := u.seen
	u.seen = now
	u.mu.Unlock()
	for id, name := range now {
		if _, ok := old[id]; !ok {
			u.notify("CrossPointer", name+" collegato")
		}
	}
	for id, name := range old {
		if _, ok := now[id]; !ok {
			u.notify("CrossPointer", name+" scollegato")
		}
	}
}

// roleChanged shows only the settings of the chosen role.
func (u *ui) roleChanged() {
	src := strings.HasPrefix(u.role.Selected, "Sorgente")
	items := []*widget.FormItem{
		widget.NewFormItem("Ruolo", u.role),
		widget.NewFormItem("Nome del computer", u.name),
	}
	if src {
		items = append(items, widget.NewFormItem("Porta di ascolto", fixedWidth(u.listen, 90)))
	} else {
		items = append(items, widget.NewFormItem("Sorgente", container.NewBorder(nil, nil, nil, container.NewHBox(u.findBtn, u.checkBtn), hostPortRow(u.sourceAddr, u.sourcePort))))
	}
	items = append(items, widget.NewFormItem("Tastiera", u.keyboard))
	items = append(items, widget.NewFormItem("Appunti", u.clipboard))
	u.form.Items = items
	u.form.Refresh()
	u.refreshAddTab()
	u.keyboardLabel()
	if u.reachLabel != nil {
		u.reachLabel.SetText("")
	}
}

// refreshAddTab shows the pairing action of the chosen role: the source admits
// clients, a client asks the source to admit it.
func (u *ui) refreshAddTab() {
	if u.addArea == nil {
		return
	}
	if strings.HasPrefix(u.role.Selected, "Sorgente") {
		u.addArea.Objects = []fyne.CanvasObject{u.pairHelpSrc,
			container.NewHBox(u.listenBtn, widget.NewLabel("porta"), fixedWidth(u.pairListenPort, 90), u.pairStop), u.pairStatus}
	} else {
		u.addArea.Objects = []fyne.CanvasObject{u.pairHelpCli, u.pairCliRow, u.pairStop, u.pairStatus}
	}
	u.addArea.Refresh()
}

// showFatal shows an error in a window of its own and waits for it to be closed
// (the program has not started: there is no main window yet).
func showFatal(err error) {
	a := fyneapp.NewWithID("io.github.guidocauli.crosspointer.error")
	w := a.NewWindow("CrossPointer")
	msg := widget.NewLabel(err.Error())
	msg.Wrapping = fyne.TextWrapWord
	w.SetContent(container.NewBorder(nil, container.NewCenter(widget.NewButton("Chiudi", a.Quit)), nil, nil, msg))
	w.Resize(fyne.NewSize(520, 180))
	w.ShowAndRun()
}

// setLoginStart adds or removes the start at the login: this program, hidden
// in the tray, with the sharing started (--background).
func (u *ui) setLoginStart(on bool) {
	var cmd []string
	if on {
		exe, err := os.Executable()
		if err == nil {
			exe, err = filepath.EvalSymlinks(exe)
		}
		if err != nil {
			dialog.ShowError(err, u.win)
			return
		}
		cmd = []string{exe, "--background"}
	}
	if err := mdapp.SetAutostart(on, cmd); err != nil {
		dialog.ShowError(fmt.Errorf("avvio all'accesso: %w", err), u.win)
		u.optLogin.OnChanged = nil
		u.optLogin.SetChecked(!on)
		u.optLogin.OnChanged = u.setLoginStart
		return
	}
	if on {
		u.logf("start at login: on (%s)", strings.Join(cmd, " "))
	} else {
		u.logf("start at login: off")
	}
}

// showAddComputer opens the page that admits (source) or joins (client) a computer.
func (u *ui) showAddComputer() {
	u.showWindow()
	fyne.Do(func() {
		if u.tabs != nil {
			u.tabs.SelectIndex(2)
		}
		if u.compTabs != nil {
			u.compTabs.SelectIndex(1)
		}
	})
}

// pairBusy shows the pairing in progress: the start buttons wait, Annulla appears.
func (u *ui) pairBusy(on bool) {
	if on {
		u.listenBtn.Disable()
		u.connectBtn.Disable()
		u.pairStop.Show()
	} else {
		u.listenBtn.Enable()
		u.connectBtn.Enable()
		u.pairStop.Hide()
	}
}

// askCode shows the pairing code and asks whether the other computer shows the same.
func (u *ui) askCode(code, fp string) bool {
	ans := make(chan bool, 1)
	fyne.Do(func() {
		d := dialog.NewConfirm("Codice di associazione: "+code,
			"Lo stesso codice è mostrato sull'altro computer?\nImpronta: "+secure.Short(fp),
			func(ok bool) { ans <- ok }, u.win)
		d.SetConfirmText("Sì, è lo stesso")
		d.SetDismissText("No")
		d.Show()
	})
	return <-ans
}
