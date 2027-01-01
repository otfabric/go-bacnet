// SPDX-License-Identifier: MIT

package server

import (
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

var (
	fwdBBMD    = endpointN(3)
	fwdNode    = endpointN(77)
	behindNode = bacnet.RemoteStation(9, bacnet.MustMAC([]byte{4}))
)

// forward injects an NPDU that the BBMD via distributes for origin.
func (h *harness) forward(via, origin bip.Endpoint, n npdu.NPDU) {
	h.t.Helper()
	n.Version = npdu.Version1
	raw := mustEncode(h.t)(npdu.Append(nil, n))
	h.injectBVLC(via, bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: raw})
}

func (h *harness) forwardIAm(via, origin bip.Endpoint, source bacnet.Address, instance uint32) {
	h.t.Helper()
	p := mustEncode(h.t)(service.EncodeIAm(service.IAm{Device: deviceID(instance), MaxAPDULength: 1476, VendorID: 1}))
	h.forward(via, origin, npdu.NPDU{Source: source, APDU: apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceIAm, Payload: p})})
}

// expectCheck reads the question to the node at to whether it is the device.
func (h *harness) expectCheck(to bip.Endpoint, dest bacnet.Address, instance uint32) uint8 {
	h.t.Helper()
	got := h.next()
	if got.pdu.Type != apdu.TypeConfirmedRequest || got.pdu.ConfirmedRequest.ServiceChoice != apdu.ServiceReadProperty ||
		got.pkt.Broadcast || got.pkt.Destination != to || remoteStation(got.npdu.Destination) != dest {
		h.t.Fatalf("sent %+v to %v (%v), want a ReadProperty to %v (%v)", got.pdu, got.pkt.Destination, got.npdu.Destination, to, dest)
	}
	req, err := service.DecodeReadProperty(got.pdu.ConfirmedRequest.Payload, bacnet.DefaultDecodeLimits())
	if err != nil || req.Object != deviceID(instance) || req.Property.Identifier != bacnet.PropertyObjectIdentifier {
		h.t.Fatalf("question %+v %v", req, err)
	}
	return got.pdu.ConfirmedRequest.InvokeID
}

// answerCheck answers it from from as the device says.
func (h *harness) answerCheck(from bip.Endpoint, source bacnet.Address, invokeID uint8, says uint32) {
	h.t.Helper()
	p := mustEncode(h.t)(service.EncodeReadPropertyACK(service.ReadPropertyACK{Object: deviceID(says),
		Property: bacnet.PropertyReference{Identifier: bacnet.PropertyObjectIdentifier}, Value: bacnet.ObjectIDValue(deviceID(says))}))
	h.injectFrom(from, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, Source: source,
		APDU: apdu.AppendComplexACK(nil, apdu.ComplexACK{InvokeID: invokeID, ServiceChoice: apdu.ServiceReadProperty, Payload: p})})
}

// forwardedHarness has device 200 as event recipient, and nothing sent yet.
func forwardedHarness(t *testing.T, opts ...Option) (*harness, *object.Point) {
	h := newHarness(t, opts...)
	deviceRecipients(t, h, 7, 0, 200)
	ai := reportingAI(t, h, 7)
	h.silent(0)
	return h, ai
}

// alarm makes AI-9 report and returns what the server sends.
func (h *harness) alarm(ai *object.Point, v float32) sent {
	h.t.Helper()
	if err := ai.SetPresentValue(bacnet.RealValue(v)); err != nil {
		h.t.Fatal(err)
	}
	return h.next()
}

// An event recipient whose I-Am a BBMD forwarded is asked at its own
// address, or behind its router, and gets its notifications there. The BBMD
// passes no unicast on, and up to v0.29.0 got them.
func TestForwardedRecipient(t *testing.T) {
	for name, source := range map[string]bacnet.Address{"on the B/IP network": {}, "behind a router": behindNode} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h, ai := forwardedHarness(t)
				h.forwardIAm(fwdBBMD, fwdNode, source, 200)
				h.answerCheck(fwdNode, source, h.expectCheck(fwdNode, source, 200), 200)
				idle()
				got := h.alarm(ai, 95)
				if got.pkt.Destination != fwdNode || got.pkt.Broadcast || remoteStation(got.npdu.Destination) != source {
					t.Errorf("notification to %v (%v), want %v (%v)", got.pkt.Destination, got.npdu.Destination, fwdNode, source)
				}
				// The same I-Am again only renews it.
				h.forwardIAm(fwdBBMD, fwdNode, source, 200)
				h.silent(time.Minute)
			})
		})
	}
}

