// SPDX-License-Identifier: MIT

package object

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// C2: a notifier may rename the object whose rename it is told about; the
// notification of a rename is sent with no lock of the Device held.
func TestRenameFromANotifier(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, err := NewDevice(DeviceConfig{Instance: 1, Name: "dev"})
		if err != nil {
			t.Fatal(err)
		}
		av, _ := NewAnalogValue(PointConfig{Instance: 1, Name: "AV-1", Value: 1})
		if err := d.Add(av); err != nil {
			t.Fatal(err)
		}
		renamed := make(chan error, 1)
		var calls atomic.Int32
		d.Observe(func(c Change) {
			if c.Object == av.Identifier() && calls.Add(1) == 1 {
				renamed <- d.Rename(av.Identifier(), "AV-1-again")
			}
		})
		done := make(chan error, 1)
		go func() { done <- d.Rename(av.Identifier(), "AV-1-new") }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Rename from a notifier did not return")
		}
		if err := <-renamed; err != nil {
			t.Fatalf("Rename in the notifier: %v", err)
		}
		if av.Name() != "AV-1-again" {
			t.Fatalf("name %q", av.Name())
		}
		// Renaming to the name it has notifies nobody.
		synctest.Wait()
		before := calls.Load()
		err = d.Rename(av.Identifier(), "AV-1-again")
		synctest.Wait()
		if err != nil || before != 2 || calls.Load() != before {
			t.Fatalf("Rename to the same name: %v, notified %d times, then %d", err, before, calls.Load())
		}
	})
}
