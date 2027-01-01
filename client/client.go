// SPDX-License-Identifier: MIT

// Package client implements a BACnet/IP supervisory client runtime.
//
// One Client instance represents one local BACnet/IP data-link endpoint.
// The client composes bvlc → npdu → apdu → service layers.
package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/group"
	"github.com/otfabric/go-bacnet/internal/guard"
	"github.com/otfabric/go-bacnet/internal/lane"
	"github.com/otfabric/go-bacnet/internal/link"
	"github.com/otfabric/go-bacnet/npdu"
)

// Client is a BACnet/IP supervisory client.
type Client struct {
	cfg    config
	tr     Transport
	reg    *Registry
	tx     *txManager
	clock  clock.Clock
	diag   diag.Sink
	limits bacnet.DecodeLimits

	// indications numbers what the Authorizer is asked (Indication.ID).
	indications atomic.Uint64

	// The application's callbacks run on goroutines of their own, never on
	// the receive loop: facts delivers the observer's facts, obs what goes
	// to the diagnostic function and the logger, so that neither of those
	// delays a fact or takes its place; handlers the EventNotification handler
	// (without an event dispatcher), the Who-Am-I handler and the
	// unsubscribed COV handler; decisions
	// asks the Authorizer about the indications, in the order they arrived,
	// and acts on those it allows. Each is bounded: what does not fit is
	// dropped and counted.
	facts     *lane.Lane
	obs       *lane.Lane
	handlers  *lane.Lane
	decisions *lane.Lane
	// undecided counts the indications Close discarded before the
	// Authorizer was asked about them.
	undecided atomic.Uint64
	// refusalsUnobserved counts the FactSendRefused facts not delivered
	// because Close had begun (FactsDropped).
	refusalsUnobserved atomic.Uint64
	// overrun is set while a decision the client stopped waiting for at
	// its deadline still runs; decisionsOverrun and decisionsSkipped
	// count those decisions and the indications refused meanwhile.
	overrun          atomic.Bool
	decisionsOverrun atomic.Uint64
	decisionsSkipped atomic.Uint64

	mu      sync.Mutex
	closed  bool
	closeCh chan struct{}
	// closeDone is closed when the call of Close that closes the client
	// returns.
	closeDone chan struct{}
	// gr counts the client's goroutines for Close and runs the
	// application's callbacks (Call), so that Close may be called from
	// them and bounds its wait for them.
	gr      *group.Group
	routers *routerCache
	fd      *fdState
	subs    *subscriptionManager
	seg     *segmentReceiver
	objReg  *objectRegistry

	eventMu                sync.Mutex
	eventHandler           EventNotificationHandler
	whoAmIHandler          WhoAmIHandler
	unsubscribedCOVHandler UnsubscribedCOVHandler
	eventStream            *eventStream
	eventDispatcher        *eventDispatcher

	auditMu     sync.Mutex
	auditStream *auditStream

	bvlcOps bvlcOps
}