// A claim alone records nothing: not without an answer, with an answer that
// names another device, a refusal, or one from another node.
func TestForwardedClaimNotConfirmed(t *testing.T) {
	refuse := func(h *harness, id uint8) {
		h.injectFrom(fwdNode, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1,
			APDU: apdu.AppendReject(nil, apdu.RejectPDU{InvokeID: id, Reason: bacnet.RejectReasonOther})})
	}
	simple := func(h *harness, id uint8) {
		h.injectFrom(fwdNode, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1,
			APDU: apdu.AppendSimpleACK(nil, apdu.SimpleACK{InvokeID: id, ServiceChoice: apdu.ServiceReadProperty})})
	}
	malformed := func(h *harness, id uint8) {
		h.injectFrom(fwdNode, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1,
			APDU: apdu.AppendComplexACK(nil, apdu.ComplexACK{InvokeID: id, ServiceChoice: apdu.ServiceReadProperty, Payload: []byte{0xFF}})})
	}
	for name, answer := range map[string]func(h *harness, id uint8){
		"silence":        func(*harness, uint8) {},
		"another device": func(h *harness, id uint8) { h.answerCheck(fwdNode, bacnet.Address{}, id, 201) },
		"another node":   func(h *harness, id uint8) { h.answerCheck(endpointN(5), bacnet.Address{}, id, 200) },
		"another station": func(h *harness, id uint8) {
			h.answerCheck(fwdNode, behindNode, id, 200)
		},
		"refusal": refuse, "simple ACK": simple, "malformed": malformed,
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h, ai := forwardedHarness(t)
				h.forwardIAm(fwdBBMD, fwdNode, bacnet.Address{}, 200)
				start := time.Now()
				answer(h, h.expectCheck(fwdNode, bacnet.Address{}, 200))
				// The BBMD is asked too, in case it is the device (below), not
				// before the APDU timeout.
				got := h.next()
				for got.pkt.Destination == fwdNode {
					got = h.next() // the repetition
				}
				if got.pkt.Destination != fwdBBMD || time.Since(start) < h.s.cfg.apduTimeout {
					t.Errorf("after %v: %+v to %v", time.Since(start), got.pdu, got.pkt.Destination)
				}
				time.Sleep(time.Minute)
				idle()
				h.mu.Lock()
				h.seen = len(h.tr.Outbox()) // the repetitions
				h.mu.Unlock()
				if to, ok := h.bound(200); ok {
					t.Errorf("bound to %v", to)
				}
				if !h.reported("not confirmed") {
					t.Error("not reported")
				}
				if got := h.alarm(ai, 95); !isWhoIs(got) {
					t.Errorf("sent %+v to %v, want a Who-Is", got.pdu, got.pkt.Destination)
				}
				if h.pendingInvokeIDs() != 0 {
					t.Error("invoke IDs left")
				}
			})
		})
	}
}

// A BBMD that is itself the device, behind a NAT router, names an address
// that does not answer: the node that sent the datagram is asked, and kept.
func TestForwardedByTheDeviceItself(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h, ai := forwardedHarness(t)
		h.forwardIAm(fwdBBMD, fwdNode, bacnet.Address{}, 200)
		h.expectCheck(fwdNode, bacnet.Address{}, 200)
		h.expectCheck(fwdNode, bacnet.Address{}, 200)
		h.answerCheck(fwdBBMD, bacnet.Address{}, h.expectCheck(fwdBBMD, bacnet.Address{}, 200), 200)
		idle()
		if got := h.alarm(ai, 95); got.pkt.Destination != fwdBBMD {
			t.Errorf("notification to %v, want %v", got.pkt.Destination, fwdBBMD)
		}
	})
}

