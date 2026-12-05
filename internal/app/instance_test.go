package app

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestOneInstancePerSystem(t *testing.T) {
	t.Setenv("CROSSPOINTER_INSTANCE", "crosspointer-test-"+strings.ReplaceAll(t.Name(), "/", "-"))
	in, err := AcquireInstance(KindGUI)
	if err != nil {
		t.Fatal(err)
	}
	shown := make(chan bool, 1)
	in.OnShow(func() { shown <- true })

	_, err = AcquireInstance(KindDaemon)
	var ar *AlreadyRunning
	if !errors.As(err, &ar) {
		t.Fatalf("a second copy must be refused: %v", err)
	}
	if ar.Kind != KindGUI || ar.PID == "" {
		t.Fatalf("the refusal should say who runs: %+v", ar)
	}
	if !AskShow() {
		t.Fatal("the running GUI did not answer")
	}
	select {
	case <-shown:
	case <-time.After(2 * time.Second):
		t.Fatal("the running GUI was not asked to show itself")
	}
	in.Release()
	in2, err := AcquireInstance(KindDaemon)
	if err != nil {
		t.Fatalf("lock not freed: %v", err)
	}
	in2.Release()
}

// The lock is freed when the process holding it dies (no stale lock).
func TestInstanceFreedOnExit(t *testing.T) {
	if os.Getenv("CP_HOLD") == "1" {
		_, _ = AcquireInstance(KindDaemon)
		os.Exit(0)
	}
	name := "crosspointer-test-exit"
	cmd := exec.Command(os.Args[0], "-test.run=TestInstanceFreedOnExit")
	cmd.Env = append(os.Environ(), "CP_HOLD=1", "CROSSPOINTER_INSTANCE="+name)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CROSSPOINTER_INSTANCE", name)
	in, err := AcquireInstance(KindDaemon)
	if err != nil {
		t.Fatalf("stale lock after the holder exited: %v", err)
	}
	in.Release()
}
