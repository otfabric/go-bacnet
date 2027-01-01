// SPDX-License-Identifier: MIT

package scws

import (
	"bufio"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/internal/leak"
)

// returns the connection and the answer. Nothing else is read or written.
func request(t *testing.T, a *acceptor, p pki, raw string) (*bufio.Reader, *http.Response) {
	t.Helper()
	c, err := tls.Dial("tcp", a.Addr(), p.nodeTLS(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, raw); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	r, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Body.Close() })
	return br, r
}

// connection.
func TestListenerOptions(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	a := listen(t, p, Listener{})
	br, r := request(t, a, p, "OPTIONS * HTTP/1.1\r\nHost: hub\r\n\r\n")
	if r.StatusCode != http.StatusBadRequest || !r.Close {
		t.Fatalf("status %d, close %v", r.StatusCode, r.Close)
	}
	_, _ = io.Copy(io.Discard, r.Body)
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("the connection stays open: %v", err)
	}
}