// New validates the options, opens the BACnet/IP UDP socket (unless
// WithTransport supplies a transport) and starts the receive loop. With
// WithForeignDevice it also starts registering with the BBMD in the
// background; New does not wait for the result (see ForeignDeviceRegistered).
//
// An invalid option value fails with an error wrapping
// bacnet.ErrInvalidConfig; a socket that cannot be opened fails with the
// operating-system error. Close the returned Client to release the socket.
func New(opts ...Option) (*Client, error) {
	cfg := defaultConfig()
	for _, opt := range opts {
		opt(&cfg)
	}
	fail := func(err error) (*Client, error) {
		if cfg.transport != nil {
			_ = cfg.transport.Close()
		}
		return nil, err
	}
	if len(cfg.errs) > 0 {
		return fail(errors.Join(cfg.errs...))
	}
	cfg.limits = cfg.limits.Normalize()
	if cfg.clock == nil {
		cfg.clock = clock.Real{}
	}
	gr := new(group.Group)
	obs := lane.New(lane.DefaultLimit, nil)
	cfg.diag = newDiagSink(cfg.logger, cfg.diagFn, gr.Call, obs)
	if err := validateAdvertisedMaxAPDU(cfg.advertisedMaxAPDU, cfg.limits.MaxAPDUSize); err != nil {
		return fail(fmt.Errorf("%w: %w", bacnet.ErrInvalidConfig, err))
	}
	if cfg.eventDispatcher != nil && cfg.eventDispatcher.Handler == nil {
		return fail(fmt.Errorf("%w: %w: EventDispatcher Handler required", bacnet.ErrInvalidConfig, bacnet.ErrMalformed))
	}
	var fd *fdState
	if cfg.fd != nil {
		var err error
		if fd, err = newFDState(*cfg.fd, cfg.clock, cfg.diag); err != nil {
			return fail(fmt.Errorf("%w: %w", bacnet.ErrInvalidConfig, err))
		}
		if cfg.fdJitter != nil {
			fd.jitter = cfg.fdJitter
		}
	}

	var tr Transport
	if cfg.transport != nil {
		tr = cfg.transport
	} else {
		var err error
		tr, err = newUDPTransport(cfg)
		if err != nil {
			return nil, err
		}
	}

	c := &Client{
		cfg:                    cfg,
		tr:                     tr,
		reg:                    newRegistry(cfg.diag, cfg.clock, cfg.registry),
		tx:                     newTxManager(cfg.maxTransactions, cfg.clock.Now),
		clock:                  cfg.clock,
		diag:                   cfg.diag,
		limits:                 cfg.limits,
		closeCh:                make(chan struct{}),
		closeDone:              make(chan struct{}),
		gr:                     gr,
		routers:                newRouterCache(),
		subs:                   newSubscriptionManager(cfg.diag),
		seg:                    newSegmentReceiver(cfg.limits, cfg.diag, cfg.clock, cfg.segmentTimeout, cfg.segmentReceiveWindow),
		objReg:                 newObjectRegistry(cfg.diag, cfg.clock, cfg.registry),
		eventHandler:           cfg.eventHandler,
		whoAmIHandler:          cfg.whoAmIHandler,
		unsubscribedCOVHandler: cfg.unsubscribedCOVHandler,
		facts:                  lane.New(lane.DefaultLimit, nil),
		obs:                    obs,
		handlers:               lane.New(lane.DefaultLimit, nil),
		decisions:              lane.New(maxPendingDecisions, nil),
	}
	gr.Go(c.facts.Run)
	gr.Go(c.obs.Run)
	gr.Go(c.handlers.Run)
	gr.Go(c.decisions.Run)
	if cfg.eventDispatcher != nil {
		c.eventDispatcher = newEventDispatcher(*cfg.eventDispatcher, cfg.diag, gr)
	}
	c.fd = fd
	gr.Go(c.recvLoop)
	if c.fd != nil {
		gr.Go(c.fdLoop)
	}
	return c, nil
}

// Close stops the client and releases its socket. It is idempotent and safe
// to call concurrently with any other method. The first call closes the
// client and returns the error, if any; every other call waits until the
// first has returned, and returns nil.
//
// Requests still waiting for a response return bacnet.ErrClosed, wrapped in
// *bacnet.OutcomeUnknownError when the request was a write that had already
// been sent. COV subscriptions end with a Closed event and are not cancelled
// on the devices (they lapse with their lifetime); close each Subscription
// first to cancel it. An open EventStream and AuditStream end as well. A
// foreign-device registration is left to expire with its TTL.
//
// Close waits for the client's goroutines, and for the application's
// callbacks they run (handlers, the event dispatcher's handler, the
// Authorizer, the observer, the diagnostic function and the logger), up to
// the close timeout (WithCloseTimeout, DefaultCloseTimeout). The event
// dispatcher, and the queues of facts, diagnostics and handler calls,
// deliver what they hold meanwhile; the indications still waiting for the
// Authorizer are discarded. A callback that has not returned by then is
// abandoned: Close returns without it, and Abandoned counts it until it
// returns. What is still queued then is discarded, and no callback is
// started any more; Abandoned counts these too.
//
// The transport's Close runs on a goroutine of its own and is waited for
// within the close timeout too: one that has not returned by then is
// abandoned like a callback, and Close returns an error that matches
// context.DeadlineExceeded. Otherwise Close returns what it returned. It may match
// that too when the transport's Close returned a timeout of its own:
// Abandoned tells whether it is still running.
//
// Close may be called from such a callback. It then does not wait for the
// callbacks in progress, the one that called it included: it abandons them
// at once, as at its bound, counted in Abandoned, and delivers nothing
// still queued, and the client sends nothing more: an indication refused
// because of it is not answered. Close recognises such a callback by the
// client's function that called it on the stack, whichever client,
// server, node or hub called it: a Close called there of another client
// abandons that client's callbacks at once as well. Called from a goroutine the callback
// started, Close waits as from any other goroutine, within its bound.
//
// A call from such a callback, or from the transport's Close, while another
// call closes the client does not wait for that call, which may be waiting
// for it.
func (c *Client) Close() error {
	onCallback := guard.OnCallback()
	if onCallback {
		// The callback that called Close is not waited for, nor any
		// other the client runs.
		c.gr.Abandon()
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		if !onCallback && !c.gr.OnRelease() {
			<-c.closeDone
		}
		return nil
	}
	c.closed = true
	close(c.closeCh)
	c.mu.Unlock()
	defer close(c.closeDone)
	c.gr.Stop()

	c.tx.abortAll(bacnet.ErrClosed)
	c.seg.abortAll()
	c.subs.closeAll()
	c.closeStreams()
	if c.fd != nil {
		c.fd.stop()
	}
	if c.eventDispatcher != nil {
		c.eventDispatcher.close()
	}
	// The indications still waiting for a decision are not decided; the
	// queued facts, diagnostics and handler calls are delivered within the
	// close timeout, as the event dispatcher's are.
	c.undecided.Add(uint64(c.decisions.Discard()))
	c.handlers.Close()
	c.facts.Close()
	c.obs.Close()
	bound := time.NewTimer(c.cfg.closeTimeout)
	defer bound.Stop()
	// The transport may be the application's: its Close runs apart, while
	// the client's goroutines end.
	var err error
	closing := c.gr.Release(func() { err = c.tr.Close() })
	c.gr.WaitFor(c.cfg.closeTimeout)
	if r := closing(bound.C); !r.Returned {
		return group.ReleaseError("client: transport", r)
	}
	return err
}

