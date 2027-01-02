// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// Option configures a Server.
type Option func(*config)

type config struct {
	transport      bip.Transport
	port           int
	localAddr      string
	reuseAddr      bool
	iface          string
	limits         bacnet.DecodeLimits
	logger         *slog.Logger
	diagFn         func(Diagnostic)
	workers        int
	sourceWorkers  int
	queue          int
	maxAPDU        uint16
	segmentation   bool
	maxSegments    int
	window         uint8
	apduTimeout    time.Duration
	segmentTimeout time.Duration
	retries        int
	segLimits      SegmentLimits
	recipLimits    RecipientLimits
	password       string
	maxCOV         int
	maxCOVRefs     int
	maxLifetime    time.Duration
	hooks          Hooks
	bbmd           BBMD
	clock          clock.Clock
	closeTimeout   time.Duration
	authorizer     Authorizer
	routeDecision  Authorizer
	observer       func(Fact)
	errs           []string
}

func defaultConfig() config {
	return config{
		limits:         defaultLimits(),
		workers:        4,
		queue:          64,
		maxAPDU:        1476,
		segmentation:   true,
		maxSegments:    64,
		window:         4,
		apduTimeout:    3 * time.Second,
		segmentTimeout: 2 * time.Second,
		retries:        3,
		segLimits:      defaultSegmentLimits(),
		recipLimits:    defaultRecipientLimits(),
		maxCOV:         256,
		maxCOVRefs:     4096,
		maxLifetime:    0,
		clock:          clock.Real{},
		closeTimeout:   DefaultCloseTimeout,
	}
}

// DefaultCloseTimeout is how long Close waits for the application's code
// that the server runs unless WithCloseTimeout sets another bound.
const DefaultCloseTimeout = 5 * time.Second

// WithCloseTimeout bounds how long Close waits, once it has cancelled the
// server's context, for the application's code that the server runs: the
// hooks, the objects, the Authorizer, the route decision, the BBMD, the
// observer, the diagnostic function and the logger, and for the
// transport's Close. Code still running then is abandoned and counted
// (Server.Abandoned); for the transport's, Close returns an error that
// matches context.DeadlineExceeded. The default is DefaultCloseTimeout; a bound that is not positive makes New fail.
func WithCloseTimeout(d time.Duration) Option {
	return func(c *config) {
		if d <= 0 {
			c.invalid("close timeout %v must be positive", d)
		}
		c.closeTimeout = d
	}
}

func (c *config) invalid(format string, a ...any) {
	c.errs = append(c.errs, fmt.Sprintf(format, a...))
}

