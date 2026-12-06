package main

// Contexts in the GUI (Guido Cauli <guido.cauli@gmail.com>): selector in the
// window, tray submenu, management dialog and the watcher that follows changes
// made by other processes or by the network.

import (
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	mdapp "github.com/guidocauli/crosspointer/internal/app"
	"github.com/guidocauli/crosspointer/internal/secure"
)

// ctxHeader is the row above the tabs: the context selector.
func (u *ui) ctxHeader() fyne.CanvasObject {
	u.ctxSel = widget.NewSelect(u.cx.Names(), func(n string) {
		if n != "" && n != u.ctxName {
			go u.switchContext(n, "")
		}
	})
	u.ctxSel.SetSelected(u.ctxName)
	u.ctxNote = widget.NewLabel("")
	manage := widget.NewButton("Gestisci contesti...", u.manageContexts)
	return container.NewHBox(widget.NewLabel("Contesto:"), u.ctxSel, manage, u.ctxNote)
}

// syncContextUI refreshes the selector, the title and the tray submenu.
func (u *ui) syncContextUI() {
	u.ctxSel.Options = u.cx.Names()
	u.ctxSel.SetSelected(u.ctxName)
	u.ctxSel.Refresh()
	u.win.SetTitle(mdapp.Banner() + "  -  contesto: " + u.ctxName)
	if u.pinned != "" {
		u.ctxNote.SetText("(fissato da --context: nessun cambio automatico)")
	} else {
		u.ctxNote.SetText("")
	}
	if u.trayCtx != nil {
		var items []*fyne.MenuItem
		for _, n := range u.cx.Names() {
			n := n
			it := fyne.NewMenuItem(n, func() { go u.switchContext(n, "") })
			it.Checked = n == u.ctxName
			items = append(items, it)
		}
		u.trayCtx.ChildMenu = fyne.NewMenu("", items...)
		u.trayMenu.Refresh()
	}
}

// applyConfig loads the widgets from u.cfg (UI thread), after a context switch.
func (u *ui) applyConfig() {
	c := u.cfg
	u.name.SetText(c.Name)
	u.listen.SetText(mdapp.PortOf(c.Listen, defConnPort))
	u.sourceAddr.SetText(hostOf(c.SourceAddr))
	u.sourcePort.SetText(mdapp.PortOf(c.SourceAddr, defConnPort))
	u.pairPort.SetText(mdapp.PortOf(c.PairAddr, defPairPort))
	u.pairListenPort.SetText(mdapp.PortOf(c.PairAddr, defPairPort))
	u.backend.SetSelected(c.Backend)
	u.screen.SetText(c.Screen)
	u.keyboard.SetChecked(c.Keyboard)
	u.clipboard.SetChecked(c.Clipboard)
	if c.Role == mdapp.RoleSource {
		u.role.SetSelected("Sorgente (ha il mouse)")
	} else {
		u.role.SetSelected("Client (riceve il cursore)")
	}
	u.keyboardLabel()
	u.optMin.SetChecked(c.StartMinimized)
	u.optAuto.SetChecked(c.AutoRun)
	u.optNotify.SetChecked(!c.NoNotify)
	u.optDebug.SetChecked(c.Debug)
	u.lv.SetLayout(&c.Layout, c.NodeID)
	u.lv.SetOnline(nil)
	u.peers.SetText("")
	u.mu.Lock()
	u.log, u.seen = nil, map[string]string{}
	u.mu.Unlock()
	u.logBox.SetText("")
	u.reachLabel.SetText("")
	u.pairStatus.SetText("")
	u.detectLocal()
	u.showSelfNet()
	u.reloadTrust()
}

// switchContext stops what runs, loads the context and starts it again if
// something was running (or the context starts by itself). why, when set, is the
// reason shown in the notification (a network change).
func (u *ui) switchContext(name, why string) {
	u.swMu.Lock()
	defer u.swMu.Unlock()
	if name == u.ctxName {
		return
	}
	u.mu.Lock()
	running := u.cancel != nil
	u.mu.Unlock()
	u.stop()
	cx, err := mdapp.LoadContexts(u.cx.Root())
	if err == nil && cx.Find(name) == nil {
		err = errNoContext(name)
	}
	var dir string
	if err == nil {
		dir, err = cx.Dir(name)
	}
	var cfg *mdapp.Config
	if err == nil {
		cfg, err = mdapp.LoadConfig(dir)
	}
	if err != nil {
		fyne.Do(func() { dialog.ShowError(err, u.win) })
		return
	}
	if u.pinned == "" && cx.Active != name {
		_ = cx.Use(name)
	}
	empty := false
	if tr, err := secure.LoadTrust(dir); err == nil && len(tr.List()) == 0 {
		empty = true
	}
	fyne.DoAndWait(func() {
		u.cx, u.cfg, u.ctxName = cx, cfg, name
		u.applyConfig()
		u.syncContextUI()
		switch {
		case empty:
			u.openWizard() // a new context has nobody paired yet
		case running || cfg.AutoRun:
			u.start()
		}
	})
	msg := "Contesto attivo: " + name
	if why != "" {
		msg = why + ". " + msg
	}
	u.notify("CrossPointer", msg)
}

