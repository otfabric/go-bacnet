// SPDX-License-Identifier: MIT

package object

import (
	"testing"
	"time"
)

// C2: a notifier may rename the object whose rename it is told about; the
// notification of a rename is sent with no lock of the Device held.
func TestRenameFromANotifier(t *testing.T) {
	d, err := NewDevice(DeviceConfig{Instance: 1, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	av, _ := NewAnalogValue(PointConfig{Instance: 1, Name: "AV-1", Value: 1})
	if err := d.Add(av); err != nil {
		t.Fatal(err)
	}
	renamed := make(chan error, 1)
	once := false
	d.Observe(func(c Change) {
		if c.Object == av.Identifier() && !once {
			once = true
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
	once = false
	if err := d.Rename(av.Identifier(), "AV-1-again"); err != nil || once {
		t.Fatalf("Rename to the same name: %v, notified %v", err, once)
	}
}