// Hooks are the application's part in services that act on the device
// rather than on an object. Each runs for a worker with the request's
// deadline (an unconfirmed request's is the APDU timeout from the hook's
// call); a nil hook keeps the default given per field.
//
// The contract of a hook, and of every other piece of the application's
// code that the server calls (API.md, "Hooks"):
//
//   - Goroutine: a goroutine of its own that a request worker waits for, so
//     several hooks run at the same time. BeforeWrite also runs on the
//     housekeeping goroutine, for the writes a Schedule makes.
//   - Blocking: a hook that waits holds its worker up to the request's
//     deadline and 100 ms for it to return once its context ended, not
//     longer: the worker then goes on without it (see Bound).
//     With every worker held, requests wait in the queue and then get Abort
//     out-of-resources; the workers serve the sources in turn (WithWorkers).
//     On the housekeeping goroutine it delays polling and event time
//     delays; the expiry of COV subscriptions, DCC durations and
//     reassemblies runs on a goroutine of its own and is not delayed. The
//     context ends at the APDU timeout, counted from when the request
//     arrived, and at Close.
//   - Bound: a hook that has not returned by then refuses
//     what it was asked about (services/service-request-denied), is counted
//     in Server.Abandoned until it returns and reported as a callback
//     diagnostic; what it allows once it returns is not applied. Until it
//     returns, no hook is called and no decision asked for the requests of
//     the same source, which are refused the same way (see Authorizer).
//   - Objects: a method of an object of the application's own type, and an
//     object's Property functions, are bounded in the same way, by object:
//     one that has not returned by then fails the request with
//     device/operational-problem, and until it returns the server does not
//     call that object again for that source, whose requests about it are
//     answered with device/busy (Server.ObjectCallsOverrun,
//     Server.ObjectCallsSkipped). Requests about other objects are served.
//   - Late result: a hook that returns after its context ended has its
//     result discarded. What it allowed is not applied (the request is
//     answered with services/service-request-denied); what it did itself
//     (Reinitialize, TextMessage, PrivateTransfer) is not acknowledged. A
//     diagnostic of kind "transaction" reports it.
//   - Calling back: a hook may call the Server, the Device and its objects.
//   - Close: a hook may call Server.Close; Close then does not wait for the
//     goroutine the hook runs on.
//   - A hook that does not return normally is stopped at the server: a
//     confirmed request is answered with Abort (other), a diagnostic of kind
//     "callback" carries what the hook ended with and its stack, and the
//     server goes on.
type Hooks struct {
	// BeforeWrite is called before a WriteProperty, each write of a
	// WritePropertyMultiple, an AddListElement or RemoveListElement (the
	// Write then holds the elements as a constructed value), or an
	// AtomicWriteFile is applied, and before each write a Schedule makes to
	// the objects it references (that call comes from the housekeeping
	// goroutine, not from a worker, with the server's context). For
	// AtomicWriteFile the Write names File_Size and holds a constructed
	// value: the start position (Signed) followed by the data, one Octet
	// String for stream access or one per record for record access. A
	// returned error is sent as the answer (see object.Err). Default: allow.
	BeforeWrite func(ctx context.Context, obj bacnet.ObjectIdentifier, w object.Write) error
	// BeforeDelete is called before DeleteObject removes a deletable
	// object. Default: allow.
	BeforeDelete func(ctx context.Context, obj bacnet.ObjectIdentifier) error
	// AfterCreate learns of each object CreateObject created (Creation):
	// once the object is in the Device with its initial values, whether or
	// not the answer reaches the client. It is not called for a request
	// that failed, nor for an object the application adds.
	//
	// It is best-effort observation and no audit record. It runs on a
	// delivery goroutine of its own, one call at a time, in the order the
	// objects were completed, and no request waits for it: the answer may be
	// sent before, and another client may have changed or deleted the object
	// by then, and BeforeDelete may have been called for it first. What does not fit
	// its queue (ObservationQueue) is dropped and counted
	// (Server.CreationsDropped, Creation.LostBefore), and so is what is
	// queued when Close reaches its bound. A panic or runtime.Goexit in it
	// is reported as a callback diagnostic and changes nothing else.
	AfterCreate func(Creation)
	// Reinitialize is called for ReinitializeDevice after the password was
	// checked; the SimpleACK is sent when it returns nil. Default:
	// acknowledge COLDSTART, WARMSTART and ACTIVATE_CHANGES and do nothing,
	// and refuse START_BACKUP to ABORT_RESTORE with
	// services/service-request-denied (there is no backup procedure). With
	// WARMSTART and ACTIVATE_CHANGES the server then activates the pending
	// changes of the objects (object.ChangesActivator), unless the hook
	// returned an error.
	Reinitialize func(ctx context.Context, state service.ReinitializedStateOfDevice) error
	// TimeSync is called for TimeSynchronization (utc false) and
	// UTCTimeSynchronization (utc true).
	//
	// The services below act only through their hook: without it they are
	// not listed in Protocol_Services_Supported, a confirmed request is
	// rejected with unrecognized-service and an unconfirmed one ignored.
	TimeSync func(t service.TimeSynchronization, utc bool)
	// PrivateTransfer handles Confirmed/UnconfirmedPrivateTransfer. For a
	// confirmed one the returned elements are the resultBlock.
	PrivateTransfer func(ctx context.Context, p service.PrivateTransfer, confirmed bool) ([]bacnet.Element, error)
	// TextMessage handles Confirmed/UnconfirmedTextMessage.
	TextMessage func(ctx context.Context, m service.TextMessage, confirmed bool) error
	// WriteGroup handles WriteGroup.
	WriteGroup func(ctx context.Context, w service.WriteGroup)
}

// Diagnostic is a non-fatal event of the server (a malformed frame, a
// dropped request, a failed send).
type Diagnostic struct {
	Kind    string
	Message string
	Fields  map[string]any
	// LostBefore counts the diagnostics dropped just before this one
	// because their queue was full (ObservationQueue). Facts have a queue
	// of their own (Fact.LostBefore).
	LostBefore uint64
}

