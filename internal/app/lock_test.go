package app

import "testing"

func TestOneInstancePerConfigDir(t *testing.T) {
	d := t.TempDir()
	u1, err := lockDir(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockDir(d); err == nil {
		t.Fatal("second instance allowed")
	}
	u1()
	u2, err := lockDir(d)
	if err != nil {
		t.Fatalf("lock not released: %v", err)
	}
	u2()
}
