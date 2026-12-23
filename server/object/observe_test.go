// SPDX-License-Identifier: MIT

package object

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
)

// Observe's function runs on a goroutine of its own: the goroutine that
// made the change goes on, the function may use the object that changed,
// changes come in order, and what does not fit its queue is dropped and
// counted. One function that does not return holds up no other.
func TestObserveIsQueued(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newTestDevice(t, DeviceConfig{Instance: 1})
		av := newAV(t, 1, "av1")
		if err := d.Add(av); err != nil {
			t.Fatal(err)
		}
		gate := make(chan struct{})
		var once sync.Once
		var mu sync.Mutex
		var held, free []Change
		cancel := d.Observe(func(c Change) {
			once.Do(func() { <-gate })
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		})
		d.Observe(func(c Change) {
			// It may read and lock the object that changed.
			av.Update(func() []bacnet.PropertyIdentifier { return nil })
			mu.Lock()
			free = append(free, c)
			mu.Unlock()
		})
		set := func(n int) {
			t.Helper()
			for i := range n {
				if err := av.SetPresentValue(bacnet.RealValue(float32(1000*n + i))); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
			}
		}
		set(1)
		const extra = 3
		set(ChangeQueue + extra)
		mu.Lock()
		if len(held) != 0 || len(free) != 1+ChangeQueue+extra || d.ChangesDropped() != extra {
			t.Fatalf("held %d, free %d, dropped %d", len(held), len(free), d.ChangesDropped())
		}
		free[0].Properties[0] = 0 // its own copy
		mu.Unlock()
		close(gate)
		synctest.Wait()
		mu.Lock()
		if len(held) != 1+ChangeQueue || held[0].Properties[0] != bacnet.PropertyPresentValue {
			t.Fatalf("held %d, first %+v", len(held), held[0])
		}
		mu.Unlock()
		cancel()
		set(2)
		mu.Lock()
		defer mu.Unlock()
		if len(held) != 1+ChangeQueue || d.ChangesDropped() != extra {
			t.Fatalf("called after cancel: %d", len(held))
		}
	})
}

// A function that panics or calls runtime.Goexit loses its change only,
// also without a server to report it; cancel drops what is queued.
func TestObserveFailureAndCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newTestDevice(t, DeviceConfig{Instance: 1})
		gate := make(chan struct{})
		n := 0
		cancel := d.Observe(func(Change) {
			if n++; n == 1 {
				panic("notifier failed")
			}
			<-gate
		})
		for i := range 4 {
			if err := d.Add(newAV(t, uint32(i), "av"+itoa(uint32(i)))); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		cancel()
		close(gate)
		synctest.Wait()
		if n != 2 {
			t.Fatalf("%d calls, want 2: the one that failed and the one in progress", n)
		}
	})
}

// CreateContext does not add an object its factory returned after ctx
// ended.
func TestCreateContextEnded(t *testing.T) {
	d := newTestDevice(t, DeviceConfig{Instance: 1})
	ctx, cancel := context.WithCancel(context.Background())
	d.RegisterFactory(bacnet.ObjectTypeAnalogValue, func(i uint32, name string) (Object, error) {
		cancel()
		return newAV(t, i, name), nil
	})
	o, err := d.CreateContext(ctx, bacnet.ObjectTypeAnalogValue, nil, "")
	if o != nil || err != context.Canceled || len(d.ObjectIdentifiers()) != 1 {
		t.Fatalf("%v %v, objects %v", o, err, d.ObjectIdentifiers())
	}
	if _, err := d.Create(bacnet.ObjectTypeAnalogValue, nil, ""); err != nil {
		t.Fatal(err)
	}
}

func TestRunsApplicationCode(t *testing.T) {
	av := newAV(t, 1, "av1")
	av.Define(bacnet.PropertyDescription, &Property{Value: CharString("x"), Writable: true})
	if av.RunsApplicationCode() {
		t.Fatal("a stored value is no code")
	}
	for _, p := range []*Property{
		{Get: func() bacnet.ApplicationValue { return bacnet.ApplicationValue{} }},
		{GetContext: func(context.Context) bacnet.ApplicationValue { return bacnet.ApplicationValue{} }},
		{Set: func(Write) ([]bacnet.PropertyIdentifier, error) { return nil, nil }},
		{SetContext: func(context.Context, Write) ([]bacnet.PropertyIdentifier, error) { return nil, nil }},
	} {
		b := NewBase(bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 2}, "b")
		b.Define(bacnet.PropertyDescription, p)
		if !b.RunsApplicationCode() {
			t.Fatalf("%+v not reported", p)
		}
	}
}

// slowObject is an application object whose reads end ctx first.
type slowObject struct {
	*Base
	end func()
}

func (o *slowObject) ReadProperty(ctx context.Context, ref bacnet.PropertyReference) (bacnet.ApplicationValue, error) {
	o.end()
	return o.Base.ReadProperty(context.WithoutCancel(ctx), ref)
}

