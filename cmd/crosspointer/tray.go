package main

// System tray, hidden start and desktop notifications of the graphical front
// end (Guido Cauli <guido.cauli@gmail.com>). The tray and the notifications
// are Fyne's: on Linux they go through the session D-Bus (StatusNotifierItem and
// org.freedesktop.Notifications), on Windows and macOS through the system.

import (
	"bytes"
	"image"
	"image/color"
	"image/png"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
)

// appIcon draws the program icon: a pointer arrow on a rounded square.
func appIcon() fyne.Resource {
	const n = 128
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	bg := color.RGBA{0x1f, 0x3a, 0x5f, 0xff}
	fg := color.RGBA{0xff, 0xff, 0xff, 0xff}
	// the arrow, in a 128x128 grid
	poly := [][2]float64{{34, 20}, {34, 100}, {55, 80}, {68, 108}, {82, 102}, {69, 75}, {98, 75}}
	inside := func(x, y float64) bool {
		in := false
		for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
			if (poly[i][1] > y) != (poly[j][1] > y) &&
				x < (poly[j][0]-poly[i][0])*(y-poly[i][1])/(poly[j][1]-poly[i][1])+poly[i][0] {
				in = !in
			}
		}
		return in
	}
	const r = 22.0
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			// rounded corners
			cx, cy := min(max(fx, r), n-r), min(max(fy, r), n-r)
			if (fx-cx)*(fx-cx)+(fy-cy)*(fy-cy) > r*r {
				continue
			}
			if inside(fx, fy) {
				img.SetRGBA(x, y, fg)
			} else {
				img.SetRGBA(x, y, bg)
			}
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return fyne.NewStaticResource("crosspointer.png", b.Bytes())
}

// setupTray installs the tray icon and menu. It reports whether there is a tray
// to live in; without one the window behaves as usual (closing it quits).
func (u *ui) setupTray() bool {
	desk, ok := u.app.(desktop.App)
	if !ok || !trayAvailable() {
		return false
	}
	show := fyne.NewMenuItem("Mostra CrossPointer", u.showWindow)
	u.trayRun = fyne.NewMenuItem("Avvia", u.toggle)
	quit := fyne.NewMenuItem("Esci", u.quit)
	quit.IsQuit = true
	u.trayCtx = fyne.NewMenuItem("Contesto", nil)
	add := fyne.NewMenuItem("Aggiungi un computer...", u.showAddComputer)
	u.trayMenu = fyne.NewMenu("CrossPointer", show, u.trayRun, add, u.trayCtx, fyne.NewMenuItemSeparator(), quit)
	desk.SetSystemTrayMenu(u.trayMenu)
	desk.SetSystemTrayIcon(u.app.Icon())
	u.win.SetCloseIntercept(func() {
		u.win.Hide()
		if !u.hintShown.Swap(true) {
			u.notify("CrossPointer", "Resta attivo nell'area di notifica: per uscire usa «Esci» dal suo menu.")
		}
	})
	return true
}

// showWindow brings the window back from the tray.
func (u *ui) showWindow() {
	fyne.Do(func() {
		u.win.Show()
		u.win.RequestFocus()
	})
}

// quit stops the sharing and ends the program.
func (u *ui) quit() {
	u.closeQuit()
	u.stop()
	fyne.Do(u.app.Quit)
}

// updateTray keeps the "Avvia/Ferma" tray entry in line with the state.
func (u *ui) updateTray(running bool) {
	if u.trayMenu == nil {
		return
	}
	fyne.Do(func() {
		if running {
			u.trayRun.Label = "Ferma"
		} else {
			u.trayRun.Label = "Avvia"
		}
		u.trayMenu.Refresh()
	})
}

// notify shows a desktop notification (unless the user turned them off).
func (u *ui) notify(title, text string) {
	if u.cfg.NoNotify {
		return
	}
	u.app.SendNotification(fyne.NewNotification(title, text))
}

// closeQuit tells the context watcher to end (once).
func (u *ui) closeQuit() { u.quitOne.Do(func() { close(u.quitCh) }) }
