// SPDX-License-Identifier: MIT

package client

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
)

// Option configures a Client.
type Option func(*config)

type config struct {
	iface                    string
	localAddr                string // host:port bind
	reuseAddr                bool
	port                     int
	limits                   bacnet.DecodeLimits
	advertisedMaxAPDU        uint16 // 0 = use limits.MaxAPDUSize
	clock                    clock.Clock
	fdJitter                 func(time.Duration) time.Duration // nil = equalJitter
	diag                     diag.Sink
	transport                Transport
	apduTimeout              time.Duration
	retryCount               int
	segmentTimeout           time.Duration
	segmentSendWindow        uint8
	segmentReceiveWindow     uint8
	maxTransactions          int
	fd                       *ForeignDeviceConfig
	hopCount                 uint8
	registry                 RegistryOptions
	deviceManagementEnabled  bool
	networkManagementEnabled bool
	eventHandler             EventNotificationHandler
	whoAmIHandler            WhoAmIHandler
	unsubscribedCOVHandler   UnsubscribedCOVHandler
	eventDispatcher          *EventDispatcherConfig
	logger                   *slog.Logger
	diagFn                   func(Diagnostic)
	authorizer               Authorizer
	observer                 func(Fact)
	allowedConfirmed         *serviceSet // nil: no per-service table
	allowedUnconfirmed       *serviceSet
	closeTimeout             time.Duration
	// errs collects option values rejected while applying options; New
	// returns them joined instead of running with a silently altered setup.
	errs []error
}

func (c *config) invalid(format string, args ...any) {
	c.errs = append(c.errs, fmt.Errorf("%w: "+format, append([]any{bacnet.ErrInvalidConfig}, args...)...))
}

// ForeignDeviceConfig registers with a single BBMD.
//
// TTL must be a whole number of seconds and at least 2s (wire encoding is
// uint16 seconds). Zero selects the default of 60s. Wire TTL and renew
// scheduling both use the normalized whole-second value.
//
// BVLC-Result correlation is by pending attempt and BBMD peer only: the wire
// has no generation field, so a delayed Result for an earlier attempt at the
// same BBMD cannot be distinguished from a Result for the current attempt.
type ForeignDeviceConfig struct {
	BBMD bip.Endpoint
	TTL  time.Duration
}

// Diagnostic is a public observability event.
type Diagnostic struct {
	Kind    string
	Message string
	Fields  map[string]any
	// LostBefore is the number of diagnostics (with their log entries) the
	// client dropped, because their queue was full or the client was
	// closed, just before this one (see Client.ObservationsDropped). Facts
	// have a queue of their own (Fact.LostBefore).
	LostBefore uint64
}

func defaultConfig() config {
	return config{
		port:                 bip.DefaultPort,
		limits:               defaultLimits(),
		clock:                clock.Real{},
		diag:                 diag.Discard{},
		apduTimeout:          3 * time.Second,
		retryCount:           3,
		segmentTimeout:       2 * time.Second,
		segmentSendWindow:    defaultSegmentSendWindow,
		segmentReceiveWindow: defaultSegmentReceiveWindow,
		maxTransactions:      255,
		hopCount:             255,
		closeTimeout:         DefaultCloseTimeout,
	}
}

// DefaultCloseTimeout is how long Close waits for the application's
// callbacks unless WithCloseTimeout sets another bound.
const DefaultCloseTimeout = 5 * time.Second

// WithCloseTimeout bounds how long Close waits for the application's
// callbacks that are running (handlers, the event dispatcher's handler, the
// Authorizer, the observer, the diagnostic function and the logger), and
// for the event dispatcher to deliver what it has queued, and for the
// transport's Close. Code still running then is abandoned and counted
// (Client.Abandoned); for the transport's, Close returns an error that
// matches context.DeadlineExceeded. The default is DefaultCloseTimeout; a bound that is not positive makes New fail.
func WithCloseTimeout(d time.Duration) Option {
	return func(c *config) {
		if d <= 0 {
			c.invalid("close timeout %v must be positive", d)
		}
		c.closeTimeout = d
	}
}

