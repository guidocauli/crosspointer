package main

import (
	"image/png"
	"os"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"

	mdapp "github.com/guidocauli/crosspointer/internal/app"
)

// TestScreenshots renders the main window's tabs to PNG files when
// CROSSPOINTER_SHOTS names a directory (to look at the layout).
func TestScreenshots(t *testing.T) {
	out := os.Getenv("CROSSPOINTER_SHOTS")
	if out == "" {
		t.Skip("set CROSSPOINTER_SHOTS=DIR")
	}
	a := test.NewApp()
	root := t.TempDir()
	cx, _ := mdapp.LoadContexts(root)
	cfg, _ := mdapp.LoadConfig(root)
	cfg.Role = os.Getenv("ROLE")
	if cfg.Role == "" {
		cfg.Role = mdapp.RoleSource
	}
	w := test.NewWindow(nil)
	u := &ui{cfg: cfg, win: w, app: a, seen: map[string]string{}, cx: cx, ctxName: "default", quitCh: make(chan struct{})}
	tabs := u.build()
	w.SetContent(container.NewBorder(u.ctxHeader(), nil, nil, nil, tabs))
	u.syncContextUI()
	u.status.SetText("In ascolto")
	u.peers.SetText("Computer collegati: portatile, desktop-ufficio  |  cursore su: portatile")
	u.logf("peer portatile connected (192.168.1.20:51234), keyboard: follows the cursor")
	t.Logf("content min size: %v", w.Content().MinSize())
	for i, it := range tabs.(*container.AppTabs).Items {
		t.Logf("tab %d %s min %v", i, it.Text, it.Content.MinSize())
	}
	for _, sz := range []fyne.Size{{Width: 860, Height: 600}, {Width: 640, Height: 440}} {
		w.Resize(sz)
		at := tabs.(*container.AppTabs)
		shot := func(name string) {
			f, _ := os.Create(out + "/" + cfg.Role + "-" + name + "-" + itoa(int(sz.Width)) + ".png")
			_ = png.Encode(f, w.Canvas().Capture())
			f.Close()
		}
		for i, it := range at.Items {
			at.SelectIndex(i)
			if sub, ok := it.Content.(*container.AppTabs); ok {
				for j, st := range sub.Items {
					sub.SelectIndex(j)
					shot(it.Text + "-" + st.Text)
				}
				continue
			}
			shot(it.Text)
		}
	}
}

func itoa(i int) string {
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}
