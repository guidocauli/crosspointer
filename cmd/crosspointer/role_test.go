//go:build !race

package main

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	mdapp "github.com/guidocauli/crosspointer/internal/app"
)

// Clicking the chosen role again must not leave both roles unselected.
func TestRoleAlwaysChosen(t *testing.T) {
	u := newTestUI(t, mdapp.RoleClient)
	u.win.Resize(fyne.NewSize(860, 600))
	before := u.role.Selected
	if before == "" {
		t.Fatal("no role selected at start")
	}
	items := test.WidgetRenderer(u.role).Objects()
	var chosen fyne.CanvasObject
	for i, o := range items {
		if u.role.Options[i] == before {
			chosen = o
		}
	}
	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(chosen)
	test.TapCanvas(u.win.Canvas(), pos.Add(fyne.NewPos(10, chosen.Size().Height/2)))
	if u.role.Selected != before {
		t.Fatalf("a second click on the chosen role changed it to %q", u.role.Selected)
	}
	// the other one can still be chosen
	for i, o := range items {
		if u.role.Options[i] != before {
			p := fyne.CurrentApp().Driver().AbsolutePositionForObject(o)
			test.TapCanvas(u.win.Canvas(), p.Add(fyne.NewPos(10, o.Size().Height/2)))
		}
	}
	if u.role.Selected == before || u.role.Selected == "" {
		t.Fatalf("the other role cannot be chosen: %q", u.role.Selected)
	}
}