// Abandonment is what Close left behind (Client.Abandoned).
type Abandonment struct {
	// Running counts the executions of the application's callbacks that
	// Close stopped waiting for and that have not returned yet.
	Running int
	// Total counts the executions Close stopped waiting for, returned or
	// not.
	Total uint64
	// Discarded counts the callback calls not made once Close had
	// abandoned the client's callbacks, or after Close was called from a
	// callback on that callback's goroutine: deliveries the event
	// dispatcher still had queued, diagnostics, facts and handler calls,
	// and the indications still waiting for the Authorizer when Close was
	// called.
	Discarded uint64
}

// Abandoned reports what Close left behind. It is zero until Close has
// returned without waiting for a callback, or skipped one.
func (c *Client) Abandoned() Abandonment {
	running, total, discarded := c.gr.Abandonment()
	return Abandonment{Running: running, Total: total, Discarded: discarded + c.undecided.Load()}
}

// ObservationsDropped returns how many of the application's callback calls
// the client dropped because their queue was full or the client was
// closed: facts, diagnostics (and their log entries), and
// EventNotification, Who-Am-I and unsubscribed COV handler calls. The next call delivered
// after a drop from the same queue carries the number dropped just before
// it (LostBefore). FactsDropped counts the facts among them.
func (c *Client) ObservationsDropped() uint64 {
	return c.FactsDropped() + c.obs.Dropped() + c.handlers.Dropped()
}

// FactsDropped returns how many facts the client did not deliver to the
// observer because the queue of the facts was full or the client was
// closed. Diagnostics, log records and handler calls have queues of their
// own: they are not counted here and never cause a fact to be dropped.
func (c *Client) FactsDropped() uint64 { return c.facts.Dropped() + c.refusalsUnobserved.Load() }

// Devices returns the device observation registry snapshot.
func (c *Client) Devices() []DeviceObservation {
	return c.reg.Observations()
}

// LocalEndpoint returns the local B/IP endpoint.
func (c *Client) LocalEndpoint() bip.Endpoint {
	return c.tr.Local()
}

func (c *Client) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Receive-error backoff bounds. A transport that keeps failing (interface
// down, socket error) must not turn the receive loop into a busy loop.
const (
	recvBackoffMin = 5 * time.Millisecond
	recvBackoffMax = 500 * time.Millisecond
)

func (c *Client) recvLoop() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-c.closeCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	backoff := recvBackoffMin
	for {
		pkt, err := c.tr.Recv(ctx)
		if err != nil {
			if c.isClosed() {
				return
			}
			c.diag.Report(diag.Event{
				Kind:    diag.KindTransport,
				Message: "receive failed",
				Fields:  map[string]any{"error": err.Error(), "retry_in": backoff.String()},
			})
			select {
			case <-c.closeCh:
				return
			case <-time.After(backoff):
			}
			if backoff *= 2; backoff > recvBackoffMax {
				backoff = recvBackoffMax
			}
			continue
		}
		backoff = recvBackoffMin
		c.handlePacket(pkt)
	}
}

