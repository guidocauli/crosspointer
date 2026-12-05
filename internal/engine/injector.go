package engine

import "sync"

// injector runs the input injection of a client on its own goroutine, in order
// (Guido Cauli <guido.cauli@gmail.com>). A backend can be slow to inject (Core:WM
// answers once per frame): while it works, the motion that arrives is added
// into a single pending move instead of piling up, so the cursor follows the
// mouse instead of lagging behind it. Buttons, wheel and keys keep their order.
type injector struct {
	mu    sync.Mutex
	cond  *sync.Cond
	q     []injItem
	busy  bool
	moveF func(dx, dy int)
}

type injItem struct {
	fn     func()
	move   bool
	dx, dy int
}

func (j *injector) init() { j.cond = sync.NewCond(&j.mu) }

// move queues a motion, merged with a motion still waiting at the end of the queue.
func (j *injector) move(dx, dy int, f func(dx, dy int)) {
	j.mu.Lock()
	j.moveF = f
	if n := len(j.q); n > 0 && j.q[n-1].move {
		j.q[n-1].dx += dx
		j.q[n-1].dy += dy
	} else {
		j.q = append(j.q, injItem{move: true, dx: dx, dy: dy})
	}
	j.cond.Broadcast()
	j.mu.Unlock()
}

// do queues an action after everything already queued.
func (j *injector) do(f func()) {
	j.mu.Lock()
	j.q = append(j.q, injItem{fn: f})
	j.cond.Broadcast()
	j.mu.Unlock()
}

// wait returns once everything queued so far has been injected.
func (j *injector) wait() {
	j.mu.Lock()
	for len(j.q) > 0 || j.busy {
		j.cond.Wait()
	}
	j.mu.Unlock()
}

func (j *injector) run() {
	for {
		j.mu.Lock()
		for len(j.q) == 0 {
			j.cond.Wait()
		}
		it := j.q[0]
		j.q = j.q[1:]
		j.busy = true
		f := j.moveF
		j.mu.Unlock()
		if it.move {
			if it.dx != 0 || it.dy != 0 {
				f(it.dx, it.dy)
			}
		} else {
			it.fn()
		}
		j.mu.Lock()
		j.busy = false
		j.cond.Broadcast()
		j.mu.Unlock()
	}
}