// WithTransport serves on t instead of opening a UDP socket. Close closes t.
func WithTransport(t bip.Transport) Option {
	return func(c *config) {
		if t == nil {
			c.invalid("nil transport")
		}
		c.transport = t
	}
}

// WithPort sets the UDP port (default 47808).
func WithPort(port int) Option {
	return func(c *config) {
		if port < 0 || port > 65535 {
			c.invalid("port %d outside 0..65535", port)
		}
		c.port = port
	}
}

// WithLocalAddr binds the UDP socket to host:port.
func WithLocalAddr(addr string) Option { return func(c *config) { c.localAddr = addr } }

// WithInterface limits broadcasts (I-Am, I-Have) to one interface.
func WithInterface(name string) Option { return func(c *config) { c.iface = name } }

// WithReuseAddr binds the server's UDP socket with SO_REUSEADDR
// (bip.UDPConfig.ReuseAddr), so that it can share its port with other
// sockets that set it on other addresses of the host, such as a socket on a
// broadcast address. Two sockets that set it on the same address and port
// share the unicasts in a way the system chooses: bind only one there.
// On Linux any other local process that sets the option too can bind the same
// address and port and take the unicasts: use it only on a host whose
// processes are trusted.
// Unix only; elsewhere New fails. Unused with WithTransport.
func WithReuseAddr() Option { return func(c *config) { c.reuseAddr = true } }

// defaultLimits are bacnet.DefaultDecodeLimits with no APDU bound below the
// datagram bound. Max_APDU_Length_Accepted (WithMaxAPDU) is what requesters
// are told to send, but some exceed it: BACpypes3 0.0.110 fills each segment
// of a segmented request with Max APDU octets of service data and adds the
// 6-octet header, so its segments are 1482 octets for a 1476-octet device.
// The datagram bound already limits the allocation.
func defaultLimits() bacnet.DecodeLimits {
	l := bacnet.DefaultDecodeLimits()
	l.MaxAPDUSize = l.MaxDatagramSize
	return l
}

// WithDecodeLimits sets the decode limits for inbound frames. The default
// is bacnet.DefaultDecodeLimits with MaxAPDUSize raised to MaxDatagramSize,
// so an APDU longer than Max_APDU_Length_Accepted is still served; set
// MaxAPDUSize to drop such frames.
func WithDecodeLimits(l bacnet.DecodeLimits) Option {
	return func(c *config) { c.limits = l.Normalize() }
}

// WithLogger logs diagnostics. The server is silent without it. The
// logger's handler runs on the delivery goroutine of the diagnostics, like
// the diagnostic function (WithDiagnosticFunc); a record that follows dropped
// diagnostics has the attribute lost_before.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.logger = l } }

// WithDiagnosticFunc receives every diagnostic. The goroutine of the
// server that noticed the condition (the receive loop, a worker,
// housekeeping, a notification) queues it without waiting, and the
// function runs on the delivery goroutine of the diagnostics, one
// diagnostic at a time, in order, together with the logger's handler
// (WithLogger). The observer (WithObserver) has a queue and a goroutine of
// its own, and may run at the same time. While it is slow the queue fills
// (ObservationQueue), and what does not fit is dropped and counted
// (ObservationsDropped, Diagnostic.LostBefore). It may call Server.Close.
// A function that does not return normally is stopped by the server and
// reported to the logger of WithLogger, if there is one.
func WithDiagnosticFunc(fn func(Diagnostic)) Option { return func(c *config) { c.diagFn = fn } }

// WithWorkers sets the number of request workers (default 4) and the
// number of requests that may wait for one (default 64). The requests of
// one source (the datagram sender's IPv4 address, whatever the port, or
// its IPv6 /64) run on an eighth of the workers at most (at least one;
// WithSourceWorkers), so that one source's slow requests leave the other
// workers to other sources; its other requests wait. Once half of the
// queue is taken, they take at most an eighth of its places (at least
// one), so that one source fills half of it at most and the rest holds
// four more sources' shares. A request that an idle worker takes at once
// needs no place, nor does the first request that waits behind those of its
// source while a worker is idle; the others of a source whose requests run
// on all the workers it may have do. The workers take the
// requests of the source with the fewest running first, and the sources in
// turn. A confirmed request that finds the queue full, or its source's
// share of it taken, is answered with Abort (out-of-resources); an
// unconfirmed one is dropped.
func WithWorkers(workers, queue int) Option {
	return func(c *config) {
		if workers < 1 || queue < 0 {
			c.invalid("workers %d / queue %d", workers, queue)
		}
		c.workers, c.queue = workers, queue
	}
}

