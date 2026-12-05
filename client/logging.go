// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"log/slog"
	"sort"

	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/guard"
	"github.com/otfabric/go-bacnet/internal/lane"
)

// newDiagSink combines the optional logger and diagnostic callback into the
// sink the client reports to. With neither, diagnostics are discarded.
//
// The function and the logger's handler are the application's code: the
// sink queues each diagnostic on obs without waiting, so the goroutine that
// reports it (the receive loop, a timer) never waits for them, and obs
// delivers them in order. What does not fit is dropped and counted; the
// next diagnostic delivered carries the number dropped just before it
// (Diagnostic.LostBefore, the log entry's lost_before attribute). Each call
// runs on a goroutine of its own (call, the client's goid.Group.CallLive),
// so one that panics or calls runtime.Goexit ends neither the client's
// goroutine nor the process, and Close may be called from it. The
// function's failure goes to the logger, the handler's to nobody.
func newDiagSink(l *slog.Logger, fn func(Diagnostic), call func(func()) guard.Result, obs *lane.Lane) diag.Sink {
	if l == nil && fn == nil {
		return diag.Discard{}
	}
	return diag.Func(func(e diag.Event) {
		obs.Submit(func(lostBefore uint64) { deliverDiag(l, fn, call, e, lostBefore) })
	})
}

func deliverDiag(l *slog.Logger, fn func(Diagnostic), call func(func()) guard.Result, e diag.Event, lostBefore uint64) {
	if fn != nil {
		d := Diagnostic{Kind: string(e.Kind), Message: e.Message, Fields: e.Fields, LostBefore: lostBefore}
		if r := call(func() { fn(d) }); !r.Returned && !r.Abandoned && l != nil {
			failed := diag.Event{Kind: diag.KindCallback, Message: "application code did not return normally",
				Fields: map[string]any{"callback": "diagnostic function", "value": r.String(), "stack": string(r.Stack)}}
			_ = call(func() { logDiag(l, failed, 0) })
		}
	}
	if l != nil {
		_ = call(func() { logDiag(l, e, lostBefore) })
	}
}

// diagLevel is the log level of a diagnostic kind.
func diagLevel(k diag.Kind) slog.Level {
	switch k {
	case diag.KindTransport, diag.KindForeignDevice, diag.KindQueueDrop,
		diag.KindRegistryEviction, diag.KindDuplicateInstance:
		return slog.LevelWarn
	case diag.KindRouter:
		return slog.LevelInfo
	case diag.KindCallback:
		return slog.LevelError
	default:
		return slog.LevelDebug
	}
}

func logDiag(l *slog.Logger, e diag.Event, lostBefore uint64) {
	level := diagLevel(e.Kind)
	ctx := context.Background()
	if !l.Enabled(ctx, level) {
		return
	}
	attrs := make([]slog.Attr, 0, len(e.Fields)+2)
	attrs = append(attrs, slog.String("kind", string(e.Kind)))
	if lostBefore > 0 {
		attrs = append(attrs, slog.Uint64("lost_before", lostBefore))
	}
	keys := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		attrs = append(attrs, slog.Any(k, e.Fields[k]))
	}
	l.LogAttrs(ctx, level, e.Message, attrs...)
}
