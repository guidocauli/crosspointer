// Package geom models the shared virtual desktop of CrossPointer
// (Guido Cauli <guido.cauli@gmail.com>).
//
// Every computer ("node") reports its monitors in its own local coordinates
// (logical pixels). The layout places each node on one global plane through an
// origin offset; a cursor leaving the edge of a node enters whatever monitor of
// another node touches that edge on the global plane.
package geom

import (
	"errors"
	"fmt"
)

// Point is an integer position.
type Point struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// Rect is an axis-aligned rectangle.
type Rect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// Contains reports whether the pixel (x,y) lies inside r.
func (r Rect) Contains(x, y int) bool {
	return x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H
}

// Translate returns r moved by (dx,dy).
func (r Rect) Translate(dx, dy int) Rect { return Rect{r.X + dx, r.Y + dy, r.W, r.H} }

// Intersects reports whether two rectangles share at least one pixel.
func (r Rect) Intersects(o Rect) bool {
	return r.X < o.X+o.W && o.X < r.X+r.W && r.Y < o.Y+o.H && o.Y < r.Y+r.H
}

// Union returns the bounding box of r and o (empty rects are ignored).
func (r Rect) Union(o Rect) Rect {
	if r.W == 0 || r.H == 0 {
		return o
	}
	if o.W == 0 || o.H == 0 {
		return r
	}
	x0, y0 := min(r.X, o.X), min(r.Y, o.Y)
	x1, y1 := max(r.X+r.W, o.X+o.W), max(r.Y+r.H, o.Y+o.H)
	return Rect{x0, y0, x1 - x0, y1 - y0}
}

// Monitor is one physical display of a node, in the node's local coordinates.
type Monitor struct {
	Name  string  `json:"name"`
	Rect  Rect    `json:"rect"`
	Scale float64 `json:"scale,omitempty"`
}

// Node is one computer taking part in the shared desktop.
type Node struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Origin   Point     `json:"origin"` // global position of local (0,0)
	Monitors []Monitor `json:"monitors"`
}

// Bounds returns the bounding box of all monitors, in local coordinates.
func (n *Node) Bounds() Rect {
	var b Rect
	for _, m := range n.Monitors {
		b = b.Union(m.Rect)
	}
	return b
}

// GlobalBounds returns Bounds translated into the global plane.
func (n *Node) GlobalBounds() Rect { return n.Bounds().Translate(n.Origin.X, n.Origin.Y) }

// containsLocal reports whether a local pixel lies on any monitor of n.
func (n *Node) containsLocal(x, y int) bool {
	for _, m := range n.Monitors {
		if m.Rect.Contains(x, y) {
			return true
		}
	}
	return false
}

// Layout is the set of all nodes on the global plane.
type Layout struct {
	Nodes []Node `json:"nodes"`
}

// Node returns the node with the given id, or nil.
func (l *Layout) Node(id string) *Node {
	for i := range l.Nodes {
		if l.Nodes[i].ID == id {
			return &l.Nodes[i]
		}
	}
	return nil
}

// Clone returns a deep copy of the layout.
func (l *Layout) Clone() *Layout {
	c := &Layout{Nodes: make([]Node, len(l.Nodes))}
	for i, n := range l.Nodes {
		n.Monitors = append([]Monitor(nil), n.Monitors...)
		c.Nodes[i] = n
	}
	return c
}

// Validate checks that ids are unique and that no two nodes overlap.
func (l *Layout) Validate() error {
	seen := map[string]bool{}
	for i := range l.Nodes {
		n := &l.Nodes[i]
		if n.ID == "" {
			return errors.New("node with empty id")
		}
		if seen[n.ID] {
			return fmt.Errorf("duplicate node id %q", n.ID)
		}
		seen[n.ID] = true
		for j := 0; j < i; j++ {
			o := &l.Nodes[j]
			for _, a := range n.Monitors {
				for _, b := range o.Monitors {
					if a.Rect.Translate(n.Origin.X, n.Origin.Y).Intersects(b.Rect.Translate(o.Origin.X, o.Origin.Y)) {
						return fmt.Errorf("nodes %q and %q overlap", n.ID, o.ID)
					}
				}
			}
		}
	}
	return nil
}

// Dir is a direction of movement.
type Dir int

// Directions.
const (
	Left Dir = iota
	Right
	Up
	Down
)

func (d Dir) vec() (int, int) {
	switch d {
	case Left:
		return -1, 0
	case Right:
		return 1, 0
	case Up:
		return 0, -1
	}
	return 0, 1
}