// WithSourceWorkers sets how many workers run the requests of one source
// (WithWorkers) at a time at most, 1 or more; the default is an eighth of
// the workers, at least one. It is capped at all workers but one, so that
// one source whose requests are slow always leaves a worker to the other
// sources. With a single worker it is 1, and that worker serves the
// sources in turn.
func WithSourceWorkers(n int) Option {
	return func(c *config) {
		if n < 1 {
			c.invalid("source workers %d", n)
		}
		c.sourceWorkers = n
	}
}

// WithMaxAPDU sets Max_APDU_Length_Accepted (50..1476, default 1476).
func WithMaxAPDU(size uint16) Option {
	return func(c *config) {
		if size < 50 || size > 1476 {
			c.invalid("max APDU %d outside 50..1476", size)
		}
		c.maxAPDU = size
	}
}

// WithSegmentation sets segmentation support: maxSegments (2..255; 0
// disables segmentation) and the proposed window size (1..127).
func WithSegmentation(maxSegments int, window uint8) Option {
	return func(c *config) {
		if maxSegments == 0 {
			c.segmentation = false
			return
		}
		if maxSegments < 2 || maxSegments > 255 || window < 1 || window > 127 {
			c.invalid("segmentation %d segments, window %d", maxSegments, window)
		}
		c.segmentation, c.maxSegments, c.window = true, maxSegments, window
	}
}

// SegmentLimits bound the server's segmented transactions as a whole. A
// zero field keeps its default.
type SegmentLimits struct {
	// Reassemblies bounds the segmented requests being reassembled at once
	// (default 64); ReassembliesPerOrigin bounds those from one B/IP node
	// (default 16), and ReassemblyOctets the octets they buffer together
	// (default 4 MiB). The first segment of a request beyond them is
	// answered with Abort out-of-resources.
	Reassemblies          int
	ReassembliesPerOrigin int
	ReassemblyOctets      int
	// Replies bounds the segmented replies being transmitted at once
	// (default 32), RepliesPerOrigin those to one B/IP node (default 8). A
	// request whose reply would exceed them is answered with Abort
	// out-of-resources.
	Replies          int
	RepliesPerOrigin int
}

func defaultSegmentLimits() SegmentLimits {
	return SegmentLimits{
		Reassemblies: 64, ReassembliesPerOrigin: 16, ReassemblyOctets: 4 << 20,
		Replies: 32, RepliesPerOrigin: 8,
	}
}

// WithSegmentLimits bounds the segmented requests and replies in progress
// (see SegmentLimits). Negative values are invalid.
func WithSegmentLimits(l SegmentLimits) Option {
	return func(c *config) {
		if l.Reassemblies < 0 || l.ReassembliesPerOrigin < 0 || l.ReassemblyOctets < 0 || l.Replies < 0 || l.RepliesPerOrigin < 0 {
			c.invalid("segment limits %+v", l)
		}
		d := defaultSegmentLimits()
		pick := func(v, def int) int {
			if v <= 0 {
				return def
			}
			return v
		}
		c.segLimits = SegmentLimits{
			Reassemblies:          pick(l.Reassemblies, d.Reassemblies),
			ReassembliesPerOrigin: pick(l.ReassembliesPerOrigin, d.ReassembliesPerOrigin),
			ReassemblyOctets:      pick(l.ReassemblyOctets, d.ReassemblyOctets),
			Replies:               pick(l.Replies, d.Replies),
			RepliesPerOrigin:      pick(l.RepliesPerOrigin, d.RepliesPerOrigin),
		}
	}
}

