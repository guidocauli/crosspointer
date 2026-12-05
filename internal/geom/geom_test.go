package geom

import "testing"

func twoNodes() *Layout {
	return &Layout{Nodes: []Node{
		{ID: "a", Monitors: []Monitor{{Name: "A1", Rect: Rect{0, 0, 1920, 1080}}}},
		// b is shorter and placed to the right of a, aligned to the bottom
		{ID: "b", Origin: Point{1920, 380}, Monitors: []Monitor{{Name: "B1", Rect: Rect{0, 0, 1280, 700}}}},
	}}
}

func TestNeighborAlignment(t *testing.T) {
	l := twoNodes()
	// leaving a on the right edge inside the span shared with b
	cr, ok := l.Neighbor("a", 1919, 500, Right)
	if !ok || cr.NodeID != "b" || cr.X != 0 || cr.Y != 120 {
		t.Fatalf("got %+v %v", cr, ok)
	}
	// above the shared span: no crossing
	if _, ok := l.Neighbor("a", 1919, 100, Right); ok {
		t.Fatal("crossing outside the shared span")
	}
	// coming back
	cr, ok = l.Neighbor("b", 0, 120, Left)
	if !ok || cr.NodeID != "a" || cr.X != 1919 || cr.Y != 500 {
		t.Fatalf("got %+v %v", cr, ok)
	}
}

func TestEdgeDirs(t *testing.T) {
	l := twoNodes()
	d := l.EdgeDirs("a", 1919, 0)
	if len(d) != 2 || d[0] != Right || d[1] != Up {
		t.Fatalf("got %v", d)
	}
	if len(l.EdgeDirs("a", 500, 500)) != 0 {
		t.Fatal("interior pixel reported as edge")
	}
}

func TestInternalMonitorsAreNotEdges(t *testing.T) {
	l := &Layout{Nodes: []Node{{ID: "a", Monitors: []Monitor{
		{Rect: Rect{0, 0, 100, 100}}, {Rect: Rect{100, 0, 100, 100}},
	}}}}
	if len(l.EdgeDirs("a", 99, 50)) != 0 {
		t.Fatal("border between two monitors of one node must not be an edge")
	}
}

func TestValidateOverlap(t *testing.T) {
	l := twoNodes()
	l.Node("b").Origin = Point{1000, 0}
	if l.Validate() == nil {
		t.Fatal("overlap not detected")
	}
	if err := twoNodes().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSnapAdjacent(t *testing.T) {
	l := twoNodes()
	l.Node("b").Origin = Point{2500, 380}
	l.SnapAdjacent("b", "a", Right)
	if l.Node("b").Origin.X != 1920 {
		t.Fatalf("origin %+v", l.Node("b").Origin)
	}
	l.SnapAdjacent("b", "a", Left)
	if l.Node("b").Origin.X != -1280 {
		t.Fatalf("origin %+v", l.Node("b").Origin)
	}
}

func TestBarriers(t *testing.T) {
	l := &Layout{Nodes: []Node{
		{ID: "a", Monitors: []Monitor{{Rect: Rect{W: 1000, H: 800}}, {Rect: Rect{X: 1000, W: 1000, H: 500}}}},
		{ID: "b", Origin: Point{X: 2000, Y: 100}, Monitors: []Monitor{{Rect: Rect{W: 800, H: 600}}}},
		{ID: "c", Origin: Point{X: 0, Y: -300}, Monitors: []Monitor{{Rect: Rect{W: 500, H: 300}}}},
	}}
	all := func(string) bool { return true }
	got := l.Barriers("a", all)
	want := []Segment{
		{1999, 100, 1999, 499, Right}, // b faces the second monitor from y=100 to its bottom edge (500)
		{0, 0, 499, 0, Up},            // c sits above the first 500 pixels
	}
	if len(got) != len(want) {
		t.Fatalf("barriers: %+v", got)
	}
	seen := map[Segment]bool{}
	for _, s := range got {
		seen[s] = true
	}
	for _, w := range want {
		if !seen[w] {
			t.Errorf("missing %+v in %+v", w, got)
		}
	}
	// only connected computers count
	if bs := l.Barriers("a", func(id string) bool { return id == "c" }); len(bs) != 1 || bs[0].Dir != Up {
		t.Errorf("filtered: %+v", bs)
	}
	if bs := l.Barriers("a", func(string) bool { return false }); len(bs) != 0 {
		t.Errorf("none connected: %+v", bs)
	}
}
