// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/group"
)

// peer is the local end of one BACnet/SC connection (AB.6): the transport
// connection, a bounded outbound queue written by one goroutine, and the
// time the last message was received.
type peer struct {
	conn Conn
	info ConnInfo
	// cert is the hub's key of the peer's certificate; zero without
	// HubConfig.MaxConnectionsPerCertificate.
	cert certKey

	// ctx ends when the connection ends; cancel ends it.
	ctx    context.Context
	cancel context.CancelFunc

	out chan outbound
	// queued are the octets of the messages in out and of the one being
	// written; maxQueued bounds them (HubConfig.SendQueueBytes), zero: not.
	// maxQueued is set before the peer is shared.
	queued       atomic.Int64
	maxQueued    int64
	writeTimeout time.Duration
	writerDone   chan struct{}
	// gr counts the writer; nil for tests. The Conn's reads and writes run
	// on the goroutines of gr through its Inline.
	gr *group.Group
	// closeConn runs the Conn's Close or Abort when the connection ends:
	// the node's closeConn; on the calling goroutine, one of gr's
	// (group.Group.Final), when nil.
	closeConn func(func())

	// lastRecv is the time (UnixNano) the last message was received.
	lastRecv atomic.Int64

	// disconnecting is set by a local disconnection (AB.6.2.2): a
	// Disconnect-ACK or a NAK to the Disconnect-Request then ends the
	// connection.
	disconnecting atomic.Bool
	// starting is set by the first of the hub's disconnections of this
	// connection, which alone writes localReason.
	starting atomic.Bool
	// localReason is why a local disconnection was started: written
	// before disconnecting is set, read after it is seen set.
	localReason error

	// peerMaxBVLC and peerMaxNPDU are the limits of the peer's
	// Connect-Request or Connect-Accept (claimed), written before the
	// connection is CONNECTED. Max-BVLC-Length is enforced (takes);
	// Max-NPDU-Length is only recorded.
	peerMaxBVLC, peerMaxNPDU uint16

	errOnce sync.Once
	err     error
	ended   chan struct{}
}

// outbound is one message to write; close, when set, ends the connection
// with a closing handshake after the write, for the reason err.
type outbound struct {
	data  []byte
	close bool
	err   error
}

// newPeer starts the writer of conn, counted in gr (nil: uncounted, for
// tests). The connection has a lifetime of its own: the node ends it with
// end or fail (for a local disconnection, after the Disconnect-Request is
// written). Once gr is stopped a writer is started only until gr abandons
// (group.Group.GoFrom); otherwise what is queued is not written, and
// writerDone is closed at once.
func newPeer(conn Conn, info ConnInfo, queue int, writeTimeout time.Duration, gr *group.Group) *peer {
	ctx, cancel := context.WithCancel(context.Background())
	p := &peer{
		conn:         conn,
		info:         info,
		ctx:          ctx,
		cancel:       cancel,
		out:          make(chan outbound, queue),
		writeTimeout: writeTimeout,
		writerDone:   make(chan struct{}),
		ended:        make(chan struct{}),
		gr:           gr,
	}
	p.touch()
	switch {
	case gr == nil:
		go p.writer()
	case !gr.GoFrom(p.writer):
		close(p.writerDone)
	}
	return p
}

func (p *peer) touch() { p.lastRecv.Store(time.Now().UnixNano()) }

func (p *peer) idle() time.Duration {
	return time.Since(time.Unix(0, p.lastRecv.Load()))
}

// writer writes the queued messages, one at a time, until the connection
// ends. A write that fails or outlasts writeTimeout ends the connection.
// When the Close of its node or hub stops waiting (group.Group.WaitFor),
// the writer ends the connection at once and ends.
func (p *peer) writer() {
	defer close(p.writerDone)
	var abandoned <-chan struct{}
	if p.gr != nil {
		abandoned = p.gr.Done()
	}
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-abandoned:
			p.fail(nil)
			return
		case m := <-p.out:
			ctx, cancel := context.WithTimeout(p.ctx, p.writeTimeout)
			var err error
			ok := p.inline(func() { err = p.conn.WriteMessage(ctx, m.data) })
			cancel()
			p.queued.Add(-int64(len(m.data)))
			if !ok || err != nil {
				// Not ok: the Close of the node or hub stopped waiting,
				// nothing was written (err is nil).
				p.fail(err)
				return
			}
			if m.close {
				p.end(m.err)
				return
			}
		}
	}
}