// WithSegmentWindow sets both the send proposed window and the receive actual
// window. Production defaults keep receive at 1 for peer compatibility while
// proposing 16 on send; use this option when both directions should share a
// larger window. A window outside 1..127 makes New fail.
func WithSegmentWindow(window uint8) Option {
	return func(c *config) {
		if window < 1 || window > 127 {
			c.invalid("segment window %d outside 1..127", window)
			return
		}
		c.segmentSendWindow = window
		c.segmentReceiveWindow = window
	}
}

// WithInterface restricts subnet-directed broadcasts to one network interface
// (UDP transport only).
//
// A broadcast is sent as one datagram to the directed broadcast address of
// each local subnet and one to the limited broadcast 255.255.255.255 on each
// interface (on Linux and macOS; elsewhere the system sends the limited
// broadcast once, on the interface of the default route). The
// subnets are those of the interface named here, or without this option of
// every interface that is up, broadcast-capable and not a loopback (only the
// subnet of the bound address when WithLocalAddr binds a specific one).
// Both forms are sent because devices differ in which one their socket
// receives; a device that receives both answers twice.
func WithInterface(name string) Option {
	return func(c *config) { c.iface = name }
}

// WithLocalAddr sets the UDP bind address (e.g. "0.0.0.0:47808"). Binding a
// specific unicast address stops most operating systems from delivering
// broadcast I-Am replies to the socket; prefer the wildcard address and
// WithInterface. Port 0 binds an ephemeral port, which works for unicast
// requests but not for peers that answer Who-Is by broadcast to 47808.
func WithLocalAddr(addr string) Option {
	return func(c *config) { c.localAddr = addr }
}

// WithReuseAddr binds the client's UDP socket with SO_REUSEADDR
// (bip.UDPConfig.ReuseAddr), so that it can share its port with other
// sockets that set it on other addresses of the host, such as a socket on a
// broadcast address. Two sockets that set it on the same address and port
// share the unicasts in a way the system chooses: bind only one there.
// On Linux any other local process that sets the option too can bind the same
// address and port and take the unicasts: use it only on a host whose
// processes are trusted.
// Unix only; elsewhere New fails. Unused with WithTransport.
func WithReuseAddr() Option {
	return func(c *config) { c.reuseAddr = true }
}

// WithPort sets the BACnet/IP UDP port the client binds and broadcasts to
// (default 47808). Zero selects the default; a port outside 0..65535 makes
// New fail. WithLocalAddr overrides the bind address but not the broadcast
// port.
func WithPort(port int) Option {
	return func(c *config) {
		if port < 0 || port > 65535 {
			c.invalid("port %d outside 0..65535", port)
			return
		}
		c.port = port
	}
}

// defaultLimits are bacnet.DefaultDecodeLimits with no APDU bound below the
// datagram bound, as in the server. Max_APDU_Length_Accepted is what peers
// are told to send (at most 1476 octets by default, the largest size the
// field encodes, clause 20.1.2.5), but some exceed it: legacy BACpypes 0.19.0
// fills each segment of a ComplexACK with Max APDU octets of service data and
// adds the 5-octet header, so its segments are 1481 octets for a 1476-octet
// requester. The datagram bound already limits the allocation.
func defaultLimits() bacnet.DecodeLimits {
	l := bacnet.DefaultDecodeLimits()
	l.MaxAPDUSize = l.MaxDatagramSize
	return l
}

// WithDecodeLimits sets parser/reassembly limits. The default is
// bacnet.DefaultDecodeLimits with MaxAPDUSize raised to MaxDatagramSize, so
// an APDU longer than the advertised Max APDU is still received; set
// MaxAPDUSize to drop such frames. Fields left zero take the values of
// bacnet.DefaultDecodeLimits (MaxAPDUSize 1476).
func WithDecodeLimits(l bacnet.DecodeLimits) Option {
	return func(c *config) { c.limits = l }
}