type errNoContext string

func (e errNoContext) Error() string { return "il contesto «" + string(e) + "» non esiste più" }

// watchContexts follows context changes made elsewhere (command line, other
// window) and network changes, until the program ends.
func (u *ui) watchContexts() {
	if u.pinned != "" {
		return
	}
	for {
		u.mu.Lock()
		name := u.ctxName
		u.mu.Unlock()
		to := mdapp.WatchContexts(u.quitCh, u.cx.Root(), "", name, 3*time.Second, nil)
		if to == "" {
			return
		}
		u.switchContext(to, "")
	}
}

// manageContexts opens the dialog to create, rename, delete contexts and set
// when each one switches in by itself.
func (u *ui) manageContexts() {
	cx, err := mdapp.LoadContexts(u.cx.Root())
	if err != nil {
		dialog.ShowError(err, u.win)
		return
	}
	sel := ""
	list := widget.NewSelect(cx.Names(), nil)
	nets := widget.NewEntry()
	nets.SetPlaceHolder("reti, es. 192.168.1.0/24, 10.0.0.0/16")
	ssids := widget.NewEntry()
	ssids.SetPlaceHolder("reti Wi-Fi, es. Ufficio, LabWifi")
	auto := widget.NewCheck("Cambia contesto da solo quando la rete cambia", func(v bool) {
		cx.NoAuto = !v
		_ = cx.Save()
	})
	auto.SetChecked(!cx.NoAuto)
	status := widget.NewLabel("")
	load := func(n string) {
		sel = n
		if it := cx.Find(n); it != nil {
			nets.SetText(strings.Join(it.Nets, ", "))
			ssids.SetText(strings.Join(it.SSIDs, ", "))
		}
	}
	list.OnChanged = load
	list.SetSelected(u.ctxName)
	reload := func(keep string) {
		list.Options = cx.Names()
		list.Refresh()
		list.SetSelected(keep)
		u.cx = cx
		u.syncContextUI()
	}
	split := func(s string) []string { return strings.Split(s, ",") }
	saveRule := widget.NewButton("Salva regola", func() {
		if err := cx.SetRule(sel, split(nets.Text), split(ssids.Text)); err != nil {
			status.SetText(err.Error())
			return
		}
		status.SetText("Regola salvata per «" + sel + "».")
	})
	useNow := widget.NewButton("Usa la rete attuale", func() {
		e := mdapp.CurrentNet()
		nets.SetText(strings.Join(e.NetBlocks(), ", "))
		ssids.SetText(e.SSID)
	})
	newBtn := widget.NewButton("Nuovo...", func() {
		name := widget.NewEntry()
		copyCur := widget.NewCheck("Parti dalle impostazioni del contesto selezionato", nil)
		copyCur.SetChecked(true)
		dialog.ShowCustomConfirm("Nuovo contesto", "Crea", "Annulla",
			container.NewVBox(widget.NewForm(widget.NewFormItem("Nome", name)), copyCur), func(ok bool) {
				if !ok {
					return
				}
				from := ""
				if copyCur.Checked {
					from = sel
				}
				if err := cx.Create(name.Text, from); err != nil {
					status.SetText(err.Error())
					return
				}
				status.SetText("Creato «" + strings.TrimSpace(name.Text) + "»: ha una propria identità e va associato ai suoi computer.")
				reload(strings.TrimSpace(name.Text))
			}, u.win)
	})
	renBtn := widget.NewButton("Rinomina...", func() {
		if sel == u.ctxName {
			status.SetText("Il contesto attivo non si può rinominare: passa prima a un altro.")
			return
		}
		name := widget.NewEntry()
		name.SetText(sel)
		dialog.ShowCustomConfirm("Rinomina contesto", "Rinomina", "Annulla",
			widget.NewForm(widget.NewFormItem("Nuovo nome", name)), func(ok bool) {
				if !ok {
					return
				}
				if err := cx.Rename(sel, name.Text); err != nil {
					status.SetText(err.Error())
					return
				}
				reload(strings.TrimSpace(name.Text))
			}, u.win)
	})
	delBtn := widget.NewButton("Elimina", func() {
		if sel == u.ctxName {
			status.SetText("Il contesto attivo non si può eliminare: passa prima a un altro.")
			return
		}
		dialog.ShowConfirm("Elimina contesto", "Elimino «"+sel+"» con la sua identità, i computer associati e la disposizione? Non si può annullare.", func(ok bool) {
			if !ok {
				return
			}
			if err := cx.Remove(sel); err != nil {
				status.SetText(err.Error())
				return
			}
			reload(u.ctxName)
		}, u.win)
	})
	form := container.NewVBox(
		widget.NewForm(widget.NewFormItem("Contesto", list)),
		container.NewHBox(newBtn, renBtn, delBtn),
		widget.NewSeparator(),
		widget.NewLabel("Quando si attiva da solo:"),
		widget.NewForm(widget.NewFormItem("Reti", nets), widget.NewFormItem("Wi-Fi", ssids)),
		container.NewHBox(saveRule, useNow),
		auto, status)
	d := dialog.NewCustom("Contesti", "Chiudi", form, u.win)
	d.Resize(fyne.NewSize(560, 420))
	d.Show()
}