type packetSource struct {
	bacnetAddress bacnet.Address
	origin        bip.Endpoint
	immediate     bip.Endpoint
}

func (c *Client) handlePacket(pkt InboundPacket) {
	msg, err := bvlc.Parse(pkt.Data, c.limits)
	if err != nil {
		c.diag.Report(diag.Event{Kind: diag.KindMalformed, Message: err.Error()})
		return
	}
	if !pkt.ImmediatePeer.IsValid() {
		c.diag.Report(diag.Event{
			Kind:    diag.KindBVLC,
			Message: "inbound packet discarded: non-IPv4 or invalid immediate peer",
			Fields:  map[string]any{"immediate": pkt.ImmediatePeer.String()},
		})
		return
	}
	origin := pkt.ImmediatePeer
	payload := msg.Payload
	switch msg.Function {
	case bvlc.FunctionOriginalUnicastNPDU:
		// origin == immediate
	case bvlc.FunctionOriginalBroadcastNPDU:
		// A foreign device neither initiates nor executes an
		// Original-Broadcast-NPDU on its local subnet (J.2.12,
		// interpretation IC 135-2024-8): that subnet is not its BACnet/IP
		// network. Its network's broadcasts arrive from the BBMD as
		// Forwarded-NPDU.
		if c.fd != nil {
			c.diag.Report(diag.Event{
				Kind:    diag.KindForeignDevice,
				Message: "local Original-Broadcast-NPDU ignored (foreign device)",
				Fields:  map[string]any{"from": pkt.ImmediatePeer.String()},
			})
			return
		}
	case bvlc.FunctionDistributeBroadcastToNetwork:
		// DBTN is a BBMD-directed request. client is not a BBMD server.
		c.diag.Report(diag.Event{
			Kind:    diag.KindBVLC,
			Message: "inbound Distribute-Broadcast-To-Network ignored (client is not a BBMD)",
			Fields:  map[string]any{"from": pkt.ImmediatePeer.String()},
		})
		return
	case bvlc.FunctionForwardedNPDU:
		// When foreign-device mode is active, only the configured BBMD may forward.
		if c.fd != nil && !pkt.ImmediatePeer.Equal(c.fd.bbmd) {
			c.diag.Report(diag.Event{
				Kind:    diag.KindForeignDevice,
				Message: "Forwarded-NPDU from non-BBMD peer rejected",
				Fields:  map[string]any{"from": pkt.ImmediatePeer.String()},
			})
			return
		}
		origin = link.Origin(msg, pkt.ImmediatePeer)
	case bvlc.FunctionResult,
		bvlc.FunctionReadBroadcastDistributionTableAck,
		bvlc.FunctionReadForeignDeviceTableAck:
		_ = c.handleBVLCManagement(msg, pkt.ImmediatePeer)
		return
	case bvlc.FunctionRegisterForeignDevice:
		return
	default:
		// Unsupported BVLC functions never reach the NPDU layer.
		return
	}
	if !origin.IsValid() {
		c.diag.Report(diag.Event{
			Kind:    diag.KindBVLC,
			Message: "inbound NPDU discarded: non-IPv4 or invalid endpoint",
			Fields: map[string]any{
				"origin":    origin.String(),
				"immediate": pkt.ImmediatePeer.String(),
			},
		})
		return
	}
	if len(payload) == 0 {
		return
	}
	n, _, err := npdu.Parse(payload, c.limits)
	if err != nil {
		c.diag.Report(diag.Event{Kind: diag.KindMalformed, Message: err.Error()})
		return
	}
	src := packetSource{
		bacnetAddress: n.Source,
		origin:        origin,
		immediate:     pkt.ImmediatePeer,
	}
	if n.Source.MAC().IsZero() && n.Source.Scope() == 0 {
		// No SADR: derive local station from origin IP MAC (BIP 6-octet).
		addr, ok := bipMACAddress(origin)
		if !ok {
			c.diag.Report(diag.Event{
				Kind:    diag.KindBVLC,
				Message: "inbound NPDU discarded: cannot derive IPv4 MAC from endpoint",
				Fields:  map[string]any{"origin": origin.String()},
			})
			return
		}
		src.bacnetAddress = addr
	}
	if n.NetworkMessage {
		if routerMessage(n.NetMsgType) && c.cfg.authorizer != nil {
			ind := indication(IndicationNetwork, 0, 0, n.NetMsgData, src)
			ind.Message = n.NetMsgType
			own := npdu.NPDU{NetworkMessage: true, NetMsgType: n.NetMsgType, NetMsgData: bytes.Clone(n.NetMsgData)}
			c.decide(ind, func() { c.handleNetworkMessage(own, src) }, nil)
			return
		}
		c.handleNetworkMessage(n, src)
		return
	}
	if len(n.APDU) == 0 {
		return
	}
	pdu, err := apdu.Parse(n.APDU, c.limits)
	if err != nil {
		c.diag.Report(diag.Event{Kind: diag.KindMalformed, Message: err.Error()})
		return
	}
	c.dispatchAPDU(pdu, src, n)
}

