// SPDX-License-Identifier: MIT

package sc

// Abandonment is what a Close of a Node or Hub stopped waiting for
// (NodeConfig.CloseTimeout, HubConfig.CloseTimeout).
type Abandonment struct {
	// Running counts the executions of the application's code (the
	// Observer, Admit, the Dialer, VerifyOptions.Revoked, a Conn or
	// Acceptor method) that Close stopped waiting for and that have not
	// returned yet. Each ends when that code returns; nothing of the node
	// or hub depends on it any more.
	Running int
	// Total counts every such execution, returned or not.
	Total uint64
	// Discarded counts the calls of the application's code (observations
	// included) that were not made because Close had stopped waiting.
	Discarded uint64
}

// Abandoned reports what Close stopped waiting for. It is safe to call
// at any time; before such a Close, every count is zero.
func (n *Node) Abandoned() Abandonment { return abandonment(n.gr.Abandonment()) }

// Abandoned reports what Close stopped waiting for. It is safe to call
// at any time; before such a Close, every count is zero.
func (h *Hub) Abandoned() Abandonment { return abandonment(h.gr.Abandonment()) }

func abandonment(running int, total, discarded uint64) Abandonment {
	// running is -1 for a moment when a call returns just as Close stops
	// waiting for it.
	return Abandonment{Running: max(running, 0), Total: total, Discarded: discarded}
}