// WithAdvertisedMaxAPDU sets the Max APDU length accepted field in confirmed
// requests. When 0 (default), the client advertises DecodeLimits.MaxAPDUSize,
// at most 1476 octets (the largest encodable size).
//
// Validated at New: 0 or ≥ 50, encodable as a BACnet MaxAPDU code, and not
// greater than DecodeLimits.MaxAPDUSize. Non-discrete values floor to the next
// lower defined size when encoded (50/128/206/480/1024/1476).
//
// Use a value smaller than DecodeLimits.MaxAPDUSize to coax peers into
// segmenting ComplexACK responses without tightening the local parser bound.
// Some peers size segment payloads to the advertised maximum without reserving
// APDU header space; keeping the decode limit higher avoids dropping those
// segments.
func WithAdvertisedMaxAPDU(size uint16) Option {
	return func(c *config) { c.advertisedMaxAPDU = size }
}

// withClock injects a clock for deterministic in-package tests.
func withClock(clk clock.Clock) Option {
	return func(c *config) { c.clock = clk }
}

// withFDJitter replaces the jitter of the foreign-device retry delays, for
// deterministic in-package tests.
func withFDJitter(j func(time.Duration) time.Duration) Option {
	return func(c *config) { c.fdJitter = j }
}

// WithDiagnosticFunc registers a callback for client diagnostics: malformed
// or unexpected frames, responses that match no transaction, route and
// foreign-device changes, dropped queue entries. See OBSERVABILITY.md for the
// kinds.
//
// The callback runs on a goroutine of its own, never on the receive loop or
// a timer: the client queues each diagnostic, together with the log
// entries, without waiting, and delivers them one at a
// time in the order they were reported. The queue holds 256 entries; a
// diagnostic that does not fit, or that is reported once the client is
// closed, is dropped and counted (Client.ObservationsDropped), and the next
// one delivered carries the number dropped just before it (LostBefore). A
// callback that blocks delays only the diagnostics and log entries queued
// behind it; the observer's facts (WithObserver) have a queue and a
// goroutine of their own, so the two may run at the same time. A panic is recovered and logged; Close may be called
// from the callback. Nil removes the callback. It may be combined with
// WithLogger.
func WithDiagnosticFunc(fn func(Diagnostic)) Option {
	return func(c *config) { c.diagFn = fn }
}

// WithLogger logs client diagnostics through l. The client is silent without
// it: nil (the default) disables logging, and slog.Default is never used.
//
// Each entry has the message of the diagnostic, a "kind" attribute, a
// "lost_before" attribute when entries were dropped just before it (see
// WithDiagnosticFunc), and the diagnostic's fields. The logger's handler
// runs where the diagnostic function does, after it. Frames the client drops (malformed, wrong source, no
// matching transaction) are logged at Debug; lost functionality (receive
// failures, foreign-device registration, dropped notifications, evictions) at
// Warn; route changes at Info. No payloads are logged.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) { c.logger = l }
}

// WithRegistryOptions configures device-observation retention bounds.
// Zero fields select package defaults (see RegistryOptions).
func WithRegistryOptions(opts RegistryOptions) Option {
	return func(c *config) { c.registry = opts }
}

// WithTransport runs the client on t instead of opening a UDP socket. The
// client takes ownership: Close closes t, and New closes it when construction
// fails.
func WithTransport(t Transport) Option {
	return func(c *config) { c.transport = t }
}

