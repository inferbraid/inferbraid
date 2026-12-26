package attempt

import (
	"context"
	"errors"
	"time"
)

// ErrAuthorizationExpired distinguishes host cancellation from client loss.
var ErrAuthorizationExpired = errors.New("attempt: authorization no longer confirmed")

type windowKey struct{}
type sendWindow struct {
	reserve time.Duration
	valid   func() bool
}

// WithSendWindow binds a split request to the local proof it started under.
// Reserve includes clock uncertainty and the assumed cancellation latency.
func WithSendWindow(ctx context.Context, reserve time.Duration, valid func() bool) context.Context {
	return context.WithValue(ctx, windowKey{}, sendWindow{reserve, valid})
}

// CanSend samples the current proof and all confirmed leases synchronously.
// Timer delivery alone cannot fence a send at the cancellation boundary.
func CanSend(ctx context.Context) bool {
	w, ok := ctx.Value(windowKey{}).(sendWindow)
	return ctx.Err() == nil && (!ok || (w.reserve > 0 && w.valid != nil && w.valid()))
}

// Guarded reports whether split send limits apply to this request.
func Guarded(ctx context.Context) bool {
	_, ok := ctx.Value(windowKey{}).(sendWindow)
	return ok
}