func bipMACAddress(ep bip.Endpoint) (bacnet.Address, bool) {
	mac, ok := link.MAC(ep)
	if !ok {
		return bacnet.Address{}, false
	}
	return bacnet.LocalStation(mac), true
}

func (c *Client) dispatchAPDU(pdu apdu.PDU, src packetSource, n npdu.NPDU) {
	switch pdu.Type {
	case apdu.TypeUnconfirmedRequest:
		c.handleUnconfirmed(pdu.UnconfirmedRequest, src)
	case apdu.TypeSimpleACK, apdu.TypeComplexACK, apdu.TypeError, apdu.TypeReject, apdu.TypeAbort:
		c.handleConfirmedResponse(pdu, src)
	case apdu.TypeSegmentACK:
		c.seg.handleSegmentACK(pdu.SegmentACK, src)
	case apdu.TypeConfirmedRequest:
		// Client may receive confirmed COV notifications.
		c.handleConfirmedIndication(pdu.ConfirmedRequest, src, n.Destination)
	default:
		c.diag.Report(diag.Event{Kind: diag.KindUnexpectedAPDU, Message: fmt.Sprintf("type %v", pdu.Type)})
	}
}

func (c *Client) sendNPDU(ctx context.Context, dest bip.Endpoint, broadcast bool, n npdu.NPDU) error {
	fn := bvlc.FunctionOriginalUnicastNPDU
	if broadcast {
		fn = bvlc.FunctionOriginalBroadcastNPDU
		if c.fd != nil {
			// A foreign device broadcasts through its BBMD only, with
			// Distribute-Broadcast-To-Network (J.2.10): it never initiates an
			// Original-Broadcast-NPDU (J.2.12, IC 135-2024-8), so not at all
			// until the BBMD has accepted its registration.
			if !c.fd.registered() {
				return bacnet.ErrNotRegistered
			}
			fn = bvlc.FunctionDistributeBroadcastToNetwork
			dest = c.fd.bbmd
			broadcast = false
		}
	}
	_, frame, err := link.Frame(fn, n)
	if err != nil {
		return err
	}
	return c.send(ctx, OutboundPacket{Data: frame, Destination: dest, Broadcast: broadcast})
}

// send hands one datagram to the transport. Once the client is closed the
// transport's own failure ("use of closed network connection") says nothing
// a caller can act on: it is reported as bacnet.ErrClosed.
func (c *Client) send(ctx context.Context, pkt OutboundPacket) error {
	if c.gr.Abandoning() {
		// Close abandoned the client's code, from that code before it
		// marked the client closed: nothing more is sent.
		return bacnet.ErrClosed
	}
	err := c.tr.Send(ctx, pkt)
	if err != nil && ctx.Err() == nil && c.isClosed() {
		return fmt.Errorf("%w: %v", bacnet.ErrClosed, err)
	}
	return err
}

func (c *Client) sendAPDU(ctx context.Context, dest bip.Endpoint, broadcast bool, destAddr bacnet.Address, expectingReply bool, apduBytes []byte) error {
	return c.sendNPDU(ctx, dest, broadcast, link.APDU(destAddr, expectingReply, c.cfg.hopCount, apduBytes))
}
