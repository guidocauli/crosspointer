package main

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"
)

// selText is a read-only text box whose content can be selected with the mouse
// and copied (Ctrl+C or the context menu). Fyne's Label cannot do that.
type selText struct {
	widget.Entry
	want   string
	auto   bool // grow with the text (info boxes); false = fixed rows with scrolling (log)
	chars  int  // approximate characters per line, to estimate wrapped lines
	follow bool // keep the last line in view
}

// newSelText returns a box that grows to fit its text.
func newSelText() *selText {
	e := &selText{auto: true, chars: 78}
	e.init()
	e.Hide() // nothing to show until SetText gives some text
	return e
}

// newSelLog returns a fixed-height scrolling box that follows the end of the text.
func newSelLog(rows int) *selText {
	e := &selText{chars: 95, follow: true}
	e.init()
	e.SetMinRowsVisible(rows)
	return e
}

func (e *selText) init() {
	e.ExtendBaseWidget(e)
	e.MultiLine = true
	e.Wrapping = fyne.TextWrapWord
	// whatever happens (paste from the menu, drag and drop), the text is put back
	e.OnChanged = func(s string) {
		if s != e.want {
			e.Entry.SetText(e.want)
		}
	}
}

// SetText replaces the shown text.
func (e *selText) SetText(s string) {
	e.want = s
	if e.auto {
		rows := 0
		for _, l := range strings.Split(s, "\n") {
			rows += 1 + len([]rune(l))/e.chars
		}
		e.SetMinRowsVisible(max(1, rows))
		if s == "" {
			e.Hide()
		} else {
			e.Show()
		}
	}
	e.Entry.SetText(s)
	if e.follow {
		e.CursorRow = strings.Count(s, "\n")
		e.Refresh()
	}
}

// TypedRune ignores typing.
func (e *selText) TypedRune(rune) {}

// TypedKey allows movement and selection keys only.
func (e *selText) TypedKey(k *fyne.KeyEvent) {
	switch k.Name {
	case fyne.KeyBackspace, fyne.KeyDelete, fyne.KeyReturn, fyne.KeyEnter, fyne.KeyTab:
		return
	}
	e.Entry.TypedKey(k)
}

// TypedShortcut allows copy and select-all only.
func (e *selText) TypedShortcut(s fyne.Shortcut) {
	switch s.(type) {
	case *fyne.ShortcutCopy, *fyne.ShortcutSelectAll:
		e.Entry.TypedShortcut(s)
	}
}