// A claim does not replace the address that the device gave itself until it
// is confirmed, nor one that it gave itself meanwhile.
func TestForwardedClaimAndDirectIAm(t *testing.T) {
	direct := endpointN(50)
	t.Run("before", func(t *testing.T) {
		inBubble(t, func(t *testing.T) {
			h, _ := forwardedHarness(t)
			h.iAmFrom(direct, 200)
			idle()
			h.forwardIAm(fwdBBMD, fwdNode, bacnet.Address{}, 200)
			id := h.expectCheck(fwdNode, bacnet.Address{}, 200)
			if to, _ := h.bound(200); to != direct {
				t.Errorf("bound to %v before the answer", to)
			}
			h.answerCheck(fwdNode, bacnet.Address{}, id, 200)
			idle()
			if to, _ := h.bound(200); to != fwdNode {
				t.Errorf("bound to %v after the answer", to)
			}
		})
	})
	t.Run("meanwhile", func(t *testing.T) {
		inBubble(t, func(t *testing.T) {
			h, _ := forwardedHarness(t)
			h.forwardIAm(fwdBBMD, fwdNode, bacnet.Address{}, 200)
			id := h.expectCheck(fwdNode, bacnet.Address{}, 200)
			time.Sleep(time.Millisecond)
			h.iAmFrom(direct, 200)
			idle()
			h.answerCheck(fwdNode, bacnet.Address{}, id, 200)
			idle()
			if to, _ := h.bound(200); to != direct {
				t.Errorf("bound to %v, want the later direct I-Am's %v", to, direct)
			}
		})
	})
}

// False claims do not keep the device out: the last claim that arrived
// during a check is checked next, and however many arrive, a node that does
// not answer is sent one request per APDU timeout at most.
func TestForwardedClaimsInTurn(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h, _ := forwardedHarness(t)
		for i := range 20 {
			h.forwardIAm(fwdBBMD, endpointN(100+i), bacnet.Address{}, 200)
			idle()
		}
		h.expectCheck(endpointN(100), bacnet.Address{}, 200)
		h.forwardIAm(fwdBBMD, fwdNode, bacnet.Address{}, 200)
		idle()
		sentOthers := 0
		for start := time.Now(); ; {
			got := h.next()
			if got.pkt.Destination == fwdNode {
				h.answerCheck(fwdNode, bacnet.Address{}, got.pdu.ConfirmedRequest.InvokeID, 200)
				break
			}
			if sentOthers++; sentOthers > int(time.Since(start)/h.s.cfg.apduTimeout)+1 {
				t.Fatalf("%d requests in %v", sentOthers, time.Since(start))
			}
		}
		idle()
		if to, _ := h.bound(200); to != fwdNode {
			t.Errorf("bound to %v", to)
		}
		h.silent(time.Minute)
	})
}

// At most maxBindingChecks devices are asked at once, the others wait;
// beyond RecipientLimits.Addresses a claim is dropped and reported.
func TestForwardedClaimBounds(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		const limit = maxBindingChecks + 4
		h := newHarness(t, WithRecipientLimits(RecipientLimits{Addresses: limit}))
		var insts []uint32
		for i := range uint32(limit + 1) {
			insts = append(insts, 200+i)
		}
		deviceRecipients(t, h, 7, 0, insts...)
		h.silent(0)
		for i, inst := range insts {
			h.forwardIAm(fwdBBMD, endpointN(100+i), bacnet.Address{}, inst)
			idle()
		}
		if n := h.pendingInvokeIDs(); n != maxBindingChecks {
			t.Errorf("%d asked at once, want %d", n, maxBindingChecks)
		}
		if !h.reported("too many wait") {
			t.Error("the claim over the limit was not reported")
		}
		asked := map[bip.Endpoint]bool{}
		time.Sleep(time.Minute)
		idle()
		for _, p := range h.tr.Outbox() {
			asked[p.Destination] = true
		}
		if len(asked) != limit+1 { // the origins and the BBMD
			t.Errorf("%d nodes asked, want %d", len(asked), limit+1)
		}
		c := h.s.events.checks
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.claims) != 0 || len(c.queue) != 0 || c.running != 0 {
			t.Errorf("left: %d claims, %d queued, %d running", len(c.claims), len(c.queue), c.running)
		}
	})
}