// Opposite returns the reverse direction.
func (d Dir) Opposite() Dir {
	switch d {
	case Left:
		return Right
	case Right:
		return Left
	case Up:
		return Down
	}
	return Up
}

// Crossing is the result of leaving a node through one of its edges.
type Crossing struct {
	NodeID string
	X, Y   int // local coordinates of the entry pixel on the target node
}

// EdgeDirs returns the directions in which the local pixel (x,y) of node id sits
// on the outer border of the node's desktop (the next pixel is not on any monitor
// of the same node).
func (l *Layout) EdgeDirs(id string, x, y int) []Dir {
	n := l.Node(id)
	if n == nil || !n.containsLocal(x, y) {
		return nil
	}
	var out []Dir
	for d := Left; d <= Down; d++ {
		dx, dy := d.vec()
		if !n.containsLocal(x+dx, y+dy) {
			out = append(out, d)
		}
	}
	return out
}

// Neighbor returns the node entered when leaving node id at local pixel (x,y)
// in direction d. It reports false if the next pixel belongs to the same node,
// or to no monitor at all (a gap in the layout).
func (l *Layout) Neighbor(id string, x, y int, d Dir) (Crossing, bool) {
	n := l.Node(id)
	if n == nil {
		return Crossing{}, false
	}
	dx, dy := d.vec()
	if n.containsLocal(x+dx, y+dy) {
		return Crossing{}, false
	}
	gx, gy := x+dx+n.Origin.X, y+dy+n.Origin.Y
	for i := range l.Nodes {
		o := &l.Nodes[i]
		if o.ID == id {
			continue
		}
		lx, ly := gx-o.Origin.X, gy-o.Origin.Y
		if o.containsLocal(lx, ly) {
			return Crossing{NodeID: o.ID, X: lx, Y: ly}, true
		}
	}
	return Crossing{}, false
}

// SnapAdjacent moves node id so that its bounds touch the bounds of node
// anchor on the given side, keeping the current alignment along the shared edge.
func (l *Layout) SnapAdjacent(id, anchor string, side Dir) {
	n, a := l.Node(id), l.Node(anchor)
	if n == nil || a == nil {
		return
	}
	nb, ab := n.Bounds(), a.GlobalBounds()
	switch side {
	case Right:
		n.Origin.X = ab.X + ab.W - nb.X
	case Left:
		n.Origin.X = ab.X - nb.W - nb.X
	case Down:
		n.Origin.Y = ab.Y + ab.H - nb.Y
	case Up:
		n.Origin.Y = ab.Y - nb.H - nb.Y
	}
}

// Segment is a run of pixels along the outer edge of a node, through which the
// cursor leaves in direction Dir. Both ends are inclusive local pixels.
type Segment struct {
	X1, Y1, X2, Y2 int
	Dir            Dir
}

// Barriers lists, in the local coordinates of node id, the edge segments where
// leaving the node enters another node for which connected reports true. It is
// what a backend that gets edge notifications (instead of polling the cursor)
// must watch.
func (l *Layout) Barriers(id string, connected func(nodeID string) bool) []Segment {
	n := l.Node(id)
	if n == nil {
		return nil
	}
	var out []Segment
	add := func(x, y int, d Dir) {
		if k := len(out) - 1; k >= 0 && out[k].Dir == d {
			sg := &out[k]
			if (d == Left || d == Right) && sg.X1 == x && sg.Y2+1 == y {
				sg.Y2 = y
				return
			}
			if (d == Up || d == Down) && sg.Y1 == y && sg.X2+1 == x {
				sg.X2 = x
				return
			}
		}
		out = append(out, Segment{x, y, x, y, d})
	}
	for _, m := range n.Monitors {
		r := m.Rect
		for d := Left; d <= Down; d++ {
			var xs, ys, n0 int
			var dx, dy int
			switch d {
			case Left:
				xs, ys, n0, dy = r.X, r.Y, r.H, 1
			case Right:
				xs, ys, n0, dy = r.X+r.W-1, r.Y, r.H, 1
			case Up:
				xs, ys, n0, dx = r.X, r.Y, r.W, 1
			default:
				xs, ys, n0, dx = r.X, r.Y+r.H-1, r.W, 1
			}
			for i := 0; i < n0; i++ {
				x, y := xs+i*dx, ys+i*dy
				if cr, ok := l.Neighbor(id, x, y, d); ok && (connected == nil || connected(cr.NodeID)) {
					add(x, y, d)
				}
			}
		}
	}
	return out
}
