package main

// Address entries of the GUI (Guido Cauli <guido.cauli@gmail.com>): the host
// and the port are typed in separate boxes, the port already holding its
// default, so an address is only the IP or the name of the other computer.

import (
	"errors"
	"net"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	mdapp "github.com/guidocauli/crosspointer/internal/app"
)

// Default ports.
const (
	defConnPort = "24800"
	defPairPort = "24801"
)

// hostOf returns the host part of HOST:PORT (or the whole text without a port).
func hostOf(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return strings.TrimSpace(addr)
}

func validPort(s string) error {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > 65535 {
		return errors.New("porta: un numero da 1 a 65535")
	}
	return nil
}

// newPortEntry is a narrow entry for a TCP port, filled with its value.
func newPortEntry(value string) *widget.Entry {
	e := widget.NewEntry()
	e.SetText(value)
	e.Validator = validPort
	return e
}

// fixedWidth gives an object a fixed width (its minimum height).
func fixedWidth(o fyne.CanvasObject, w float32) fyne.CanvasObject {
	return container.NewGridWrap(fyne.NewSize(w, o.MinSize().Height), o)
}

// hostPortRow lays out [host .......] porta [port].
func hostPortRow(host, port *widget.Entry) fyne.CanvasObject {
	return container.NewBorder(nil, nil, nil,
		container.NewHBox(widget.NewLabel("porta"), fixedWidth(port, 90)), host)
}

// joinAddr builds HOST:PORT. If the host was typed with a port anyway, that
// port wins and is copied into the port box.
func joinAddr(host, port *widget.Entry) (string, error) {
	h := strings.TrimSpace(host.Text)
	if h == "" {
		return "", errors.New("indirizzo mancante")
	}
	if err := validPort(port.Text); err != nil {
		return "", err
	}
	a, err := mdapp.NormalizeAddr(h, strings.TrimSpace(port.Text))
	if err != nil {
		return "", err
	}
	hh, pp, _ := net.SplitHostPort(a)
	if hh != h {
		host.SetText(hh)
		port.SetText(pp)
	}
	return a, nil
}

// listenAddr turns the port box into the listen address, keeping a host that
// the configuration names (an address to bind to).
func listenAddr(cur, port string) (string, error) {
	if err := validPort(port); err != nil {
		return "", err
	}
	h := ""
	if hh, _, err := net.SplitHostPort(cur); err == nil {
		h = hh
	}
	return net.JoinHostPort(h, strings.TrimSpace(port)), nil
}
