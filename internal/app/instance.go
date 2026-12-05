package app

// One CrossPointer per system (Guido Cauli <guido.cauli@gmail.com>): the GUI
// and the crosspointerd service, whatever the user, configuration or context,
// take the same lock when they start. Two copies would fight over the mouse,
// the keyboard and the ports, and with the same identity they would keep
// replacing each other's connection at the source.
//
// The holder also answers on a small local channel: a second copy learns who
// is running, and a second GUI asks the first one to show its window.

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// Instance kinds.
const (
	KindGUI    = "gui"
	KindDaemon = "daemon"
)

// Instance is the lock held by the running copy.
type Instance struct {
	ln      net.Listener
	release func()
	kind    string
	mu      sync.Mutex
	onShow  func()
}

// AlreadyRunning is returned when another copy holds the lock.
type AlreadyRunning struct {
	Kind string // gui or daemon ("" if it did not say)
	PID  string
}

func (e *AlreadyRunning) Error() string {
	who := "another copy"
	switch e.Kind {
	case KindGUI:
		who = "the CrossPointer window"
	case KindDaemon:
		who = "the crosspointerd service"
	}
	if e.PID != "" {
		who += " (pid " + e.PID + ")"
	}
	return "CrossPointer is already running on this system: " + who + ". Only one copy may run at a time: use that one, or stop it first (systemctl --user stop 'crosspointerd@*' for the service)"
}

// AcquireInstance takes the system-wide lock for a copy of the given kind.
func AcquireInstance(kind string) (*Instance, error) {
	if os.Getenv("CROSSPOINTER_INSTANCE") == "-" { // tests that run several copies on one machine
		return &Instance{kind: kind}, nil
	}
	ln, release, err := lockSystem()
	if err != nil {
		if ar, ok := err.(*AlreadyRunning); ok {
			ar.Kind, ar.PID = askHolder("who")
		}
		return nil, err
	}
	in := &Instance{ln: ln, release: release, kind: kind}
	if ln != nil {
		go in.serve()
	}
	return in, nil
}

// OnShow sets what to do when a second GUI asks this copy to show itself.
func (in *Instance) OnShow(f func()) {
	in.mu.Lock()
	in.onShow = f
	in.mu.Unlock()
}

// Release frees the lock (it is freed anyway when the process ends).
func (in *Instance) Release() {
	if in == nil {
		return
	}
	if in.ln != nil {
		_ = in.ln.Close()
	}
	if in.release != nil {
		in.release()
	}
}

// AskShow asks the running copy to show its window; it reports whether it did.
func AskShow() bool {
	k, _ := askHolder("show")
	return k == KindGUI
}

func (in *Instance) serve() {
	for {
		c, err := in.ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			cmd, _ := bufio.NewReader(c).ReadString('\n')
			in.mu.Lock()
			show := in.onShow
			in.mu.Unlock()
			if strings.TrimSpace(cmd) == "show" && show != nil {
				show()
			}
			fmt.Fprintf(c, "%s %d\n", in.kind, os.Getpid())
		}()
	}
}

// askHolder sends a command to the running copy and returns its kind and pid.
func askHolder(cmd string) (string, string) {
	c, err := dialHolder()
	if err != nil {
		return "", ""
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	fmt.Fprintln(c, cmd)
	line, _ := bufio.NewReader(c).ReadString('\n')
	f := strings.Fields(line)
	if len(f) != 2 {
		return "", ""
	}
	return f[0], f[1]
}
