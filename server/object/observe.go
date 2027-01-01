// SPDX-License-Identifier: MIT

package object

import (
	"slices"
	"sync"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/guard"
)

// ChangeQueue is how many changes wait at most for one function registered
// with Device.Observe. One more is dropped and counted (ChangesDropped).
const ChangeQueue = 256

// observer delivers the changes to one function of Device.Observe, one at
// a time and in order, on a goroutine that exists only while there are
// changes to deliver: the goroutine that made a change (the server's or
// the application's) queues it and goes on.
type observer struct {
	d  *Device
	fn Notifier

	mu      sync.Mutex
	q       []Change
	running bool
	stopped bool
}

// Observe registers fn for every change of every object, the Device
// included, until cancel is called.
//
// fn runs on a goroutine of its own, one change at a time, in the order the
// changes were made. The goroutine that made a change queues it without
// waiting, so fn may block, read and write any object, the one that changed
// included, and close the server; by the time it runs, the object may have
// changed again. While fn is slower than the changes, its queue fills
// (ChangeQueue), and a change that does not fit is dropped and counted
// (ChangesDropped): fn then reads the objects it follows again. Functions
// registered apart have a queue and a goroutine each and may run at the same
// time. A fn that panics or calls runtime.Goexit loses that change only;
// the server that serves the Device reports it as a callback diagnostic.
//
// cancel does not wait, and drops what is queued: after it at most one more
// change reaches fn, one whose delivery had begun, also when fn itself had
// not been entered yet. The server's Close does not end the delivery, which belongs to
// the Device.
func (d *Device) Observe(fn Notifier) (cancel func()) {
	o := &observer{d: d, fn: fn}
	d.omu.Lock()
	d.observers = append(slices.Clone(d.observers), o)
	d.omu.Unlock()
	return func() {
		d.omu.Lock()
		d.observers = slices.DeleteFunc(slices.Clone(d.observers), func(x *observer) bool { return x == o })
		d.omu.Unlock()
		o.mu.Lock()
		o.stopped, o.q = true, nil
		o.mu.Unlock()
	}
}

// ChangesDropped returns how many changes were not delivered to a function
// registered with Observe because its queue (ChangeQueue) was full.
func (d *Device) ChangesDropped() uint64 { return d.dropped.Load() }

// changeSink is what the server's Runtime implements to learn of a change
// at once, on the goroutine that made it. It never blocks.
type changeSink interface{ Changed(c Change) }

// removalSink is what the server's Runtime implements to learn at once of an
// object that left the Device.
type removalSink interface {
	ObjectRemoved(id bacnet.ObjectIdentifier, o Object)
}

// detachUser is what the server's Runtime implements to be given detach
// when the Device is bound: Detach for one object, not for whichever has
// the identifier.
type detachUser interface {
	UseDetach(detach func(id bacnet.ObjectIdentifier, want Object) (Object, error))
}

// failureSink is what the server's Runtime implements to report a function
// of Observe that did not return normally.
type failureSink interface {
	ObserverFailed(how string, stack []byte)
}

// dispatch hands c to the server and queues it for the functions of
// Observe. It waits for none of them. No lock of the Device is held.
func (d *Device) dispatch(c Change) {
	if s, ok := d.runtime().(changeSink); ok {
		s.Changed(c)
	}
	d.omu.Lock()
	obs := d.observers
	d.omu.Unlock()
	for _, o := range obs {
		o.add(c)
	}
}

func (o *observer) add(c Change) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case o.stopped:
		return
	case len(o.q) >= ChangeQueue:
		o.d.dropped.Add(1)
		return
	}
	c.Properties = slices.Clone(c.Properties) // one of its own for each function
	o.q = append(o.q, c)
	if !o.running {
		o.running = true
		go o.run()
	}
}

// run delivers what is queued, and ends when nothing is.
func (o *observer) run() {
	for {
		o.mu.Lock()
		if len(o.q) == 0 {
			o.running = false
			o.mu.Unlock()
			return
		}
		c := o.q[0]
		o.q = o.q[1:]
		o.mu.Unlock()
		if r := guard.Call(func() { o.fn(c) }); !r.Returned {
			if s, ok := o.d.runtime().(failureSink); ok {
				s.ObserverFailed(r.String(), r.Stack)
			}
		}
	}
}