// RecipientLimits bound what the server keeps and holds for the recipients
// of its notifications. A zero field keeps its default.
type RecipientLimits struct {
	// PendingPerDestination bounds the server's confirmed requests that
	// wait for an answer from one destination (default 8). Beyond it a
	// confirmed COV notification waits its turn and a confirmed event
	// notification is dropped with an "event" diagnostic. Whatever it is,
	// COV notifications to all destinations hold at most 224 of the
	// server's 256 invoke IDs, and wait for one beyond that, so that
	// recipients that do not answer them leave some to event
	// notifications. The questions that check a forwarded I-Am (see
	// Addresses) do not count: at most 16 wait for an answer in all.
	PendingPerDestination int
	// Addresses bounds the device address cache (default 256): the event
	// recipients whose I-Am the server keeps, and the Who-Is requests for
	// unbound recipients that are outstanding at once. A full cache makes
	// room by dropping the entry heard from longest ago. It also bounds
	// the recipients whose I-Am a BBMD forwarded and whose address is
	// being checked, by a ReadProperty of their Object_Identifier, or
	// waits for it.
	Addresses int
	// Routes bounds the router table (default 64), and the networks a
	// router is being asked for at once. A full table makes room by
	// dropping the route used or heard from longest ago.
	Routes int
	// RouteRecheck is the shortest time between two
	// Who-Is-Router-To-Network the server sends for one network because
	// another node than the router that answered shows up for it (default
	// 5 minutes).
	RouteRecheck time.Duration
}

func defaultRecipientLimits() RecipientLimits {
	return RecipientLimits{
		PendingPerDestination: maxPendingPerDestination,
		Addresses:             maxBindings,
		Routes:                maxRoutes,
		RouteRecheck:          routeRecheck,
	}
}

// WithRecipientLimits bounds the confirmed requests pending per
// destination, the device address cache, the router table and how often a
// route is asked for again (see RecipientLimits). Negative values are
// invalid.
func WithRecipientLimits(l RecipientLimits) Option {
	return func(c *config) {
		if l.PendingPerDestination < 0 || l.Addresses < 0 || l.Routes < 0 || l.RouteRecheck < 0 {
			c.invalid("recipient limits %+v", l)
		}
		d := defaultRecipientLimits()
		if l.PendingPerDestination <= 0 {
			l.PendingPerDestination = d.PendingPerDestination
		}
		if l.Addresses <= 0 {
			l.Addresses = d.Addresses
		}
		if l.Routes <= 0 {
			l.Routes = d.Routes
		}
		if l.RouteRecheck <= 0 {
			l.RouteRecheck = d.RouteRecheck
		}
		c.recipLimits = l
	}
}

// WithTransactionOptions sets APDU timeout, retries and segment timeout
// for the server's own confirmed requests (notifications) and segmented
// replies; they are also the values of the Device's APDU properties.
func WithTransactionOptions(apduTimeout time.Duration, retries int, segmentTimeout time.Duration) Option {
	return func(c *config) {
		if apduTimeout <= 0 || retries < 0 || segmentTimeout <= 0 {
			c.invalid("transaction options %v / %d / %v", apduTimeout, retries, segmentTimeout)
		}
		c.apduTimeout, c.retries, c.segmentTimeout = apduTimeout, retries, segmentTimeout
	}
}

// WithPassword sets the password that DeviceCommunicationControl and
// ReinitializeDevice must carry (at most 20 characters). Without it no
// password is checked.
func WithPassword(p string) Option {
	return func(c *config) {
		if len(p) > 20 {
			c.invalid("password longer than 20 octets")
		}
		c.password = p
	}
}

// WithCOVLimits bounds COV subscriptions (default 256) and their lifetime
// (0: no limit, which also admits indefinite subscriptions).
func WithCOVLimits(maxSubscriptions int, maxLifetime time.Duration) Option {
	return func(c *config) {
		if maxSubscriptions < 0 || maxLifetime < 0 {
			c.invalid("COV limits %d / %v", maxSubscriptions, maxLifetime)
		}
		c.maxCOV, c.maxLifetime = maxSubscriptions, maxLifetime
	}
}

// WithCOVReferenceLimit bounds the monitored references that all COV
// subscriptions hold together (default 4096): a SubscribeCOV counts two
// (Present_Value and Status_Flags), a SubscribeCOVProperty one or two, a
// SubscribeCOVPropertyMultiple one per listed property. A subscription
// beyond it fails with resources/no-space-to-add-list-element, as one
// beyond WithCOVLimits does.
func WithCOVReferenceLimit(n int) Option {
	return func(c *config) {
		if n < 1 {
			c.invalid("COV reference limit %d", n)
		}
		c.maxCOVRefs = n
	}
}

// WithHooks installs application hooks.
func WithHooks(h Hooks) Option { return func(c *config) { c.hooks = h } }

// withClock replaces the clock (tests).
func withClock(clk clock.Clock) Option { return func(c *config) { c.clock = clk } }
