package main

// Looking for the sources on the network from the GUI (Guido Cauli
// <guido.cauli@gmail.com>): the list says which sources this computer already
// trusts; choosing one only fills an address, the trust still comes from the
// pairing.

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"github.com/guidocauli/crosspointer/internal/discover"
	"github.com/guidocauli/crosspointer/internal/secure"
)

// findSources looks for the sources and lets the user choose one.
func (u *ui) findSources(apply func(f discover.Found)) {
	wait := dialog.NewCustomWithoutButtons("Ricerca delle sorgenti",
		container.NewVBox(widget.NewLabel("Ricerca delle sorgenti su questa rete..."), widget.NewProgressBarInfinite()), u.win)
	wait.Show()
	port := u.cfg.DiscoveryUDP()
	dir := u.cfg.Dir()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		found, err := discover.Discover(ctx, port, 2*time.Second)
		tr, _ := secure.LoadTrust(dir)
		fyne.Do(func() {
			wait.Hide()
			if err != nil {
				dialog.ShowError(err, u.win)
				return
			}
			if len(found) == 0 {
				dialog.ShowInformation("Ricerca delle sorgenti",
					"Nessuna sorgente ha risposto su questa rete.\n"+
						"Controlla che la sorgente sia avviata e che la porta UDP "+strconv.Itoa(port)+" non sia bloccata dal firewall.", u.win)
				return
			}
			var d dialog.Dialog
			list := widget.NewList(func() int { return len(found) },
				func() fyne.CanvasObject { return widget.NewLabel("") },
				func(i widget.ListItemID, o fyne.CanvasObject) {
					f := found[i]
					state := "nuova: va associata"
					if tr != nil && tr.Has(f.FP) {
						state = "già associata"
					}
					o.(*widget.Label).SetText(fmt.Sprintf("%s   %s   impronta %s   (%s)", f.Name, f.IP, secure.Short(f.FP), state))
				})
			list.OnSelected = func(i widget.ListItemID) {
				apply(found[i])
				d.Hide()
			}
			d = dialog.NewCustom("Sorgenti trovate", "Chiudi",
				container.NewBorder(widget.NewLabel("Scegli la sorgente:"), nil, nil, nil, list), u.win)
			d.Resize(fyne.NewSize(620, 320))
			d.Show()
		})
	}()
}
