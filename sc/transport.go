// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
)

// WebSocket subprotocols of BACnet/SC (AB.7.1).
const (
	// SubprotocolHub is the subprotocol of a hub connection.
	SubprotocolHub = "hub.bsc.bacnet.org"
	// SubprotocolDirect is the subprotocol of a direct connection.
	SubprotocolDirect = "dc.bsc.bacnet.org"
)

// Conn is one secure WebSocket connection carrying BVLC-SC messages, each
// in one binary message (AB.7.3). The module github.com/otfabric/go-bacnet/scws
// implements it over github.com/coder/websocket; any other implementation
// must keep this contract.
//
// ReadMessage is called by one goroutine at a time, and so is WriteMessage.
// Close and Abort may be called concurrently with both and more than once.
type Conn interface {
	// ReadMessage returns the next binary message, which the caller owns.
	// A text message, or one longer than the limit the connection was
	// opened with, is an error that ends the connection. When ctx ends
	// during the call, the connection is closed.
	ReadMessage(ctx context.Context) ([]byte, error)
	// WriteMessage writes p as one binary message. When ctx ends during
	// the call, the connection is closed.
	WriteMessage(ctx context.Context, p []byte) error
	// Close runs the WebSocket closing handshake (status 1000), bounded in
	// time, and closes the connection.
	Close() error
	// Abort closes the connection at once, without a closing handshake.
	Abort()
	// Subprotocol returns the negotiated WebSocket subprotocol.
	Subprotocol() string
	// ConnectionState returns the state of the TLS connection underneath.
	// The node and the hub verify it again (AB.7.4) and close a connection
	// whose state does not pass, whatever configuration the transport
	// used.
	ConnectionState() tls.ConnectionState
	// RemoteAddr returns the peer's network address, as text. It is not
	// authenticated.
	RemoteAddr() string
}

// DialRequest is what a node asks a Dialer to open.
type DialRequest struct {
	// URI is a "wss" WebSocket URI (AB.7.2).
	URI string
	// Subprotocol is the only subprotocol to offer (AB.7.1).
	Subprotocol string
	// TLS is the result of TLSConfig. The dialer uses it as it is; it may
	// clone it to set ServerName, which it does not check.
	TLS *tls.Config
	// MaxMessage is the longest message the connection accepts, in
	// octets: the node's Max-BVLC-Length.
	MaxMessage int
}

// Dialer opens secure WebSocket connections (AB.7.5.1).
type Dialer interface {
	// Dial opens the connection r describes. It does not outlast ctx.
	Dial(ctx context.Context, r DialRequest) (Conn, error)
}
