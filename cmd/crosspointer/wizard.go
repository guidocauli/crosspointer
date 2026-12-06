package main

// Connection wizard of CrossPointer (Guido Cauli <guido.cauli@gmail.com>): a short,
// linear path that takes a computer from nothing to "connected", for the
// computer that has the mouse (source) and for the ones that receive it (client).

import (
	"context"
	"fmt"
	"github.com/guidocauli/crosspointer/internal/discover"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	mdapp "github.com/guidocauli/crosspointer/internal/app"
	"github.com/guidocauli/crosspointer/internal/secure"
)

const (
	roleSrcText = "Questo computer ha il mouse (Sorgente)"
	roleCliText = "Questo computer riceve il cursore (Client)"
)

type wpage struct {
	title string
	build func() fyne.CanvasObject
	enter func() // called every time the page is shown
}

type wizard struct {
	u   *ui
	win fyne.Window

	role  string
	pages []*wpage
	idx   int

	head, step *widget.Label
	holder     *fyne.Container
	back, next *widget.Button
	cancelBtn  *widget.Button

	cached map[*wpage]fyne.CanvasObject

	name     *widget.Entry
	roleSel  *widget.RadioGroup
	screen   *widget.Entry
	backend  *widget.Select
	keyboard *widget.Check
	checks   *selText
	srcHost  *widget.Entry
	srcPort  *widget.Entry
	pairMsg  *selText
	runMsg   *selText
	pairBusy bool

	mu       sync.Mutex
	cancelOp context.CancelFunc // pairing or run watcher in progress
	closed   bool
}

func (u *ui) openWizard() {
	if u.wiz != nil {
		u.wiz.win.RequestFocus()
		return
	}
	w := &wizard{u: u, cached: map[*wpage]fyne.CanvasObject{}}
	u.wiz = w
	w.win = u.app.NewWindow("Configurazione guidata - " + mdapp.Name)
	w.win.Resize(fyne.NewSize(720, 560))
	w.win.SetOnClosed(func() {
		w.stopOp()
		u.wiz = nil
	})
	w.head = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	w.step = widget.NewLabel("")
	w.holder = container.NewStack()
	w.back = widget.NewButton("Indietro", func() { w.go2(w.idx - 1) })
	w.next = widget.NewButton("Avanti", w.onNext)
	w.next.Importance = widget.HighImportance
	w.cancelBtn = widget.NewButton("Annulla", func() { w.win.Close() })
	w.role = u.cfg.Role
	w.pages = []*wpage{w.pageRole()}
	w.win.SetContent(container.NewBorder(
		container.NewVBox(container.NewHBox(w.head, widget.NewLabel("·"), w.step), widget.NewSeparator()),
		container.NewVBox(widget.NewSeparator(), container.NewBorder(nil, nil, w.cancelBtn, container.NewHBox(w.back, w.next), nil)),
		nil, nil, container.NewVScroll(w.holder)))
	w.go2(0)
	w.win.Show()
}

// ---- navigation ----------------------------------------------------------

func (w *wizard) go2(i int) {
	if i < 0 || i >= len(w.pages) {
		return
	}
	w.stopOp()
	w.idx = i
	p := w.pages[i]
	obj, ok := w.cached[p]
	if !ok {
		obj = p.build()
		w.cached[p] = obj
	}
	w.holder.Objects = []fyne.CanvasObject{obj}
	w.holder.Refresh()
	w.head.SetText(p.title)
	total := len(w.pages)
	if total < 4 {
		total = 4 // the full path (role, checks, pairing, start) is known after page 1
	}
	w.step.SetText(fmt.Sprintf("passo %d di %d", i+1, total))
	if i == 0 {
		w.back.Disable()
	} else {
		w.back.Enable()
	}
	if i == len(w.pages)-1 && len(w.pages) > 1 {
		w.next.SetText("Fine")
	} else {
		w.next.SetText("Avanti")
	}
	w.next.Enable()
	if p.enter != nil {
		p.enter()
	}
}

func (w *wizard) setNext(on bool) {
	fyne.Do(func() {
		if on {
			w.next.Enable()
		} else {
			w.next.Disable()
		}
	})
}

