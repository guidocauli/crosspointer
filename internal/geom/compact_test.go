package geom

import "testing"

func mon(w, h int) []Monitor { return []Monitor{{Name: "m", Rect: Rect{W: w, H: h}}} }

func node(id string, x, y int) Node {
	return Node{ID: id, Origin: Point{X: x, Y: y}, Monitors: mon(1000, 500)}
}

func TestCompactClosesTheHole(t *testing.T) {
	l := &Layout{Nodes: []Node{node("s", 0, 0), node("a", 1000, 0), node("b", 2000, 0)}}
	c := l.Compact("s", func(id string) bool { return id == "b" })
	if len(c.Nodes) != 2 || c.Node("b").Origin != (Point{1000, 0}) {
		t.Fatalf("b should sit next to s: %+v", c.Nodes)
	}
	if l.Node("b").Origin.X != 2000 {
		t.Fatal("the full layout must not change")
	}
	if cr, ok := c.Neighbor("s", 999, 10, Right); !ok || cr.NodeID != "b" {
		t.Fatalf("cursor should pass to b: %v %v", cr, ok)
	}
}

func TestCompactKeepsAConnectedGroupAndItsShape(t *testing.T) {
	// s | a | b, and c under b: with a gone, b+c move together
	l := &Layout{Nodes: []Node{node("s", 0, 0), node("a", 1000, 0), node("b", 2000, 0), node("c", 2000, 500)}}
	c := l.Compact("s", func(id string) bool { return id != "a" })
	b, cc := c.Node("b"), c.Node("c")
	if b.Origin != (Point{1000, 0}) || cc.Origin != (Point{1000, 500}) {
		t.Fatalf("b/c = %v %v", b.Origin, cc.Origin)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestCompactNoChangeWhenNothingIsMissing(t *testing.T) {
	l := &Layout{Nodes: []Node{node("s", 0, 0), node("a", 1000, 0), node("b", 0, 500)}}
	c := l.Compact("s", func(string) bool { return true })
	for _, n := range l.Nodes {
		if c.Node(n.ID).Origin != n.Origin {
			t.Fatalf("%s moved", n.ID)
		}
	}
}

func TestCompactBlockOnTheOtherSideAndDiagonal(t *testing.T) {
	// a is on the left of s, b only touches a (below it): b must come to s without overlapping
	l := &Layout{Nodes: []Node{node("s", 0, 0), node("a", -1000, 0), node("b", -1000, 500), node("d", 5000, 4000)}}
	c := l.Compact("s", func(id string) bool { return id != "a" })
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(c.component(c.indexOf("s"))) != len(c.Nodes) {
		t.Fatalf("not all joined: %+v", c.Nodes)
	}
}

func (l *Layout) indexOf(id string) int {
	for i := range l.Nodes {
		if l.Nodes[i].ID == id {
			return i
		}
	}
	return -1
}