// inline runs fn, a method of the Conn, on the calling goroutine, one of
// gr's (group.Group.Inline). It reports false, and runs nothing, once gr
// abandoned.
func (p *peer) inline(fn func()) bool {
	if p.gr == nil {
		fn()
		return true
	}
	return p.gr.Inline(fn)
}

// read reads the next message on the calling goroutine, one of gr's; ok is
// false, and nothing was read, once gr abandoned.
func (p *peer) read(ctx context.Context) (b []byte, err error, ok bool) {
	ok = p.inline(func() { b, err = p.conn.ReadMessage(ctx) })
	return b, err, ok
}

// takes reports whether a message of n octets is within the
// Max-BVLC-Length the peer declared (AB.2.10.1). A longer one may end the
// connection: that length is a node's or hub's read limit here
// (DialRequest.MaxMessage, ListenRequest.MaxMessage).
func (p *peer) takes(n int) bool { return n <= int(p.peerMaxBVLC) }

// send queues data without waiting. It reports false when the queue is
// full, in messages or octets, or the connection has ended.
func (p *peer) send(data []byte) bool {
	return p.enqueue(outbound{data: data})
}

// sendAndClose queues data and ends the connection gracefully, for the
// reason err, once it is written.
func (p *peer) sendAndClose(data []byte, err error) bool {
	return p.enqueue(outbound{data: data, close: true, err: err})
}

func (p *peer) enqueue(m outbound) bool {
	if p.ctx.Err() != nil {
		return false
	}
	n := int64(len(m.data))
	if !p.reserve(n) {
		return false
	}
	select {
	case p.out <- m:
		return true
	default:
		p.queued.Add(-n)
		return false
	}
}

// reserve counts n octets as queued, unless they are more than maxQueued
// leaves. A message is taken whatever its length when no other waits, so
// that none is refused for ever.
func (p *peer) reserve(n int64) bool {
	for {
		q := p.queued.Load()
		if p.maxQueued > 0 && q > 0 && q+n > p.maxQueued {
			return false
		}
		if p.queued.CompareAndSwap(q, q+n) {
			return true
		}
	}
}

// end closes the connection with a closing handshake (AB.7.5.5) and
// records why it ended. Only the first end or fail counts.
func (p *peer) end(err error) { p.finish(err, true) }

// fail closes the connection at once, for a transport failure or a peer
// that stopped responding.
func (p *peer) fail(err error) { p.finish(err, false) }

func (p *peer) finish(err error, graceful bool) {
	p.errOnce.Do(func() {
		p.err = err
		// Close before the context ends: a read or write that sees its
		// context end closes the connection without the handshake.
		c := func() {
			if graceful {
				_ = p.conn.Close()
			} else {
				p.conn.Abort()
			}
		}
		switch {
		case p.closeConn != nil:
			p.closeConn(c)
		case p.gr != nil:
			p.gr.Final(c)
		default:
			c()
		}
		p.cancel()
		close(p.ended)
	})
}

// reason waits until the connection has ended and returns why.
func (p *peer) reason() error {
	<-p.ended
	return p.err
}

// nakFor returns the BVLC-Result NAK answering m (AB.2.4, AB.3.1.2): to
// the originator when m has one, else to the connection peer. It reports
// false when m must not be answered: a BVLC-Result (AB.3.1.1), a broadcast,
// or an originator that is not a valid VMAC.
func nakFor(m bvlcsc.Message, class, code uint16, marker byte, details string) ([]byte, *NAKError, bool) {
	if m.Function == bvlcsc.FunctionResult || (m.HasDest && m.Dest == bvlcsc.BroadcastVMAC) {
		return nil, nil, false
	}
	if m.HasOrigin && !VMAC(m.Origin).Valid() {
		return nil, nil, false
	}
	r := bvlcsc.Result{ResultFor: m.Function, Code: bvlcsc.ResultNAK, ErrorHeaderMarker: marker,
		ErrorClass: class, ErrorCode: code, ErrorDetails: details}
	payload, _ := r.Append(nil) // a NAK may name any function
	resp := bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: m.MessageID, Payload: payload}
	if m.HasOrigin {
		resp.Dest, resp.HasDest = m.Origin, true
	}
	b, _ := bvlcsc.Append(nil, resp) // a BVLC-Result with a payload
	return b, &NAKError{For: uint8(m.Function), Class: class, Code: code, Marker: marker, Details: details}, true
}

// nakOf returns the NAK parameters for a decoding error of the codec.
func nakOf(err error) (class, code uint16, ok bool) {
	var e *bvlcsc.Error
	if !errors.As(err, &e) {
		return 0, 0, false
	}
	return e.Class, e.Code, true
}