func (w *wizard) onNext() {
	if w.idx == len(w.pages)-1 && len(w.pages) > 1 {
		w.win.Close()
		w.u.refresh()
		return
	}
	if w.idx == 0 && !w.leaveRole() {
		return
	}
	w.go2(w.idx + 1)
}

func (w *wizard) stopOp() {
	w.mu.Lock()
	c := w.cancelOp
	w.cancelOp = nil
	w.mu.Unlock()
	if c != nil {
		c()
	}
}

func (w *wizard) newOp() context.Context {
	w.stopOp()
	ctx, cancel := context.WithCancel(context.Background())
	w.mu.Lock()
	w.cancelOp = cancel
	w.mu.Unlock()
	return ctx
}

// ---- page 1: role and name -------------------------------------------------

func (w *wizard) pageRole() *wpage {
	return &wpage{title: "Che cosa fa questo computer?", build: func() fyne.CanvasObject {
		w.roleSel = widget.NewRadioGroup([]string{roleSrcText, roleCliText}, nil)
		w.roleSel.Required = true
		if w.u.cfg.Role == mdapp.RoleSource {
			w.roleSel.SetSelected(roleSrcText)
		} else {
			w.roleSel.SetSelected(roleCliText)
		}
		w.name = widget.NewEntry()
		w.name.SetText(w.u.cfg.Name)
		info := newSelText()
		info.SetText("Un solo computer ha il mouse fisico: è la Sorgente. Gli altri sono Client e ne ricevono il cursore quando lo si spinge oltre il bordo dello schermo.\n" +
			"Esegui questa procedura su ogni computer: prima sulla Sorgente, poi sui Client.")
		return container.NewVBox(info, w.roleSel, widget.NewLabel("Nome di questo computer (lo vedono gli altri):"), w.name)
	}}
}

func (w *wizard) leaveRole() bool {
	name := strings.TrimSpace(w.name.Text)
	if name == "" {
		dialog.ShowInformation("Nome mancante", "Scrivi un nome per questo computer.", w.win)
		return false
	}
	role := mdapp.RoleClient
	if w.roleSel.Selected == roleSrcText {
		role = mdapp.RoleSource
	}
	w.u.stop() // a running service would keep the ports busy
	w.u.cfg.Name, w.u.cfg.Role = name, role
	w.role = role
	pages := []*wpage{w.pages[0], w.pageChecks()}
	if role == mdapp.RoleSource {
		pages = append(pages, w.pagePairSource())
	} else {
		pages = append(pages, w.pageSourceAddr())
	}
	pages = append(pages, w.pageRun())
	w.pages = pages
	return true
}

// ---- page 2: checks ------------------------------------------------------

func (w *wizard) pageChecks() *wpage {
	return &wpage{title: "Controlli di questo computer", build: func() fyne.CanvasObject {
		w.checks = newSelText()
		w.screen = widget.NewEntry()
		w.screen.SetPlaceHolder("es. 1920x1080 (solo se non viene rilevata)")
		w.screen.SetText(w.u.cfg.Screen)
		w.backend = widget.NewSelect([]string{"auto", "x11", "evdev", "ion", "portal"}, nil)
		w.backend.SetSelected(w.u.cfg.Backend)
		w.keyboard = widget.NewCheck("", nil)
		w.keyboard.SetChecked(w.u.cfg.Keyboard)
		if w.role == mdapp.RoleSource {
			w.keyboard.Text = "Condividi anche la tastiera: i tasti vanno al computer dove si trova il mouse"
		} else {
			w.keyboard.Text = "Accetta anche la tastiera della sorgente (potrà digitare su questo computer)"
		}
		again := widget.NewButton("Ripeti i controlli", func() { w.runChecks() })
		adv := widget.NewAccordion(widget.NewAccordionItem("Impostazioni avanzate",
			container.NewVBox(widget.NewLabel("Backend di input"), w.backend, widget.NewLabel("Dimensione schermo"), w.screen)))
		return container.NewVBox(w.checks, again, w.keyboard, adv)
	}, enter: func() { w.runChecks() }}
}

