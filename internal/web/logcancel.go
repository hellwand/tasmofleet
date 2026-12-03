package web

import (
	"context"
	"errors"
	"log/slog"
)

// clientGone reports that err only says the person left: the error is context.Canceled and the request's own
// context is the cancelled one. Work that stopped because nobody waits for the answer is not a failure of the
// handler (#825). A cancellation from anywhere else, and a context.DeadlineExceeded, are not this: they are
// defects worth a line at their level (#1498).
func clientGone(ctx context.Context, err error) bool {
	return err != nil && errors.Is(err, context.Canceled) && ctx != nil && errors.Is(ctx.Err(), context.Canceled)
}

// cancelQuiet is the handler logger's slog.Handler: a WARN record whose "err" attribute is an error that
// clientGone accepts for the record's context is written at debug level instead (#1498). Page handlers keep
// working after a failed read and log it themselves, so without this one place every such site would need the
// rule, and each new site would forget it. It keeps no state: the decision comes from the record and its context.
type cancelQuiet struct{ inner slog.Handler }

func (c cancelQuiet) Enabled(ctx context.Context, l slog.Level) bool { return c.inner.Enabled(ctx, l) }

func (c cancelQuiet) Handle(ctx context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn && clientGone(ctx, recordErr(r)) {
		// Handlers do not check the level again: a record lowered here would print at the inner level otherwise.
		if !c.inner.Enabled(ctx, slog.LevelDebug) {
			return nil
		}
		r.Level = slog.LevelDebug
	}
	return c.inner.Handle(ctx, r)
}

func (c cancelQuiet) WithAttrs(a []slog.Attr) slog.Handler { return cancelQuiet{c.inner.WithAttrs(a)} }
func (c cancelQuiet) WithGroup(n string) slog.Handler      { return cancelQuiet{c.inner.WithGroup(n)} }

// recordErr is the error value of the record's own "err" attribute, or nil.
func recordErr(r slog.Record) error {
	var err error
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "err" {
			return true
		}
		if e, ok := a.Value.Any().(error); ok {
			err = e
			return false
		}
		return true
	})
	return err
}
