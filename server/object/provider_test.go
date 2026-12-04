// SPDX-License-Identifier: MIT

package object

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"

	"github.com/otfabric/go-bacnet"
)

// Rows C1, C2, C3 and C10 of the callback regression evidence (TESTING.md)
// for the application's property functions (Property.Get and Set). Each
// test fails by its timeout if a call it makes waits for a function that
// is held.

var (
	objA = bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1}
	objB = bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 2}
	desc = bacnet.PropertyReference{Identifier: bacnet.PropertyDescription}
	pv   = bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}
)

func writeReal(o Object, ref bacnet.PropertyReference, v float32) error {
	return o.WriteProperty(context.Background(), Write{Property: ref, Value: bacnet.RealValue(v)})
}

// C1: a Get that is held holds no lock of its object: the object's other
// properties are read and written, and its Update runs, meanwhile.
func TestGetRunsWithoutTheObjectLock(t *testing.T) {
	b := NewBase(objA, "a")
	entered, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	b.Define(bacnet.PropertyDescription, &Property{Get: func() bacnet.ApplicationValue {
		once.Do(func() { close(entered) })
		<-gate
		return CharString("held")
	}})
	b.Define(bacnet.PropertyPresentValue, &Property{Writable: true, Kinds: []bacnet.ValueKind{bacnet.ValueReal}, Value: bacnet.RealValue(1)})
	read := make(chan error, 1)
	go func() {
		_, err := b.ReadProperty(context.Background(), desc)
		read <- err
	}()
	<-entered
	if err := writeReal(b, pv, 2); err != nil {
		t.Fatalf("write while a Get is held: %v", err)
	}
	if v, err := b.ReadProperty(context.Background(), pv); err != nil || v.Real != 2 {
		t.Fatalf("read while a Get is held: %v %v", v, err)
	}
	b.Update(func() []bacnet.PropertyIdentifier { return nil })
	close(gate)
	if err := <-read; err != nil {
		t.Fatal(err)
	}
	// An array index applies to the Get's value as to a stored one.
	idx := uint32(1)
	if _, err := b.ReadProperty(context.Background(), bacnet.PropertyReference{Identifier: bacnet.PropertyDescription, ArrayIndex: &idx}); !errors.Is(err, ErrNotAnArray) {
		t.Fatalf("array index on a Get of a non-array: %v", err)
	}
}

// C2, C3: two Set functions that each write the other's object, run by
// two writes at the same time. Each meets the other's Set and is refused
// at once (busy); both writes return.
func TestSetFunctionsThatWriteEachOther(t *testing.T) {
	a, b := NewBase(objA, "a"), NewBase(objB, "b")
	inA, inB := make(chan struct{}), make(chan struct{})
	inner := make(chan error, 2)
	var wrote sync.WaitGroup
	wrote.Add(2)
	cross := func(self chan struct{}, other chan struct{}, target *Base) func(Write) ([]bacnet.PropertyIdentifier, error) {
		return func(Write) ([]bacnet.PropertyIdentifier, error) {
			close(self)
			<-other // both Set functions run
			inner <- writeReal(target, pv, 3)
			// Both stay until both wrote: neither Set returns before the
			// other's write met it.
			wrote.Done()
			wrote.Wait()
			return []bacnet.PropertyIdentifier{bacnet.PropertyPresentValue}, nil
		}
	}
	a.Define(bacnet.PropertyPresentValue, &Property{Writable: true, Set: cross(inA, inB, b)})
	b.Define(bacnet.PropertyPresentValue, &Property{Writable: true, Set: cross(inB, inA, a)})
	outer := make(chan error, 2)
	go func() { outer <- writeReal(a, pv, 1) }()
	go func() { outer <- writeReal(b, pv, 2) }()
	for range 2 {
		if err := <-outer; err != nil {
			t.Fatalf("outer write: %v", err)
		}
		if err := <-inner; !errors.Is(err, ErrBusy) {
			t.Fatalf("inner write: %v, want busy", err)
		}
	}
	// Once the Set functions returned, both objects take writes again.
	for _, o := range []*Base{a, b} {
		o.Define(bacnet.PropertyPresentValue, &Property{Writable: true, Set: func(Write) ([]bacnet.PropertyIdentifier, error) { return nil, nil }})
		if err := writeReal(o, pv, 4); err != nil {
			t.Fatalf("write after the Set functions returned: %v", err)
		}
	}
}

