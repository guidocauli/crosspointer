package app

import (
	"sort"
	"time"

	"github.com/guidocauli/crosspointer/internal/engine"
	"github.com/guidocauli/crosspointer/internal/geom"
	"github.com/guidocauli/crosspointer/internal/input"
	"github.com/guidocauli/crosspointer/internal/secure"
)

// Host is what is remembered about an enrolled computer between runs: the data
// the "Computer" list and the layout editor show even while it is offline.
type Host struct {
	NodeID   string         `json:"node_id"`
	Name     string         `json:"name"`
	FP       string         `json:"fingerprint"`
	Addr     string         `json:"addr,omitempty"`
	LastSeen time.Time      `json:"last_seen"`
	Monitors []geom.Monitor `json:"monitors,omitempty"`
}

// HostView is one row of the enrollment list.
type HostView struct {
	Host
	Online bool
}

// NoteHosts records the connected peers (monitors, address, last contact) and
// reports whether anything worth saving changed.
func (c *Config) NoteHosts(peers []engine.PeerInfo, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := false
	for _, p := range peers {
		if p.FP == "" {
			continue
		}
		i := -1
		for k := range c.Hosts {
			if c.Hosts[k].FP == p.FP {
				i = k
			}
		}
		if i < 0 {
			c.Hosts = append(c.Hosts, Host{FP: p.FP})
			i = len(c.Hosts) - 1
			changed = true
		}
		h := &c.Hosts[i]
		if h.NodeID != p.ID || h.Name != p.Name || h.Addr != p.Addr || !sameMonitors(h.Monitors, p.Monitors) {
			h.NodeID, h.Name, h.Addr = p.ID, p.Name, p.Addr
			h.Monitors = append([]geom.Monitor(nil), p.Monitors...)
			changed = true
		}
		if now.Sub(h.LastSeen) > time.Minute {
			changed = true
		}
		h.LastSeen = now
	}
	return changed
}

func sameMonitors(a, b []geom.Monitor) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Enrolled lists the trusted computers (the enrollment list), joined with what
// is known about each. online maps node ids to their connection state.
func (c *Config) Enrolled(trust *secure.Trust, online map[string]bool) []HostView {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []HostView
	for _, fp := range trust.List() {
		v := HostView{Host: Host{FP: fp, Name: trust.Name(fp)}}
		for _, h := range c.Hosts {
			if h.FP == fp {
				v.Host = h
				if v.Name == "" {
					v.Name = trust.Name(fp)
				}
			}
		}
		v.Online = v.NodeID != "" && online[v.NodeID]
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ForgetHost drops the host record of fp and returns its node id ("" if
// unknown). The layout is not touched: while a Source runs, the layout belongs
// to it.
func (c *Config) ForgetHost(fp string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := ""
	kept := c.Hosts[:0]
	for _, h := range c.Hosts {
		if h.FP == fp {
			id = h.NodeID
			continue
		}
		kept = append(kept, h)
	}
	c.Hosts = kept
	return id
}

// DropNode removes a node from the saved layout (only valid while no Source runs).
func (c *Config) DropNode(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	nodes := make([]geom.Node, 0, len(c.Layout.Nodes))
	for _, n := range c.Layout.Nodes {
		if n.ID != id {
			nodes = append(nodes, n)
		}
	}
	c.Layout.Nodes = nodes
}

// DetectLocalMonitors asks the configured input backend for this computer's
// screens, without starting any capture.
func (c *Config) DetectLocalMonitors() ([]geom.Monitor, string, error) {
	mons, err := c.ScreenMonitors()
	if err != nil {
		return nil, "", err
	}
	be, err := input.New(input.Options{Backend: c.Backend, Monitors: mons, Role: c.Role})
	if err != nil {
		return nil, "", err
	}
	defer be.Close()
	ms, err := be.Monitors()
	return ms, be.Name(), err
}

// SetLayout stores the layout the running Source reports.
func (c *Config) SetLayout(l *geom.Layout) {
	c.mu.Lock()
	c.Layout = *l
	c.mu.Unlock()
}
