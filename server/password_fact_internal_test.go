// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net/netip"
	"sync"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
)

// passwordChecks is a server with a password whose observer is held on
// its first fact until release is called, and that records the password
// facts it gets.
type passwordChecks struct {
	h       *harness
	release func()
	mu      sync.Mutex
	got     []Fact
}

func newPasswordChecks(t *testing.T) *passwordChecks {
	gate := make(chan struct{})
	var once sync.Once
	p := &passwordChecks{}
	p.h = newHarness(t, WithPassword("secret"), WithObserver(func(f Fact) {
		once.Do(func() { <-gate })
		if f.Kind == FactPassword {
			p.mu.Lock()
			p.got = append(p.got, f)
			p.mu.Unlock()
		}
	}))
	p.release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(p.release)
	p.h.s.observe(Fact{Kind: FactLimit, Err: ErrWorkersBusy})
	idle() // delivered, and the observer waits
	return p
}

// check checks password for a request from addr.
func (p *passwordChecks) check(addr, password string) error {
	ctx := context.WithValue(context.Background(), requesterKey{}, requestInfo{Requester: Requester{Via: bip.NewEndpoint(netip.MustParseAddrPort(addr))}})
	req := &apdu.ConfirmedRequest{ServiceChoice: apdu.ServiceReinitializeDevice}
	return p.h.s.checkPassword(ctx, req, &bacnet.CharacterString{Value: password})
}

// TestPasswordCheckWithAFullQueue: with the observation queue full of
// facts any peer can cause, a correct password still passes and its fact
// is delivered: password facts have places of their own.
func TestPasswordCheckWithAFullQueue(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		p := newPasswordChecks(t)
		for range ObservationQueue + 8 {
			p.h.s.observe(Fact{Kind: FactLimit, Err: ErrSegmentLimit})
		}
		if err := p.check("192.0.2.1:47808", "secret"); err != nil {
			t.Fatalf("the right password with the queue full: %v", err)
		}
		p.release()
		p.h.flush()
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(p.got) != 1 || p.got[0].Err != nil || p.got[0].LostBefore != 8 {
			t.Fatalf("password facts %+v", p.got)
		}
	})
}

// TestPasswordCheckWithoutItsFactFails: a source whose checks hold its
// share of the password facts' places fails its next check whatever the
// password, so that an application counting the facts (the lockout of
// SECURITY.md) never misses a check that answered the requester; another
// source's correct password still passes.
func TestPasswordCheckWithoutItsFactFails(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		p := newPasswordChecks(t)
		share := max(1, PasswordFactQueue/8)
		for i := range share {
			// The same source from other ports.
			if err := p.check(netip.AddrPortFrom(netip.MustParseAddr("192.0.2.7"), uint16(47808+i)).String(), "guess"); err == nil {
				t.Fatal("a wrong password passed")
			}
		}
		if err := p.check("192.0.2.7:47808", "secret"); err == nil {
			t.Fatal("the right password passed while its fact was dropped")
		}
		if n := p.h.s.ObservationsDropped(); n != 1 {
			t.Fatalf("dropped %d, want 1", n)
		}
		if err := p.check("198.51.100.9:47808", "secret"); err != nil {
			t.Fatalf("another source's right password: %v", err)
		}
		p.release()
		p.h.flush()
		if err := p.check("192.0.2.7:47808", "secret"); err != nil {
			t.Fatalf("once its facts were delivered: %v", err)
		}
		p.h.flush()
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(p.got) != share+2 {
			t.Fatalf("%d password facts, want %d", len(p.got), share+2)
		}
	})
}

// TestPasswordFactsOfEightSourcesTakeEveryPlace is the limit of the share
// (SECURITY.md): the checks of 8 source addresses, which over UDP a sender
// may choose, take all the places, and then every source's check fails
// until the observer has received some of the facts.
func TestPasswordFactsOfEightSourcesTakeEveryPlace(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		p := newPasswordChecks(t)
		const share = PasswordFactQueue / 8
		for i := range PasswordFactQueue {
			if err := p.check(netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, byte(1 + i/share)}), 47808).String(), "secret"); err != nil {
				t.Fatalf("check %d, within its source's share: %v", i+1, err)
			}
		}
		if err := p.check("198.51.100.9:47808", "secret"); err == nil {
			t.Fatal("a check passed without its fact")
		}
		p.release()
		p.h.flush()
		if err := p.check("198.51.100.9:47808", "secret"); err != nil {
			t.Fatalf("once the facts were delivered: %v", err)
		}
	})
}
