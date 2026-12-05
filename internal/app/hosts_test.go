package app

import (
	"testing"
	"time"

	"github.com/guidocauli/crosspointer/internal/engine"
	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/secure"
)

func TestHostsLifecycle(t *testing.T) {
	dir := t.TempDir()
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := secure.LoadTrust(dir)
	_ = tr.Add("AAAA", "laptop")
	_ = tr.Add("BBBB", "desk")
	mons := []geom.Monitor{{Name: "a", Rect: geom.Rect{W: 1920, H: 1080}}, {Name: "b", Rect: geom.Rect{X: 1920, W: 1280, H: 1024}}}
	now := time.Now()
	cfg.Layout.Nodes = []geom.Node{{ID: "n1", Name: "laptop", Monitors: mons}, {ID: "n2", Name: "desk"}}

	// unseen hosts are listed from the trust store alone
	v := cfg.Enrolled(tr, nil)
	if len(v) != 2 || v[0].Online || v[0].NodeID != "" {
		t.Fatalf("enrolled before any contact: %+v", v)
	}
	if !cfg.NoteHosts([]engine.PeerInfo{{ID: "n1", Name: "laptop", Addr: "10.0.0.2:1", FP: "AAAA", Monitors: mons}}, now) {
		t.Fatal("first contact must report a change")
	}
	if cfg.NoteHosts([]engine.PeerInfo{{ID: "n1", Name: "laptop", Addr: "10.0.0.2:1", FP: "AAAA", Monitors: mons}}, now.Add(time.Second)) {
		t.Fatal("identical data a second later must not ask to save again")
	}
	v = cfg.Enrolled(tr, map[string]bool{"n1": true})
	if v[0].Name != "laptop" || !v[0].Online || len(v[0].Monitors) != 2 {
		t.Fatalf("online host first with its monitors: %+v", v)
	}
	if v[1].Online {
		t.Fatalf("unseen host must be offline: %+v", v[1])
	}

	// survives a restart
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	cfg2, _ := LoadConfig(dir)
	for _, h := range cfg2.Enrolled(tr, nil) {
		if h.FP == "AAAA" && (len(h.Monitors) != 2 || h.LastSeen.IsZero()) {
			t.Fatalf("hosts not persisted: %+v", h)
		}
	}

	// removal forgets the host and its node
	if id := cfg.ForgetHost("AAAA"); id != "n1" {
		t.Fatalf("forget returned %q", id)
	}
	cfg.DropNode("n1")
	if len(cfg.Layout.Nodes) != 1 || cfg.Layout.Nodes[0].ID != "n2" || len(cfg.Hosts) != 0 {
		t.Fatalf("not forgotten: %+v %+v", cfg.Layout.Nodes, cfg.Hosts)
	}
}