// What a Poll reads after its context ended is not used: a Trend Log takes
// no sample.
func TestPollDiscardsALateSample(t *testing.T) {
	d := newTestDevice(t, DeviceConfig{Instance: 1})
	ctx, cancel := context.WithCancel(context.Background())
	src := &slowObject{Base: newAV(t, 1, "av1").Base, end: func() {}}
	id := src.Identifier()
	tl, err := NewTrendLog(TrendLogConfig{Instance: 1, Name: "tl", Source: &id, SourceProperty: bacnet.PropertyPresentValue, LogInterval: time.Second, Enable: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []Object{src, tl} {
		if err := d.Add(o); err != nil {
			t.Fatal(err)
		}
	}
	count := func() uint64 {
		v, err := tl.ReadProperty(context.Background(), prop(bacnet.PropertyRecordCount))
		if err != nil {
			t.Fatal(err)
		}
		return v.Unsigned
	}
	now := time.Now()
	tl.Poll(ctx, now, d)
	before := count()
	src.end = cancel
	tl.Poll(ctx, now.Add(time.Minute), d)
	if before == 0 || count() != before {
		t.Fatalf("records %d, then %d", before, count())
	}
	// The next Poll takes the sample, not the one an interval later.
	src.end = func() {}
	tl.Poll(context.Background(), now.Add(time.Minute+time.Millisecond), d)
	if count() != before+1 {
		t.Fatalf("records %d after the next Poll, want %d", count(), before+1)
	}
}

// A source that is always read late is read twice per interval, not at
// every Poll, and once it answers in time a late sample is retried again.
func TestPollGivesUpALateSample(t *testing.T) {
	d := newTestDevice(t, DeviceConfig{Instance: 1})
	reads := 0
	src := &slowObject{Base: newAV(t, 1, "av1").Base}
	id := src.Identifier()
	tl, err := NewTrendLog(TrendLogConfig{Instance: 1, Name: "tl", Source: &id, SourceProperty: bacnet.PropertyPresentValue, LogInterval: 15 * time.Minute, Enable: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []Object{src, tl} {
		if err := d.Add(o); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	poll := func(late bool) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		src.end = func() {
			reads++
			if late {
				cancel()
			}
		}
		tl.Poll(ctx, now, d)
		now = now.Add(time.Second)
	}
	for range 3600 {
		poll(true)
	}
	// Present_Value and Status_Flags for each of two reads in four intervals.
	if reads == 0 || reads > 16 {
		t.Fatalf("%d reads in an hour", reads)
	}
	now = now.Add(15 * time.Minute)
	poll(false)
	now = now.Add(15 * time.Minute)
	poll(true)
	poll(false)
	v, err := tl.ReadProperty(context.Background(), prop(bacnet.PropertyRecordCount))
	if err != nil {
		t.Fatal(err)
	}
	if v.Unsigned != 2 {
		t.Fatalf("%d records, want the sample in time and the retried one", v.Unsigned)
	}
}

// A Schedule whose Poll's context ends while it reads a calendar keeps its
// Present_Value, and evaluates again at the next Poll.
func TestSchedulePollEndedDuringEvaluation(t *testing.T) {
	d := newTestDevice(t, DeviceConfig{Instance: 1})
	cal := &slowObject{Base: NewBase(bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeCalendar, Instance: 1}, "cal"), end: func() {}}
	cal.Define(bacnet.PropertyPresentValue, &Property{Value: bacnet.BoolValue(true)})
	id := cal.Identifier()
	s, err := NewSchedule(ScheduleConfig{Instance: 1, Name: "s", Default: bacnet.RealValue(1), Exceptions: []bacnet.SpecialEvent{{
		PeriodObject: &id, EventPriority: 1, ListOfTimeValues: []bacnet.ScheduledTimeValue{{Value: bacnet.RealValue(9)}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []Object{cal, s} {
		if err := d.Add(o); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.Local)
	before := s.PresentValue()
	ctx, cancel := context.WithCancel(context.Background())
	cal.end = cancel
	s.Poll(ctx, now, d)
	if v := s.PresentValue(); !sameValue(v, before) {
		t.Fatalf("Present_Value %+v from a Poll that ended", v)
	}
	s.Poll(context.Background(), now, d)
	if v := s.PresentValue(); v.Real != 9 {
		t.Fatalf("Present_Value %+v, want the exception's 9", v)
	}
}

// Detach takes an object out of the Device without calling it;
// IdentifierByName finds one the same way.
func TestDetach(t *testing.T) {
	d := newTestDevice(t, DeviceConfig{Instance: 1})
	av := newAV(t, 1, "av1")
	if err := d.Add(av); err != nil {
		t.Fatal(err)
	}
	if id, ok := d.IdentifierByName("av1"); !ok || id != av.Identifier() {
		t.Fatalf("%v %v", id, ok)
	}
	if _, err := d.Detach(d.Identifier()); err != ErrNotDeletable {
		t.Fatal(err)
	}
	// With the object's lock held: nothing of it is called.
	av.mu.Lock()
	o, err := d.Detach(av.Identifier())
	_, named := d.IdentifierByName("av1")
	av.mu.Unlock()
	if o != Object(av) || err != nil || named || len(d.ObjectIdentifiers()) != 1 {
		t.Fatalf("%v %v, named %v", o, err, named)
	}
	if _, err := d.Detach(av.Identifier()); err != ErrUnknownObject {
		t.Fatal(err)
	}
}