// WithTransactionOptions sets the APDU timeout (default 3s), the number of
// retransmissions after the first attempt (default 3) and the segment timeout
// (default 2s). A zero timeout keeps the default; retryCount 0 disables
// retransmission. A negative value makes New fail.
//
// Retransmission only applies to services that are safe to repeat (reads);
// see ConfirmedServicePolicy. Without a context deadline a read that gets no
// answer fails with bacnet.ErrTimeout after apduTimeout × (retryCount + 1).
func WithTransactionOptions(apduTimeout time.Duration, retryCount int, segmentTimeout time.Duration) Option {
	return func(c *config) {
		if apduTimeout < 0 || segmentTimeout < 0 || retryCount < 0 {
			c.invalid("transaction options apduTimeout=%v retryCount=%d segmentTimeout=%v must not be negative",
				apduTimeout, retryCount, segmentTimeout)
			return
		}
		if apduTimeout > 0 {
			c.apduTimeout = apduTimeout
		}
		c.retryCount = retryCount
		if segmentTimeout > 0 {
			c.segmentTimeout = segmentTimeout
		}
	}
}

// WithForeignDevice enables foreign-device registration with one BBMD.
func WithForeignDevice(fd ForeignDeviceConfig) Option {
	return func(c *config) { c.fd = &fd }
}

// DeviceManagementConfirm is the exact confirmation string required by
// WithDeviceManagementEnabled.
const DeviceManagementConfirm = "I_UNDERSTAND_DEVICE_MANAGEMENT"

// WithDeviceManagementEnabled opts into DeviceCommunicationControl and
// ReinitializeDevice (OperationDeviceManagement), through the typed helpers
// and InvokeConfirmed. confirm must equal
// DeviceManagementConfirm; any other value makes New fail.
//
// These services can disable communication or reboot a peer. Exact-APDU
// retransmission is disabled and post-send timeout/cancel returns
// *bacnet.OutcomeUnknownError.
func WithDeviceManagementEnabled(confirm string) Option {
	return func(c *config) {
		if confirm != DeviceManagementConfirm {
			c.invalid("WithDeviceManagementEnabled needs client.DeviceManagementConfirm")
			return
		}
		c.deviceManagementEnabled = true
	}
}

// NetworkManagementConfirm is required by WithNetworkManagementEnabled.
const NetworkManagementConfirm = "I_UNDERSTAND_NETWORK_MANAGEMENT"

// WithNetworkManagementEnabled opts into the operations that change a BBMD's
// tables: WriteBroadcastDistributionTable, DeleteForeignDeviceTableEntry and
// WriteNetworkPortBDT. A plain WriteProperty to a Network Port object that
// holds such a table is an ordinary write, and WithForeignDevice registers
// this client without the opt-in. confirm must equal
// NetworkManagementConfirm; any other value makes New fail.
func WithNetworkManagementEnabled(confirm string) Option {
	return func(c *config) {
		if confirm != NetworkManagementConfirm {
			c.invalid("WithNetworkManagementEnabled needs client.NetworkManagementConfirm")
			return
		}
		c.networkManagementEnabled = true
	}
}

// WithEventNotificationHandler registers a handler for inbound
// Confirmed/Unconfirmed EventNotification PDUs. Confirmed notifications are
// SimpleACK'd before the handler runs. Nil disables the handler.
//
// The handler runs on a goroutine of its own, off the receive loop, from a
// bounded queue (see EventNotificationHandler). Prefer WithEventDispatcher
// for work that takes time.
func WithEventNotificationHandler(h EventNotificationHandler) Option {
	return func(c *config) { c.eventHandler = h }
}

// WithEventDispatcher enables a bounded asynchronous EventNotification worker
// pool. Confirmed notifications are still SimpleACK'd before enqueue.
// Handler must be non-nil. When set, the handler queue of
// WithEventNotificationHandler is unused for deliveries (dispatcher owns
// the handler). OpenEventStream remains independent.
func WithEventDispatcher(cfg EventDispatcherConfig) Option {
	return func(c *config) {
		cp := cfg
		c.eventDispatcher = &cp
	}
}
