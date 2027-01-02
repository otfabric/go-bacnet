// SPDX-License-Identifier: MIT

package scws

import (
	"net/http"
	"strings"
	"testing"

	"github.com/otfabric/go-bacnet/internal/leak"
	"github.com/otfabric/go-bacnet/sc"
)

// upgradeOf is an upgrade request of n octets in all, filled with header
// fields of at most 4000 octets such as a proxy adds.
func upgradeOf(t *testing.T, n int) string {
	t.Helper()
	head := "GET / HTTP/1.1\r\nHost: hub\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Protocol: " + sc.SubprotocolHub + "\r\n"
	const field = "X-Fill: \r\n"
	var b strings.Builder
	b.WriteString(head)
	for left := n - len(head) - len("\r\n"); left > 0; {
		k := min(left, 4000)
		if r := left - k; r > 0 && r < len(field) {
			k -= len(field)
		}
		b.WriteString("X-Fill: " + strings.Repeat("x", k-len(field)) + "\r\n")
		left -= k
	}
	b.WriteString("\r\n")
	if b.Len() != n {
		t.Fatalf("built %d octets, want %d", b.Len(), n)
	}
	return b.String()
}

// An upgrade request up to the limit is accepted, one over it and the 4096
// octets net/http adds is refused with status 431, and the connection ends.
func TestListenerHeaderLimit(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	for _, tc := range []struct {
		name         string
		limit, bytes int
		status       int
	}{
		{"default, usual", 0, 400, http.StatusSwitchingProtocols},
		{"default, a proxy's fields of 8 KiB", 0, 8 << 10, http.StatusSwitchingProtocols},
		{"default, at the limit", 0, DefaultMaxHeaderBytes, http.StatusSwitchingProtocols},
		{"default, over", 0, DefaultMaxHeaderBytes + 4096 + 1, http.StatusRequestHeaderFieldsTooLarge},
		{"default, far over", 0, 256 << 10, http.StatusRequestHeaderFieldsTooLarge},
		{"raised", 64 << 10, 64 << 10, http.StatusSwitchingProtocols},
		{"raised, over", 64 << 10, 64<<10 + 4096 + 1, http.StatusRequestHeaderFieldsTooLarge},
		{"lowered", 1 << 10, 1 << 10, http.StatusSwitchingProtocols},
		{"lowered, over", 1 << 10, 1<<10 + 4096 + 1, http.StatusRequestHeaderFieldsTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := listen(t, p, Listener{MaxHeaderBytes: tc.limit})
			_, r := request(t, a, p, upgradeOf(t, tc.bytes))
			if r.StatusCode != tc.status {
				t.Fatalf("%d octets: status %d, want %d", tc.bytes, r.StatusCode, tc.status)
			}
			if tc.status != http.StatusSwitchingProtocols && !r.Close {
				t.Fatal("the connection stays open")
			}
		})
	}
}