func (w *wizard) runChecks() {
	w.setNext(false)
	w.checks.SetText("Controllo in corso...")
	w.u.cfg.Screen = strings.TrimSpace(w.screen.Text)
	w.u.cfg.Backend = w.backend.Selected
	w.u.cfg.Keyboard = w.keyboard.Checked
	cfg, role := w.u.cfg, w.role
	go func() {
		cs := mdapp.Preflight(cfg, role, mdapp.DefaultEnv())
		var b strings.Builder
		for _, c := range cs {
			mark := "✓"
			if !c.OK {
				mark = "✗"
			}
			fmt.Fprintf(&b, "%s %s — %s\n", mark, c.Name, c.Detail)
			if !c.OK && c.Hint != "" {
				fmt.Fprintf(&b, "    → %s\n", c.Hint)
			}
		}
		blocked := mdapp.Blocked(cs)
		if blocked {
			b.WriteString("\nRisolvi i punti segnati con ✗ (o cambia le impostazioni avanzate) e ripeti i controlli.")
		} else {
			b.WriteString("\nTutto a posto.")
		}
		fyne.Do(func() { w.checks.SetText(strings.TrimRight(b.String(), "\n")) })
		w.setNext(!blocked)
	}()
}

// ---- page 3 (source): pair the clients ---------------------------------------

func (w *wizard) pagePairSource() *wpage {
	return &wpage{title: "Associa i computer che riceveranno il cursore", build: func() fyne.CanvasObject {
		w.pairMsg = newSelText()
		info := newSelText()
		info.SetText("Per ogni Client: premi «Attendi un computer», poi sul Client (con questa stessa procedura) scrivi l'indirizzo che compare qui sotto. " +
			"Su entrambi i computer compare lo stesso codice: se coincide, conferma.")
		wait := widget.NewButton("Attendi un computer", func() { w.pairListen() })
		stop := widget.NewButton("Annulla attesa", func() {
			w.stopOp()
			w.pairMsg.SetText("Attesa annullata.")
		})
		return container.NewVBox(info, container.NewHBox(wait, stop), w.pairMsg)
	}, enter: func() {
		n := w.trustedCount()
		if n > 0 {
			w.pairMsg.SetText(fmt.Sprintf("Computer già associati: %d. Puoi aggiungerne un altro o proseguire.", n))
		} else {
			w.pairMsg.SetText("Nessun computer associato.")
		}
		w.setNext(n > 0)
	}}
}

func (w *wizard) trustedCount() int {
	tr, err := secure.LoadTrust(w.u.cfg.Dir())
	if err != nil {
		return 0
	}
	return len(tr.List())
}

func (w *wizard) confirmCode(code, fp string) bool {
	ans := make(chan bool, 1)
	fyne.Do(func() {
		d := dialog.NewConfirm("Codice: "+code,
			"Sull'altro computer compare lo stesso codice?\n\nImpronta dell'altro computer: "+secure.Short(fp),
			func(ok bool) { ans <- ok }, w.win)
		d.SetConfirmText("Sì, è lo stesso")
		d.SetDismissText("No")
		d.Show()
	})
	select {
	case ok := <-ans:
		return ok
	case <-time.After(5 * time.Minute):
		return false
	}
}

func (w *wizard) pairListen() {
	cfg := w.u.cfg
	ctx := w.newOp()
	w.pairMsg.SetText("In attesa. Sul Client scrivi l'indirizzo IP di questo computer:\n  " + strings.Join(mdapp.LocalIPs(), "\n  "))
	w.setNext(false)
	go func() {
		id, err := secure.LoadOrCreate(cfg.Dir(), cfg.Name)
		var tr *secure.Trust
		if err == nil {
			tr, err = secure.LoadTrust(cfg.Dir())
		}
		var name string
		if err == nil {
			name, err = secure.PairListen(ctx, cfg.PairAddr, id, tr, cfg.Name, w.confirmCode)
		}
		if ctx.Err() != nil {
			return
		}
		fyne.Do(func() {
			if err != nil {
				w.pairMsg.SetText("Associazione non riuscita: " + err.Error() + "\nPuoi riprovare con «Attendi un computer».")
			} else {
				w.pairMsg.SetText(fmt.Sprintf("Associato con %s. Computer associati: %d.\nPuoi aggiungerne un altro o proseguire.", name, w.trustedCount()))
			}
		})
		w.setNext(w.trustedCount() > 0)
	}()
}

