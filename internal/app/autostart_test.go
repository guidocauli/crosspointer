//go:build linux

package app

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAutostartXDG(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // no systemctl: the XDG entry
	if a, err := GetAutostart(); err != nil || a.Enabled {
		t.Fatalf("nothing yet: %+v %v", a, err)
	}
	cmd := []string{"/opt/Cross Pointer/crosspointer", "--background", `odd"arg$`}
	if err := SetAutostart(true, cmd); err != nil {
		t.Fatal(err)
	}
	a, err := GetAutostart()
	if err != nil || !a.Enabled || !reflect.DeepEqual(a.Command, cmd) {
		t.Fatalf("read back %+v %v", a, err)
	}
	b, _ := os.ReadFile(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "autostart", "crosspointer.desktop"))
	if !strings.Contains(string(b), "Type=Application") || !strings.Contains(string(b), "Guido Cauli") {
		t.Fatalf("entry:\n%s", b)
	}
	if err := SetAutostart(false, nil); err != nil {
		t.Fatal(err)
	}
	if a, _ := GetAutostart(); a.Enabled {
		t.Fatal("still enabled")
	}
	if err := SetAutostart(false, nil); err != nil {
		t.Fatal("removing twice must be fine")
	}
}

func TestSystemdUnitText(t *testing.T) {
	u := unitText([]string{"/opt/Cross Pointer/crosspointer", "--background", "100%$x"})
	for _, want := range []string{
		`ExecStart="/opt/Cross Pointer/crosspointer" "--background" "100%%$$x"`,
		"WantedBy=default.target", "RestartPreventExitStatus=3", "RestartSec=5", "Guido Cauli",
	} {
		if !strings.Contains(u, want) {
			t.Fatalf("missing %q in:\n%s", want, u)
		}
	}
}

func TestSystemdUnitReadBack(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	cmd := []string{"/opt/Cross Pointer/crosspointer", "--background", `100%$x"y\z`}
	p, _ := unitFile()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte(unitText(cmd)), 0o644)
	a, err := GetAutostart()
	if err != nil || !a.Enabled || !reflect.DeepEqual(a.Command, cmd) {
		t.Fatalf("%+v %v", a, err)
	}
	if err := SetAutostart(false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("unit not removed")
	}
}
