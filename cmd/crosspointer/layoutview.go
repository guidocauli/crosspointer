package main

import (
	"fmt"
	"image/color"
	"math"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/guidocauli/crosspointer/internal/geom"
)

// layoutView draws every computer's monitors on the global plane and lets the
// user drag a computer around. On release the computer snaps to the closest
// edge of another one, which is what makes the cursor able to cross.
type layoutView struct {
	widget.BaseWidget

	layout *geom.Layout
	self   string
	online map[string]bool // connected computers; the others are drawn dimmed
	// OnChange is called after a drag that produced a valid layout.
	OnChange func(*geom.Layout)

	dragging int // node index being dragged, -1 if none
	dragOrig geom.Point
	// view transform
	scale   float64
	offX    float64
	offY    float64
	viewW   float32
	viewH   float32
	dragAcc [2]float64
}

const snapThreshold = 60 // global pixels

func newLayoutView() *layoutView {
	v := &layoutView{layout: &geom.Layout{}, dragging: -1, scale: 0.1}
	v.ExtendBaseWidget(v)
	return v
}

// SetLayout replaces the displayed layout.
func (v *layoutView) SetLayout(l *geom.Layout, self string) {
	if v.dragging >= 0 {
		return // do not disturb a drag in progress
	}
	v.layout, v.self = l.Clone(), self
	v.Refresh()
}

// SetOnline tells which computers are connected right now.
func (v *layoutView) SetOnline(on map[string]bool) {
	v.online = on
	v.Refresh()
}

// Layout returns a copy of the displayed layout.
func (v *layoutView) Layout() *geom.Layout { return v.layout.Clone() }

func (v *layoutView) bounds() geom.Rect {
	var b geom.Rect
	for i := range v.layout.Nodes {
		b = b.Union(v.layout.Nodes[i].GlobalBounds())
	}
	return b
}

// fit computes the transform so that the whole layout, plus room to drag, fits.
func (v *layoutView) fit() {
	b := v.bounds()
	if b.W == 0 || v.viewW == 0 {
		v.scale, v.offX, v.offY = 0.1, 0, 0
		return
	}
	// leave one extra node width/height around so there is room to drop elsewhere
	pw, ph := float64(b.W)*1.8, float64(b.H)*1.8
	v.scale = math.Min(float64(v.viewW)/pw, float64(v.viewH)/ph)
	cx, cy := float64(b.X)+float64(b.W)/2, float64(b.Y)+float64(b.H)/2
	v.offX = float64(v.viewW)/2 - cx*v.scale
	v.offY = float64(v.viewH)/2 - cy*v.scale
}

func (v *layoutView) toView(x, y int) (float32, float32) {
	return float32(float64(x)*v.scale + v.offX), float32(float64(y)*v.scale + v.offY)
}

func (v *layoutView) hit(p fyne.Position) int {
	for i := len(v.layout.Nodes) - 1; i >= 0; i-- {
		n := &v.layout.Nodes[i]
		for _, m := range n.Monitors {
			r := m.Rect.Translate(n.Origin.X, n.Origin.Y)
			x0, y0 := v.toView(r.X, r.Y)
			x1, y1 := v.toView(r.X+r.W, r.Y+r.H)
			if p.X >= x0 && p.X <= x1 && p.Y >= y0 && p.Y <= y1 {
				return i
			}
		}
	}
	return -1
}

// Dragged implements fyne.Draggable.
func (v *layoutView) Dragged(e *fyne.DragEvent) {
	if v.dragging < 0 {
		start := fyne.NewPos(e.Position.X-e.Dragged.DX, e.Position.Y-e.Dragged.DY)
		i := v.hit(start)
		if i < 0 {
			return
		}
		v.dragging, v.dragOrig, v.dragAcc = i, v.layout.Nodes[i].Origin, [2]float64{}
	}
	v.dragAcc[0] += float64(e.Dragged.DX) / v.scale
	v.dragAcc[1] += float64(e.Dragged.DY) / v.scale
	n := &v.layout.Nodes[v.dragging]
	n.Origin = geom.Point{X: v.dragOrig.X + int(v.dragAcc[0]), Y: v.dragOrig.Y + int(v.dragAcc[1])}
	v.Refresh()
}

// DragEnd implements fyne.Draggable.
func (v *layoutView) DragEnd() {
	if v.dragging < 0 {
		return
	}
	i := v.dragging
	v.dragging = -1
	n := &v.layout.Nodes[i]
	v.snap(i)
	if err := v.layout.Validate(); err != nil {
		n.Origin = v.dragOrig // overlapping: put it back
	} else if v.OnChange != nil && n.Origin != v.dragOrig {
		v.OnChange(v.layout.Clone())
	}
	v.Refresh()
}

