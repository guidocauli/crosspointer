package main

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/guidocauli/crosspointer/internal/geom"
)

func twoPCs() *geom.Layout {
	return &geom.Layout{Nodes: []geom.Node{
		{ID: "a", Name: "a", Monitors: []geom.Monitor{{Rect: geom.Rect{W: 1920, H: 1080}}}},
		{ID: "b", Name: "b", Origin: geom.Point{X: 2100, Y: 100}, Monitors: []geom.Monitor{{Rect: geom.Rect{W: 1280, H: 720}}}},
	}}
}

// drag simulates dragging node idx by (dx,dy) global pixels in one gesture.
func drag(v *layoutView, idx int, dx, dy float64) {
	n := v.layout.Nodes[idx]
	cx, cy := v.toView(n.Origin.X+n.Monitors[0].Rect.W/2, n.Origin.Y+n.Monitors[0].Rect.H/2)
	ddx, ddy := float32(dx*v.scale), float32(dy*v.scale)
	v.Dragged(&fyne.DragEvent{
		PointEvent: fyne.PointEvent{Position: fyne.NewPos(cx+ddx, cy+ddy)},
		Dragged:    fyne.Delta{DX: ddx, DY: ddy},
	})
	v.DragEnd()
}

func newView(t *testing.T) *layoutView {
	t.Helper()
	test.NewApp()
	v := newLayoutView()
	w := test.NewWindow(v)
	t.Cleanup(w.Close)
	w.Resize(fyne.NewSize(800, 500))
	v.SetLayout(twoPCs(), "a")
	return v
}

func TestDragSnapsToTouchingEdge(t *testing.T) {
	v := newView(t)
	var got *geom.Layout
	v.OnChange = func(l *geom.Layout) { got = l }
	drag(v, 1, -150, 0) // leaves b 30 px away from a's right edge
	if o := v.layout.Nodes[1].Origin; o.X != 1920 || o.Y != 100 {
		t.Fatalf("origin after snap: %+v", o)
	}
	if got == nil || got.Node("b").Origin.X != 1920 {
		t.Fatal("OnChange not called with the snapped layout")
	}
	if err := v.layout.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDragOverlapIsReverted(t *testing.T) {
	v := newView(t)
	called := false
	v.OnChange = func(*geom.Layout) { called = true }
	drag(v, 1, -1600, 200) // lands in the middle of a
	if o := v.layout.Nodes[1].Origin; o.X != 2100 || o.Y != 100 {
		t.Fatalf("overlapping drop was not reverted: %+v", o)
	}
	if called {
		t.Fatal("OnChange called for an invalid layout")
	}
}

func TestDragSnapsBelowAndAlignsTop(t *testing.T) {
	v := newView(t)
	drag(v, 1, -2000, 1000) // end up just under a, shifted to the right
	n := v.layout.Nodes[1]
	if n.GlobalBounds().Y != 1080 {
		t.Fatalf("expected b directly below a, got %+v", n.Origin)
	}
}
