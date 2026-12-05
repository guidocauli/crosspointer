package geom

// Compact returns the layout the cursor actually travels on: only the node
// self and the nodes for which present reports true (Guido Cauli
// <guido.cauli@gmail.com>). When a computer leaves, the ones that were joined
// to the rest only through it are moved, as a block, next to the main group, so
// the remaining screens close up instead of leaving a hole in the coordinates.
// The receiver is not modified: the full layout keeps every computer in the
// place the user gave it, and a computer that comes back finds its seat again.
func (l *Layout) Compact(self string, present func(id string) bool) *Layout {
	c := &Layout{}
	for _, n := range l.Clone().Nodes {
		if n.ID == self || (present != nil && present(n.ID)) {
			c.Nodes = append(c.Nodes, n)
		}
	}
	main := -1
	for i := range c.Nodes {
		if c.Nodes[i].ID == self {
			main = i
		}
	}
	if main < 0 || len(c.Nodes) < 2 {
		return c
	}
	for {
		comp := c.component(main)
		if len(comp) == len(c.Nodes) {
			return c
		}
		in := map[int]bool{}
		for _, i := range comp {
			in[i] = true
		}
		// the group to move: the connected block that is closest to the main one
		var rest []int
		for i := range c.Nodes {
			if !in[i] {
				rest = append(rest, i)
			}
		}
		block := c.component(rest[0])
		dx, dy := c.attach(comp, block)
		for _, i := range block {
			c.Nodes[i].Origin.X += dx
			c.Nodes[i].Origin.Y += dy
		}
	}
}

// rects returns the global rectangles of the monitors of the given nodes.
func (l *Layout) rects(idx []int) []Rect {
	var out []Rect
	for _, i := range idx {
		n := &l.Nodes[i]
		for _, m := range n.Monitors {
			out = append(out, m.Rect.Translate(n.Origin.X, n.Origin.Y))
		}
	}
	return out
}

// touches reports whether two rectangles share a stretch of edge.
func touches(a, b Rect) bool {
	ox := min(a.X+a.W, b.X+b.W) - max(a.X, b.X)
	oy := min(a.Y+a.H, b.Y+b.H) - max(a.Y, b.Y)
	return (ox > 0 && (a.Y+a.H == b.Y || b.Y+b.H == a.Y)) ||
		(oy > 0 && (a.X+a.W == b.X || b.X+b.W == a.X))
}

// component returns the indexes of the nodes joined (by touching monitors) to node start.
func (l *Layout) component(start int) []int {
	seen := map[int]bool{start: true}
	order := []int{start}
	for k := 0; k < len(order); k++ {
		ra := l.rects(order[k : k+1])
		for j := range l.Nodes {
			if seen[j] {
				continue
			}
			rb := l.rects([]int{j})
			if anyTouch(ra, rb) {
				seen[j] = true
				order = append(order, j)
			}
		}
	}
	return order
}

func anyTouch(a, b []Rect) bool {
	for _, x := range a {
		for _, y := range b {
			if touches(x, y) {
				return true
			}
		}
	}
	return false
}

func anyOverlap(a, b []Rect) bool {
	for _, x := range a {
		for _, y := range b {
			if x.Intersects(y) {
				return true
			}
		}
	}
	return false
}

func moved(rs []Rect, dx, dy int) []Rect {
	out := make([]Rect, len(rs))
	for i, r := range rs {
		out[i] = r.Translate(dx, dy)
	}
	return out
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// attach finds the smallest translation that puts block against the group main
// without overlapping it.
func (l *Layout) attach(main, block []int) (int, int) {
	mr, br := l.rects(main), l.rects(block)
	best, bdx, bdy := -1, 0, 0
	try := func(dx, dy int) {
		mv := moved(br, dx, dy)
		if anyOverlap(mv, mr) || !anyTouch(mv, mr) {
			return
		}
		if cost := abs(dx) + abs(dy); best < 0 || cost < best {
			best, bdx, bdy = cost, dx, dy
		}
	}
	for _, a := range br {
		for _, b := range mr {
			for _, dx := range []int{b.X + b.W - a.X, b.X - a.W - a.X} { // beside it
				for _, dy := range []int{0, b.Y - a.Y, b.Y + b.H - a.Y - a.H} {
					try(dx, dy)
				}
			}
			for _, dy := range []int{b.Y + b.H - a.Y, b.Y - a.H - a.Y} { // above or below it
				for _, dx := range []int{0, b.X - a.X, b.X + b.W - a.X - a.W} {
					try(dx, dy)
				}
			}
		}
	}
	if best >= 0 {
		return bdx, bdy
	}
	// last resort: to the right of everything
	var all Rect
	for _, r := range mr {
		all = all.Union(r)
	}
	var bb Rect
	for _, r := range br {
		bb = bb.Union(r)
	}
	return all.X + all.W - bb.X, 0
}
