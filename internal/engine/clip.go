package engine

// Clipboard shared on paste (Guido Cauli <guido.cauli@gmail.com>): the
// computers tell each other only where the newest copy is; the text moves when
// an application pastes it, through the source, within clipTimeout.

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/guidocauli/crosspointer/internal/proto"
)

// clipTimeout bounds a paste that waits for the network.
const clipTimeout = 2 * time.Second

// clipRef names a copy: the node where it was made and its version there.
type clipRef struct {
	origin string
	seq    uint64
}

// clipWaiter matches the answers to the requests sent.
type clipWaiter struct {
	mu   sync.Mutex
	next uint32
	pend map[uint32]chan proto.ClipData
}

func (w *clipWaiter) add() (uint32, chan proto.ClipData) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pend == nil {
		w.pend = map[uint32]chan proto.ClipData{}
	}
	w.next++
	ch := make(chan proto.ClipData, 1)
	w.pend[w.next] = ch
	return w.next, ch
}

func (w *clipWaiter) drop(id uint32) {
	w.mu.Lock()
	delete(w.pend, id)
	w.mu.Unlock()
}

func (w *clipWaiter) deliver(d proto.ClipData) {
	w.mu.Lock()
	ch := w.pend[d.Req]
	delete(w.pend, d.Req)
	w.mu.Unlock()
	if ch != nil {
		ch <- d
	}
}

// ask sends a request with send and waits for its answer.
func (w *clipWaiter) ask(origin string, seq uint64, send func(proto.ClipRequest) error) (string, error) {
	id, ch := w.add()
	defer w.drop(id)
	if err := send(proto.ClipRequest{Req: id, Origin: origin, Seq: seq}); err != nil {
		return "", err
	}
	select {
	case d := <-ch:
		if !d.OK {
			if d.Err == "" {
				d.Err = "not available"
			}
			return "", errors.New("clipboard: " + d.Err)
		}
		return d.Text, nil
	case <-time.After(clipTimeout):
		return "", errors.New("clipboard: the computer that holds it did not answer in time")
	}
}

// clipAnswer builds the answer with the local text.
func clipAnswer(req uint32, text string, err error) proto.ClipData {
	switch {
	case err != nil:
		return proto.ClipData{Req: req, Err: err.Error()}
	case len(text) > proto.MaxClip:
		return proto.ClipData{Req: req, Err: fmt.Sprintf("too large (%d bytes, at most %d)", len(text), proto.MaxClip)}
	}
	return proto.ClipData{Req: req, OK: true, Text: text}
}
