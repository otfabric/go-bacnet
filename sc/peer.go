// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/x509"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/goid"
	"github.com/otfabric/go-bacnet/internal/guard"
)

// peer is the local end of one BACnet/SC connection (AB.6): the transport
// connection, a bounded outbound queue written by one goroutine, and the
// time the last message was received.
type peer struct {
	conn Conn
	info ConnInfo

	// ctx ends when the connection ends; cancel ends it.
	ctx    context.Context
	cancel context.CancelFunc

	out          chan outbound
	writeTimeout time.Duration
	writerDone   chan struct{}
	// gr counts the writer; nil for tests.
	gr *goid.Group

	// lastRecv is the time (UnixNano) the last message was received.
	lastRecv atomic.Int64

	// disconnecting is set by a local disconnection (AB.6.2.2): a
	// Disconnect-ACK or a NAK to the Disconnect-Request then ends the
	// connection.
	disconnecting atomic.Bool
	// localReason is why a local disconnection was started: written
	// before disconnecting is set, read after it is seen set.
	localReason error

	// peerMaxBVLC and peerMaxNPDU are the limits of the peer's
	// Connect-Request or Connect-Accept (claimed).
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
// written). Once gr is stopped a writer is started only for a goroutine of
// gr that still holds its count (goid.Group.GoFrom); otherwise what is
// queued is not written, and writerDone is closed at once.
func newPeer(conn Conn, info ConnInfo, queue int, writeTimeout time.Duration, gr *goid.Group) *peer {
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
// When the Close of its node or hub stops waiting (goid.Group.WaitFor), the
// writer ends the connection at once and ends.
func (p *peer) writer() {
	defer close(p.writerDone)
	var sh *goid.Share
	var abandoned <-chan struct{}
	if p.gr != nil {
		sh, abandoned = p.gr.Current(), p.gr.Done()
	}
	for {
		sh.Park()
		select {
		case <-p.ctx.Done():
			sh.Unpark()
			return
		case <-abandoned:
			sh.Unpark()
			p.fail(nil)
			return
		case m := <-p.out:
			sh.Unpark()
			ctx, cancel := context.WithTimeout(p.ctx, p.writeTimeout)
			err := p.conn.WriteMessage(ctx, m.data)
			cancel()
			if err != nil {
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

// send queues data without waiting. It reports false when the queue is
// full or the connection has ended.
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
	select {
	case p.out <- m:
		return true
	default:
		return false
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
		if graceful {
			_ = p.conn.Close()
		} else {
			p.conn.Abort()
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

// verifyConn checks a new transport connection before any BVLC message:
// the WebSocket subprotocol (AB.7.1) and the TLS state (AB.7.4).
// call runs VerifyOptions.Revoked, the application's code (the Group's
// Call of the node or hub).
func verifyConn(c Conn, subprotocol string, roots *x509.CertPool, now func() time.Time, opts VerifyOptions, call func(func()) guard.Result) (*x509.Certificate, error) {
	if c.Subprotocol() != subprotocol {
		return nil, ErrSubprotocol
	}
	cs := c.ConnectionState()
	if err := verifyState(cs, roots, now, opts, call); err != nil {
		return nil, err
	}
	return cs.PeerCertificates[0], nil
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