// ---- page 3 (client): the source ---------------------------------------------

func (w *wizard) pageSourceAddr() *wpage {
	return &wpage{title: "Collega questo computer alla Sorgente", build: func() fyne.CanvasObject {
		w.pairMsg = newSelText()
		info := newSelText()
		info.SetText("Sulla Sorgente esegui questa procedura fino a «Associa i computer» e premi «Attendi un computer». Poi scrivi qui il suo indirizzo IP (lo mostra la Sorgente) e premi «Associa».")
		w.srcHost = widget.NewEntry()
		w.srcHost.SetPlaceHolder("indirizzo IP della Sorgente, es. 192.168.1.20")
		w.srcHost.SetText(hostOf(w.u.cfg.SourceAddr))
		w.srcPort = newPortEntry(mdapp.PortOf(w.u.cfg.SourceAddr, defConnPort))
		pair := widget.NewButton("Associa", func() { w.pairDial() })
		pair.Importance = widget.HighImportance
		already := widget.NewButton("Già associati: salta", func() { w.useExisting() })
		find := widget.NewButton("Cerca sulla rete...", func() {
			w.u.findSources(func(f discover.Found) {
				w.srcHost.SetText(f.IP)
				w.srcPort.SetText(strconv.Itoa(f.Port))
			})
		})
		return container.NewVBox(info, hostPortRow(w.srcHost, w.srcPort), container.NewHBox(pair, find, already), w.pairMsg)
	}, enter: func() {
		w.pairMsg.SetText("")
		w.setNext(false)
	}}
}

// hostPorts splits what the user typed into the host and the connection port.
func (w *wizard) hostPorts() (host, connPort string, err error) {
	a, err := joinAddr(w.srcHost, w.srcPort)
	if err != nil {
		return "", "", err
	}
	h, p, _ := net.SplitHostPort(a)
	return h, p, nil
}

func (w *wizard) useExisting() {
	host, port, err := w.hostPorts()
	if err != nil {
		w.pairMsg.SetText(err.Error())
		return
	}
	if w.trustedCount() == 0 {
		w.pairMsg.SetText("Questo computer non è ancora associato a nessun altro: premi «Associa».")
		return
	}
	if err := w.u.cfg.ApplyWizard(mdapp.RoleClient, w.u.cfg.Name, net.JoinHostPort(host, port)); err != nil {
		w.pairMsg.SetText(err.Error())
		return
	}
	w.pairMsg.SetText("Uso l'associazione esistente con " + net.JoinHostPort(host, port) + ".")
	w.setNext(true)
}

func (w *wizard) pairDial() {
	host, port, err := w.hostPorts()
	if err != nil {
		w.pairMsg.SetText(err.Error())
		return
	}
	cfg := w.u.cfg
	pairAddr := net.JoinHostPort(host, mdapp.PortOf(w.u.cfg.PairAddr, defPairPort))
	ctx := w.newOp()
	w.pairMsg.SetText("Verifica della connessione a " + pairAddr + " ...")
	w.setNext(false)
	go func() {
		rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		r := mdapp.CheckReach(rctx, pairAddr, defPairPort)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if !r.OK {
			fyne.Do(func() {
				w.pairMsg.SetText(r.Message + "\n\nRisolvi e premi di nuovo «Associa».")
			})
			return
		}
		fyne.Do(func() { w.pairMsg.SetText("Sorgente raggiunta. Controlla il codice...") })
		id, err := secure.LoadOrCreate(cfg.Dir(), cfg.Name)
		var tr *secure.Trust
		if err == nil {
			tr, err = secure.LoadTrust(cfg.Dir())
		}
		var name string
		if err == nil {
			name, err = secure.PairDial(ctx, pairAddr, id, tr, cfg.Name, w.confirmCode)
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = cfg.ApplyWizard(mdapp.RoleClient, cfg.Name, net.JoinHostPort(host, port))
		}
		fyne.Do(func() {
			if err != nil {
				w.pairMsg.SetText("Associazione non riuscita: " + mdapp.ExplainDial(err, pairAddr) + "\nPuoi riprovare con «Associa».")
				return
			}
			w.pairMsg.SetText("Associato con " + name + ". Premi «Avanti» per avviare.")
		})
		if err == nil {
			w.setNext(true)
		}
	}()
}