// No check for a device that is no event recipient, for an origin that is no
// node, or while the device may not initiate (clause 16.1).
func TestForwardedClaimNotChecked(t *testing.T) {
	for name, f := range map[string]func(h *harness){
		"not a recipient": func(h *harness) { h.forwardIAm(fwdNode, endpointN(78), bacnet.Address{}, 201) },
		"initiation disabled": func(h *harness) {
			h.s.dcc.set(service.EnableDisableDisableInitiation, time.Time{})
			h.forwardIAm(fwdBBMD, fwdNode, bacnet.Address{}, 200)
		},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h, _ := forwardedHarness(t)
				f(h)
				h.silent(time.Minute)
			})
		})
	}
	for _, a := range []string{"255.255.255.255", "0.0.0.0", "224.0.0.1"} {
		t.Run(a, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h, _ := forwardedHarness(t)
				h.forwardIAm(fwdBBMD, bip.NewEndpoint(netip.AddrPortFrom(netip.MustParseAddr(a), 47808)), bacnet.Address{}, 200)
				h.expectCheck(fwdBBMD, bacnet.Address{}, 200) // never the origin
			})
		})
	}
	if unicastNode(bip.Endpoint{}) {
		t.Error("no endpoint is a node")
	}
}

// With a route decision a device on a remote network is reached through the
// router table, so its I-Am needs no check.
func TestForwardedRecipientWithRouteDecision(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h, ai := forwardedHarness(t, WithRouteDecision(allowAll))
		h.forwardIAm(fwdBBMD, fwdNode, behindNode, 200)
		h.silent(0)
		if got := h.alarm(ai, 95); got.pkt.Destination != fwdNode || got.npdu.Destination != behindNode {
			t.Errorf("notification to %v (%v)", got.pkt.Destination, got.npdu.Destination)
		}
	})
}

// Close does not wait for the answer to a check.
func TestForwardedClaimAndClose(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h, _ := forwardedHarness(t)
		h.forwardIAm(fwdBBMD, fwdNode, bacnet.Address{}, 200)
		h.expectCheck(fwdNode, bacnet.Address{}, 200)
		start := time.Now()
		_ = h.s.Close()
		if d := time.Since(start); d != 0 {
			t.Errorf("Close took %v", d)
		}
		h.s.events.checks.add(200, peer{origin: fwdNode, immediate: fwdBBMD}) // nothing runs any more
	})
}

// I-Am and I-Have for a remote network whose Who-Is or Who-Has a BBMD
// forwarded go out as a local broadcast with the DNET; one that came from
// the router itself is answered through it, as before.
func TestAnswerToForwardedWhoIs(t *testing.T) {
	name := bacnet.CharacterString{Value: "AV-1"}
	whoHas := mustEncode(t)(service.EncodeWhoHas(service.WhoHas{Name: &name}))
	for _, tc := range []struct {
		svc     uint8
		payload []byte
	}{{apdu.ServiceWhoIs, nil}, {apdu.ServiceWhoHas, whoHas}} {
		for _, forwarded := range []bool{true, false} {
			t.Run(fmt.Sprintf("service %d forwarded %v", tc.svc, forwarded), func(t *testing.T) {
				inBubble(t, func(t *testing.T) {
					h := newHarness(t)
					n := npdu.NPDU{Version: npdu.Version1, Source: behindNode, Destination: bacnet.GlobalBroadcast(),
						APDU: apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: tc.svc, Payload: tc.payload})}
					if forwarded {
						h.forward(fwdBBMD, fwdNode, n)
					} else {
						h.injectFrom(fwdNode, bvlc.FunctionOriginalBroadcastNPDU, n)
					}
					got := h.next()
					if got.npdu.Destination != bacnet.RemoteBroadcast(9) || got.pkt.Broadcast != forwarded || (!forwarded && got.pkt.Destination != fwdNode) {
						t.Errorf("answer to %v, broadcast %v, DNET %v", got.pkt.Destination, got.pkt.Broadcast, got.npdu.Destination)
					}
				})
			})
		}
	}
}

// Of two claims for one device that the workers take in the other order, the
// one that arrived last is checked.
func TestForwardedClaimsOutOfOrder(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h, _ := forwardedHarness(t)
		now := time.Now()
		c := h.s.events.checks
		claim := func(n int, heard time.Time) { c.add(200, peer{origin: endpointN(n), immediate: fwdBBMD, heard: heard}) }
		claim(100, now)
		h.expectCheck(endpointN(100), bacnet.Address{}, 200)
		claim(102, now.Add(2))
		claim(101, now.Add(1))
		c.mu.Lock()
		defer c.mu.Unlock()
		if got := c.claims[200].origin; got != endpointN(102) {
			t.Errorf("%v waits, want the later %v", got, endpointN(102))
		}
	})
}
