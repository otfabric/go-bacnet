// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"sync"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
)

// TestPasswordCheckWithoutItsFactFails: a password check whose
// FactPassword the observation queue cannot take fails whatever the
// password, so that an application counting the facts (the lockout of
// SECURITY.md) never misses a check that answered the requester.
func TestPasswordCheckWithoutItsFactFails(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		var once sync.Once
		var mu sync.Mutex
		var passwords []error
		h := newHarness(t, WithPassword("secret"), WithObserver(func(f Fact) {
			once.Do(func() { <-gate })
			if f.Kind == FactPassword {
				mu.Lock()
				passwords = append(passwords, f.Err)
				mu.Unlock()
			}
		}))
		req := &apdu.ConfirmedRequest{ServiceChoice: apdu.ServiceReinitializeDevice}
		right := &bacnet.CharacterString{Value: "secret"}
		if err := h.s.checkPassword(context.Background(), req, right); err != nil {
			t.Fatalf("queue free: %v", err)
		}
		idle() // delivered, and the observer waits
		for range ObservationQueue {
			h.s.observe(Fact{Kind: FactLimit, Err: ErrSegmentLimit})
		}
		if err := h.s.checkPassword(context.Background(), req, right); err == nil {
			t.Fatal("the right password passed while its fact was dropped")
		}
		if n := h.s.ObservationsDropped(); n != 1 {
			t.Fatalf("dropped %d, want 1", n)
		}
		close(gate)
		idle()
		if err := h.s.checkPassword(context.Background(), req, right); err != nil {
			t.Fatalf("queue free again: %v", err)
		}
		h.flush()
		mu.Lock()
		defer mu.Unlock()
		if len(passwords) != 2 || passwords[0] != nil || passwords[1] != nil {
			t.Fatalf("password facts %v", passwords)
		}
	})
}
