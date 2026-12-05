// SPDX-License-Identifier: MIT

package object

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/service"
)

// Once the context of a read or a write has ended (the request's APDU
// timeout, the server's Close), the application's code is not called: not
// a property's Get, Set, GetContext or SetContext, not a Schedule's
// BeforeWrite and target, not a Trend Log's source.

func endedContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestPropertyFunctionsNotCalledOnceTheContextEnded(t *testing.T) {
	called := 0
	b := NewBase(bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1}, "AV")
	b.Define(bacnet.PropertyPresentValue, &Property{Writable: true,
		Get: func() bacnet.ApplicationValue { called++; return bacnet.RealValue(1) },
		Set: func(Write) ([]bacnet.PropertyIdentifier, error) { called++; return nil, nil },
	})
	b.Define(bacnet.PropertyDescription, &Property{Writable: true,
		GetContext: func(context.Context) bacnet.ApplicationValue { called++; return CharString("d") },
		SetContext: func(context.Context, Write) ([]bacnet.PropertyIdentifier, error) { called++; return nil, nil },
	})
	ctx := endedContext()
	for _, id := range []bacnet.PropertyIdentifier{bacnet.PropertyPresentValue, bacnet.PropertyDescription} {
		if _, err := b.ReadProperty(ctx, bacnet.PropertyReference{Identifier: id}); !errors.Is(err, context.Canceled) {
			t.Errorf("read of %v with an ended context: %v", id, err)
		}
		if err := b.WriteProperty(ctx, Write{Property: bacnet.PropertyReference{Identifier: id}, Value: bacnet.RealValue(2)}); !errors.Is(err, context.Canceled) {
			t.Errorf("write of %v with an ended context: %v", id, err)
		}
	}
	if called != 0 {
		t.Fatalf("%d calls of the application's functions", called)
	}
	// The library's own properties are still read.
	if v, err := b.ReadProperty(ctx, bacnet.PropertyReference{Identifier: bacnet.PropertyObjectName}); err != nil || v.Kind != bacnet.ValueCharacterString {
		t.Fatalf("Object_Name with an ended context: %v %v", v, err)
	}
}

type countingGuard struct{ calls int }

func (g *countingGuard) BeforeWrite(context.Context, bacnet.ObjectIdentifier, Write) error {
	g.calls++
	return nil
}

func TestScheduleWriteNotMadeOnceTheContextEnded(t *testing.T) {
	d, err := NewDevice(DeviceConfig{Instance: 1, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	set := 0
	target := NewBase(bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 2}, "AV-2")
	target.Define(bacnet.PropertyPresentValue, &Property{Writable: true, Set: func(Write) ([]bacnet.PropertyIdentifier, error) { set++; return nil, nil }})
	if err := d.Add(target); err != nil {
		t.Fatal(err)
	}
	g := &countingGuard{}
	d.Bind(guardRuntime{g})
	err = d.guardedWrite(endedContext(), target, Write{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}, Value: bacnet.RealValue(1)})
	if !errors.Is(err, context.Canceled) || g.calls != 0 || set != 0 {
		t.Fatalf("guarded write with an ended context: %v, BeforeWrite %d, Set %d", err, g.calls, set)
	}
	if err := d.guardedWrite(context.Background(), target, Write{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}, Value: bacnet.RealValue(1)}); err != nil || g.calls != 1 || set != 1 {
		t.Fatalf("guarded write: %v, BeforeWrite %d, Set %d", err, g.calls, set)
	}
}

func TestTrendLogSourceNotReadOnceTheContextEnded(t *testing.T) {
	d, err := NewDevice(DeviceConfig{Instance: 1, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	src := NewBase(bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 2}, "AV-2")
	src.Define(bacnet.PropertyPresentValue, &Property{Get: func() bacnet.ApplicationValue { read++; return bacnet.RealValue(1) }})
	if err := d.Add(src); err != nil {
		t.Fatal(err)
	}
	id := src.Identifier()
	tl, err := NewTrendLog(TrendLogConfig{Instance: 1, Name: "TL", Source: &id, SourceProperty: bacnet.PropertyPresentValue, LogInterval: time.Minute, Enable: true})
	if err != nil {
		t.Fatal(err)
	}
	tl.Poll(endedContext(), t0, d)
	r, _ := tl.ReadRange(context.Background(), logBuffer, RangeQuery{By: service.ReadRangeAll})
	if read != 0 || len(r.Records) != 0 {
		t.Fatalf("source read %d times, %d records", read, len(r.Records))
	}
}

// guardRuntime is a Runtime with a WriteGuard.
type guardRuntime struct{ *countingGuard }

func (guardRuntime) ServicesSupported() []int                 { return nil }
func (guardRuntime) MaxAPDULengthAccepted() uint16            { return 1476 }
func (guardRuntime) Segmentation() uint32                     { return 3 }
func (guardRuntime) MaxSegmentsAccepted() uint32              { return 0 }
func (guardRuntime) APDUTimeout() time.Duration               { return time.Second }
func (guardRuntime) APDUSegmentTimeout() time.Duration        { return time.Second }
func (guardRuntime) APDURetries() int                         { return 0 }
func (guardRuntime) ActiveCOVSubscriptions() []bacnet.Element { return nil }
func (guardRuntime) Now() time.Time                           { return t0 }
