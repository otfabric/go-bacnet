// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"log/slog"
	"sort"

	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/guard"
)

// newDiagSink combines the optional logger and diagnostic callback into the
// sink the client reports to. With neither, diagnostics are discarded.
func newDiagSink(l *slog.Logger, fn func(Diagnostic), call func(func()) guard.Result) diag.Sink {
	if l == nil && fn == nil {
		return diag.Discard{}
	}
	// The function and the logger's handler are the application's code:
	// each runs on a goroutine of its own (call, the client's
	// goid.Group.CallLive), so one that panics or calls runtime.Goexit ends
	// neither the client's goroutine nor the process, and Close may be
	// called from it. The function's failure goes to the logger, the
	// handler's to nobody.
	return diag.Func(func(e diag.Event) {
		if fn != nil {
			if r := call(func() { fn(Diagnostic{Kind: string(e.Kind), Message: e.Message, Fields: e.Fields}) }); !r.Returned && !r.Abandoned && l != nil {
				failed := diag.Event{Kind: diag.KindCallback, Message: "application code did not return normally",
					Fields: map[string]any{"callback": "diagnostic function", "value": r.String(), "stack": string(r.Stack)}}
				_ = call(func() { logDiag(l, failed) })
			}
		}
		if l != nil {
			_ = call(func() { logDiag(l, e) })
		}
	})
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

func logDiag(l *slog.Logger, e diag.Event) {
	level := diagLevel(e.Kind)
	ctx := context.Background()
	if !l.Enabled(ctx, level) {
		return
	}
	attrs := make([]slog.Attr, 0, len(e.Fields)+1)
	attrs = append(attrs, slog.String("kind", string(e.Kind)))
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
