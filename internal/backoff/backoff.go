// Package backoff provides a context-aware wait for retry loops.
package backoff

import (
	"context"
	"time"
)

// Sleep waits for d or until ctx is done, whichever comes first.
func Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Wait waits for d, delegating to fn when non-nil so tests can avoid real
// sleeps. Context cancellation is honored in both paths.
func Wait(ctx context.Context, fn func(time.Duration), d time.Duration) error {
	if fn == nil {
		return Sleep(ctx, d)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fn(d)
	return ctx.Err()
}
