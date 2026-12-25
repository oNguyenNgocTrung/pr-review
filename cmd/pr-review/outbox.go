package main

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	// maxQueued is how many lines wait for a stderr that takes no output. It is
	// several times what a Round writes.
	maxQueued = 200
	// patience is how long the command waits for what is queued before it prints
	// something else or ends.
	patience = time.Second
)

// outbox writes to a display on a goroutine of its own, so that a stderr that
// takes no output, such as a paused terminal or a full pipe, holds up nobody who
// has something to show. Its methods but the waiting ones return at once.
type outbox struct {
	mu        sync.Mutex
	queue     []entry
	busySince time.Time     // of the write under way; zero when there is none
	held      int           // above 0: no sign of life, see hold
	more      chan struct{} // holds an element when the queue may have entries
	closed    bool
}

// entry is one thing to do in turn. Exactly one of the fields is set.
type entry struct {
	line    string        // that stays
	life    string        // a sign of life
	dropped int           // so many lines are missing here
	reached chan struct{} // erase the sign of life, then close this
}

func newOutbox(d display) *outbox {
	o := &outbox{more: make(chan struct{}, 1)}
	go o.write(d)
	return o
}

// close ends the goroutine once the queue is written. What is added later is
// dropped.
func (o *outbox) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
	close(o.more)
}

func (o *outbox) write(d display) {
	for range o.more {
		for {
			e, ok := o.next()
			if !ok {
				break
			}
			switch {
			case e.reached != nil:
				d.clear()
				close(e.reached)
			case e.dropped > 0:
				d.line(labelled("progress", count(e.dropped, "line")+" not shown: standard error took no output"))
			case e.life != "":
				d.life(e.life)
			default:
				d.line(e.line)
			}
		}
	}
}

// next takes the first entry off the queue. The one before it is done.
func (o *outbox) next() (e entry, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.busySince = time.Time{}
	if len(o.queue) == 0 {
		return entry{}, false
	}
	e, o.queue = o.queue[0], o.queue[1:]
	o.busySince = time.Now()
	return e, true
}

// add puts e at the end of the queue. o.mu is held.
func (o *outbox) add(e entry) {
	if o.closed {
		if e.reached != nil {
			close(e.reached)
		}
		return
	}
	o.queue = append(o.queue, e)
	select {
	case o.more <- struct{}{}:
	default:
	}
}

// line has a line written that stays, or counts it when too many wait.
func (o *outbox) line(text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if n := len(o.queue); n >= maxQueued {
		if last := &o.queue[n-1]; last.dropped > 0 {
			last.dropped++
		} else {
			o.add(entry{dropped: 1})
		}
		return
	}
	o.add(entry{line: text})
}

// life has a sign of life written, unless something else is on its way: it is
// of no use later.
func (o *outbox) life(text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.held == 0 && len(o.queue) == 0 && o.busySince.IsZero() {
		o.add(entry{life: text})
	}
}

// mark has the sign of life erased. The channel is closed once that is done, and
// all that was queued before.
func (o *outbox) mark() (reached chan struct{}) {
	reached = make(chan struct{})
	o.mu.Lock()
	defer o.mu.Unlock()
	o.add(entry{reached: reached})
	return reached
}

// settle has the sign of life erased and waits until all is written, but not
// long: when stderr has been taking nothing for a while already, not at all.
func (o *outbox) settle() {
	reached := o.mark()
	o.mu.Lock()
	stuck := !o.busySince.IsZero() && time.Since(o.busySince) >= patience
	o.mu.Unlock()
	if stuck {
		return
	}
	select {
	case <-reached:
	case <-time.After(patience):
	}
}

// hold is settle, and keeps signs of life away until release is called.
func (o *outbox) hold() (release func()) {
	o.mu.Lock()
	o.held++
	o.mu.Unlock()
	o.settle()
	return func() {
		o.mu.Lock()
		o.held--
		o.mu.Unlock()
	}
}

// insist writes a line however many wait, and waits until it is written, as long
// as it takes. Once ctx is done it does not wait long.
func (o *outbox) insist(ctx context.Context, text string) error {
	o.mu.Lock()
	o.add(entry{line: text})
	o.mu.Unlock()
	reached := o.mark()
	select {
	case <-reached:
		return nil
	case <-ctx.Done():
	}
	select {
	case <-reached:
		return nil
	case <-time.After(patience):
		return fmt.Errorf("standard error takes no output: %w", ctx.Err())
	}
}
