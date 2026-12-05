package ei

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startServer builds testdata/eis_server.c against libeis and runs it.
func startServer(t *testing.T, mode string) (sock string, lines chan string, cmd *exec.Cmd) {
	t.Helper()
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc non disponibile")
	}
	if exec.Command("pkg-config", "--exists", "libeis-1.0").Run() != nil {
		t.Skip("libeis non disponibile")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "eis_server")
	flags, _ := exec.Command("pkg-config", "--cflags", "--libs", "libeis-1.0").Output()
	args := append([]string{"-o", bin, "testdata/eis_server.c"}, strings.Fields(string(flags))...)
	if out, err := exec.Command("gcc", args...).CombinedOutput(); err != nil {
		t.Fatalf("gcc: %v\n%s", err, out)
	}
	sock = filepath.Join(dir, "eis")
	cmd = exec.Command(bin, sock, mode)
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+dir)
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	lines = make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	select {
	case l := <-lines:
		if l != "READY" {
			t.Fatalf("server: %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server non pronto")
	}
	return sock, lines, cmd
}

func want(t *testing.T, lines chan string, prefix string) string {
	t.Helper()
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("server terminato prima di %q", prefix)
			}
			if strings.HasPrefix(l, prefix) {
				return l
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout in attesa di %q", prefix)
		}
	}
}

func TestSender(t *testing.T) {
	sock, lines, _ := startServer(t, "sender")
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Connect(conn, Sender, "crosspointer-test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.WaitReady(5*time.Second, ifPointer, ifButton); err != nil {
		t.Fatal(err)
	}
	if r := c.Regions(); len(r) != 1 || r[0].W != 1920 || r[0].H != 1080 {
		t.Fatalf("regioni: %+v", r)
	}
	if !c.HasAbsolute() {
		t.Fatal("manca il puntatore assoluto")
	}
	if err := c.MotionRelative(4, -2.5); err != nil {
		t.Fatal(err)
	}
	if l := want(t, lines, "MOTION"); l != "MOTION 4.00 -2.50" {
		t.Fatal(l)
	}
	if err := c.MotionAbsolute(100, 200); err != nil {
		t.Fatal(err)
	}
	if l := want(t, lines, "ABS"); l != "ABS 100.00 200.00" {
		t.Fatal(l)
	}
	if err := c.Button(0x110, true); err != nil {
		t.Fatal(err)
	}
	if l := want(t, lines, "BUTTON"); l != "BUTTON 272 1" {
		t.Fatal(l)
	}
	if err := c.Button(0x110, false); err != nil {
		t.Fatal(err)
	}
	want(t, lines, "BUTTON 272 0")
	if err := c.ScrollDiscrete(0, -120); err != nil {
		t.Fatal(err)
	}
	if l := want(t, lines, "SCROLL"); l != "SCROLL 0 -120" {
		t.Fatal(l)
	}
	if !c.HasKeyboard() {
		t.Fatal("manca la tastiera")
	}
	if err := c.Key(30, true); err != nil {
		t.Fatal(err)
	}
	if l := want(t, lines, "KEY"); l != "KEY 30 1" {
		t.Fatal(l)
	}
	if err := c.Key(30, false); err != nil {
		t.Fatal(err)
	}
	want(t, lines, "KEY 30 0")
}

func TestReceiver(t *testing.T) {
	sock, _, _ := startServer(t, "receiver")
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Connect(conn, Receiver, "crosspointer-test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got := func() Event {
		select {
		case e := <-c.Events():
			return e
		case <-time.After(5 * time.Second):
			t.Fatal("timeout evento")
		}
		return Event{}
	}
	if e := got(); e.Kind != Motion || e.X != 5.5 || e.Y != -3.25 {
		t.Fatalf("motion: %+v", e)
	}
	if e := got(); e.Kind != Button || e.Button != 0x110 || !e.Down {
		t.Fatalf("button giù: %+v", e)
	}
	if e := got(); e.Kind != Button || e.Down {
		t.Fatalf("button su: %+v", e)
	}
	if e := got(); e.Kind != ScrollDiscrete || e.Y != 120 {
		t.Fatalf("scroll: %+v", e)
	}
	if e := got(); e.Kind != Key || e.Button != 30 || !e.Down {
		t.Fatalf("tasto giù: %+v", e)
	}
	if e := got(); e.Kind != Key || e.Button != 30 || e.Down {
		t.Fatalf("tasto su: %+v", e)
	}
}
