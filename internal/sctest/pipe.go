// SPDX-License-Identifier: MIT

package sctest

import (
	"net"
	"os"
	"sync"
	"time"
)

// pipe returns two connected in-memory connections whose writes are
// buffered (up to 4096 writes per direction), so that one end can write a
// TLS alert while the other is not reading. Blocking on it uses channels
// only, so that testing/synctest sees a durably blocked goroutine.
func pipe() (net.Conn, net.Conn) {
	ab, ba := make(chan []byte, 4096), make(chan []byte, 4096)
	done := make(chan struct{})
	var once sync.Once
	shut := func() { once.Do(func() { close(done) }) }
	return &pipeConn{in: ba, out: ab, done: done, shut: shut, name: "a"},
		&pipeConn{in: ab, out: ba, done: done, shut: shut, name: "b"}
}

type pipeConn struct {
	in, out chan []byte
	done    chan struct{}
	shut    func()
	name    string
	rest    []byte
}

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

func (c *pipeConn) Read(p []byte) (int, error) {
	if len(c.rest) == 0 {
		select {
		case b := <-c.in:
			c.rest = b
		case <-c.done:
			// Data written before the close is still delivered.
			select {
			case b := <-c.in:
				c.rest = b
			default:
				return 0, net.ErrClosed
			}
		}
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

func (c *pipeConn) Write(p []byte) (int, error) {
	select {
	case <-c.done:
		return 0, net.ErrClosed
	default:
	}
	b := append([]byte(nil), p...)
	select {
	case c.out <- b:
		return len(p), nil
	case <-c.done:
		return 0, net.ErrClosed
	}
}

func (c *pipeConn) Close() error                     { c.shut(); return nil }
func (c *pipeConn) LocalAddr() net.Addr              { return pipeAddr(c.name) }
func (c *pipeConn) RemoteAddr() net.Addr             { return pipeAddr(c.name) }
func (c *pipeConn) SetDeadline(time.Time) error      { return os.ErrNoDeadline }
func (c *pipeConn) SetReadDeadline(time.Time) error  { return os.ErrNoDeadline }
func (c *pipeConn) SetWriteDeadline(time.Time) error { return os.ErrNoDeadline }