// ---- last page: start and verify -----------------------------------------------

func (w *wizard) pageRun() *wpage {
	return &wpage{title: "Avvio e verifica", build: func() fyne.CanvasObject {
		w.runMsg = newSelText()
		retry := widget.NewButton("Riprova", func() { w.startRun() })
		return container.NewVBox(w.runMsg, retry)
	}, enter: func() { w.startRun() }}
}

func (w *wizard) startRun() {
	u := w.u
	cfg := u.cfg
	ctx := w.newOp()
	w.setNext(false)
	// the main window's fields are the single source of truth for Run
	fyne.Do(func() {
		u.name.SetText(cfg.Name)
		u.screen.SetText(cfg.Screen)
		u.backend.SetSelected(cfg.Backend)
		u.keyboard.SetChecked(cfg.Keyboard)
		u.clipboard.SetChecked(cfg.Clipboard)
		u.sourceAddr.SetText(cfg.SourceAddr)
		if w.role == mdapp.RoleSource {
			u.role.SetSelected("Sorgente (ha il mouse)")
		} else {
			u.role.SetSelected("Client (riceve il cursore)")
		}
		u.stop()
		u.start()
		w.runMsg.SetText("Avvio in corso...")
	})
	go func() {
		deadline := time.Now().Add(20 * time.Second)
		for ctx.Err() == nil {
			time.Sleep(500 * time.Millisecond)
			msg, done, final := w.runState(ctx, time.Now().After(deadline))
			if msg != "" {
				fyne.Do(func() { w.runMsg.SetText(msg) })
			}
			if done {
				w.setNext(true)
			}
			if final {
				return
			}
		}
	}()
}

// runState reports how the started role is doing; done becomes true once it is
// either working or a definite explanation exists; final means nothing more
// will change, so the wizard can stop watching.
func (w *wizard) runState(ctx context.Context, late bool) (msg string, done, final bool) {
	u := w.u
	u.mu.Lock()
	rt, running := u.rt, u.cancel != nil
	u.mu.Unlock()
	if !running && late {
		return "Non si è avviato: guarda il registro nella scheda «Stato».\n" + u.lastLog(3), true, true
	}
	if rt == nil {
		return "Avvio in corso...", false, false
	}
	if w.role == mdapp.RoleSource && rt.Source != nil {
		peers := rt.Source.Peers()
		if len(peers) > 0 {
			var n []string
			for _, p := range peers {
				n = append(n, p.Name)
			}
			return "✓ Sorgente attiva. Collegati: " + strings.Join(n, ", ") + ".\nDisponi gli schermi nella scheda «Disposizione», poi usa il mouse oltre il bordo.", true, true
		}
		return "✓ Sorgente in ascolto su " + strings.Join(mdapp.LocalIPs(), ", ") + " (porta " + mdapp.PortOf(w.u.cfg.Listen, defConnPort) + ").\nAvvia ora il Client con la sua procedura: il suo nome comparirà qui quando si collega.", true, false
	}
	if w.role == mdapp.RoleClient && u.isConnected() {
		return "✓ Collegato alla Sorgente. Muovi il mouse della Sorgente oltre il bordo dello schermo per portare il cursore qui.", true, true
	}
	if late {
		dctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		return "Non collegato dopo 20 secondi.\n" + mdapp.DiagnoseClient(dctx, u.cfg, u.lastDisconnect()) + "\n\nSe la Sorgente non è ancora avviata, avviala e premi «Riprova».", true, true
	}
	return "Collegamento alla Sorgente in corso...", false, false
}