// C10: a Set that panics, or calls runtime.Goexit, leaves the object
// writable.
func TestSetThatDoesNotReturnLeavesTheObjectWritable(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func()
	}{
		{"panic", func() { panic("set") }},
		{"Goexit", runtime.Goexit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBase(objA, "a")
			first := true
			b.Define(bacnet.PropertyPresentValue, &Property{Writable: true, Set: func(Write) ([]bacnet.PropertyIdentifier, error) {
				if first {
					first = false
					tc.end()
				}
				return nil, nil
			}})
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() { _ = recover() }()
				_ = writeReal(b, pv, 1)
			}()
			<-done
			if err := writeReal(b, pv, 2); err != nil {
				t.Fatalf("write after the Set ended without returning: %v", err)
			}
		})
	}
}

// A write to a property that is not writable, or not there, is refused
// without waiting for the object's lock.
func TestRefusedWriteDoesNotTakeTheObjectLock(t *testing.T) {
	b := NewBase(objA, "a")
	b.Define(bacnet.PropertyPresentValue, &Property{Value: bacnet.RealValue(1)})
	entered, gate := make(chan struct{}), make(chan struct{})
	held := make(chan struct{})
	go func() {
		defer close(held)
		b.View(func() {
			close(entered)
			<-gate
		})
	}()
	<-entered
	if err := writeReal(b, pv, 2); !errors.Is(err, ErrWriteAccessDenied) {
		t.Fatalf("write of a read-only property: %v", err)
	}
	if err := writeReal(b, desc, 2); !errors.Is(err, ErrUnknownProperty) {
		t.Fatalf("write of an unknown property: %v", err)
	}
	close(gate)
	<-held
}

// A property redefined between the look and the library's write is written
// as it now is: not by the library when it has the application's Set, not
// at all when it is no longer writable.
func TestWriteOfARedefinedProperty(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    *Property
		want error
	}{
		{"with the application's Set", &Property{Writable: true, Set: func(Write) ([]bacnet.PropertyIdentifier, error) { return nil, nil }}, ErrBusy},
		{"read-only", &Property{Value: bacnet.RealValue(0)}, ErrWriteAccessDenied},
		{"not there", nil, ErrUnknownProperty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBase(objA, "a")
			if tc.p != nil {
				b.Define(bacnet.PropertyPresentValue, tc.p)
			}
			b.mu.Lock()
			_, err := b.writeLocked(Write{Property: pv, Value: bacnet.RealValue(1)})
			b.mu.Unlock()
			if !errors.Is(err, tc.want) {
				t.Fatalf("library write: %v, want %v", err, tc.want)
			}
		})
	}
}

type ctxKey struct{}

// GetContext and SetContext get the context of the read or write, and are
// used instead of Get and Set; SetContext holds the reservation as Set does.
func TestContextFunctionsGetTheRequestContext(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKey{}, "request")
	b := NewBase(objA, "a")
	var got []any
	b.Define(bacnet.PropertyDescription, &Property{
		Get: func() bacnet.ApplicationValue { return CharString("without") },
		GetContext: func(ctx context.Context) bacnet.ApplicationValue {
			got = append(got, ctx.Value(ctxKey{}))
			return CharString("with")
		},
	})
	entered, gate := make(chan struct{}), make(chan struct{})
	b.Define(bacnet.PropertyPresentValue, &Property{
		Writable: true,
		Set: func(Write) ([]bacnet.PropertyIdentifier, error) {
			t.Error("Set used beside SetContext")
			return nil, nil
		},
		SetContext: func(ctx context.Context, w Write) ([]bacnet.PropertyIdentifier, error) {
			got = append(got, ctx.Value(ctxKey{}))
			close(entered)
			<-gate
			return nil, nil
		},
	})
	if v, err := b.ReadProperty(ctx, desc); err != nil || v.Kind != bacnet.ValueCharacterString {
		t.Fatalf("read: %v %v", v, err)
	}
	done := make(chan error, 1)
	go func() { done <- b.WriteProperty(ctx, Write{Property: pv, Value: bacnet.RealValue(1)}) }()
	<-entered
	if err := writeReal(b, pv, 2); !errors.Is(err, ErrBusy) {
		t.Fatalf("write while a SetContext runs: %v, want busy", err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "request" || got[1] != "request" {
		t.Fatalf("contexts seen: %v", got)
	}
	b.mu.Lock()
	_, err := b.writeLocked(Write{Property: pv, Value: bacnet.RealValue(3)})
	b.mu.Unlock()
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("library write of a SetContext property: %v", err)
	}
}