// snap moves node i flush against the closest edge of another node.
func (v *layoutView) snap(i int) {
	n := &v.layout.Nodes[i]
	nb := n.GlobalBounds()
	best, bestDist := geom.Point{X: n.Origin.X, Y: n.Origin.Y}, math.MaxInt
	found := false
	for j := range v.layout.Nodes {
		if j == i {
			continue
		}
		ob := v.layout.Nodes[j].GlobalBounds()
		type cand struct{ dx, dy int }
		var cs []cand
		// touch on the right / left / below / above, keeping the vertical (horizontal) offset
		cs = append(cs, cand{ob.X + ob.W - nb.X, 0}, cand{ob.X - nb.W - nb.X, 0}, cand{0, ob.Y + ob.H - nb.Y}, cand{0, ob.Y - nb.H - nb.Y})
		for k, c := range cs {
			p := geom.Point{X: n.Origin.X + c.dx, Y: n.Origin.Y + c.dy}
			// when touching horizontally also try aligning the top or the bottom edge
			opts := []geom.Point{p}
			if k < 2 {
				opts = append(opts, geom.Point{X: p.X, Y: n.Origin.Y + ob.Y - nb.Y}, geom.Point{X: p.X, Y: n.Origin.Y + ob.Y + ob.H - nb.Y - nb.H})
			} else {
				opts = append(opts, geom.Point{X: n.Origin.X + ob.X - nb.X, Y: p.Y}, geom.Point{X: n.Origin.X + ob.X + ob.W - nb.X - nb.W, Y: p.Y})
			}
			for _, o := range opts {
				d := abs(o.X-n.Origin.X) + abs(o.Y-n.Origin.Y)
				if d < bestDist && d <= snapThreshold*2 {
					trial := n.Origin
					n.Origin = o
					if v.layout.Validate() == nil {
						best, bestDist, found = o, d, true
					}
					n.Origin = trial
				}
			}
		}
	}
	if found {
		n.Origin = best
	}
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

// CreateRenderer implements fyne.Widget.
func (v *layoutView) CreateRenderer() fyne.WidgetRenderer {
	return &layoutRenderer{v: v, bg: canvas.NewRectangle(theme.Color(theme.ColorNameInputBackground))}
}

type layoutRenderer struct {
	v    *layoutView
	bg   *canvas.Rectangle
	objs []fyne.CanvasObject
}

func (r *layoutRenderer) MinSize() fyne.Size { return fyne.NewSize(420, 280) }

func (r *layoutRenderer) Layout(size fyne.Size) {
	r.v.viewW, r.v.viewH = size.Width, size.Height
	r.rebuild(size)
}

func (r *layoutRenderer) Refresh() {
	r.v.viewW, r.v.viewH = r.v.Size().Width, r.v.Size().Height
	r.rebuild(r.v.Size())
	canvas.Refresh(r.v)
}

func (r *layoutRenderer) Objects() []fyne.CanvasObject { return r.objs }
func (r *layoutRenderer) Destroy()                     {}

func (r *layoutRenderer) rebuild(size fyne.Size) {
	v := r.v
	r.bg.FillColor = theme.Color(theme.ColorNameInputBackground)
	r.bg.Resize(size)
	r.objs = []fyne.CanvasObject{r.bg}
	if v.dragging < 0 {
		v.fit()
	}
	for i := range v.layout.Nodes {
		n := &v.layout.Nodes[i]
		fill := color.NRGBA{R: 0x3a, G: 0x6e, B: 0xa5, A: 0xd0}
		label, sub := n.Name, ""
		switch {
		case n.ID == v.self:
			fill = color.NRGBA{R: 0x2e, G: 0x8b, B: 0x57, A: 0xd0}
		case !v.online[n.ID]:
			fill = color.NRGBA{R: 0x6b, G: 0x72, B: 0x7c, A: 0x90}
			sub = "non collegato"
		}
		for k, m := range n.Monitors {
			g := m.Rect.Translate(n.Origin.X, n.Origin.Y)
			x0, y0 := v.toView(g.X, g.Y)
			x1, y1 := v.toView(g.X+g.W, g.Y+g.H)
			rect := canvas.NewRectangle(fill)
			rect.StrokeColor = color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
			rect.StrokeWidth = 1.5
			rect.CornerRadius = 3
			rect.Move(fyne.NewPos(x0, y0))
			rect.Resize(fyne.NewSize(x1-x0, y1-y0))
			r.objs = append(r.objs, rect)
			if len(n.Monitors) > 1 {
				sz := canvas.NewText(fmt.Sprintf("%d  %dx%d", k+1, m.Rect.W, m.Rect.H), color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xc0})
				sz.TextSize = 11
				sz.Move(fyne.NewPos(x0+6, y1-18))
				r.objs = append(r.objs, sz)
			}
			if k == 0 {
				txt := canvas.NewText(label, color.White)
				txt.TextSize = 13
				txt.TextStyle = fyne.TextStyle{Bold: true}
				txt.Move(fyne.NewPos(x0+6, y0+4))
				r.objs = append(r.objs, txt)
				if sub != "" {
					st := canvas.NewText(sub, color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xc0})
					st.TextSize = 11
					st.Move(fyne.NewPos(x0+6, y0+22))
					r.objs = append(r.objs, st)
				}
			}
		}
	}
}
