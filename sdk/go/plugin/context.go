package plugin

import (
	"context"
	"time"
)

// CallMode distinguishes live execution from shadow/explain evaluation.
type CallMode string

const (
	CallModeLive    CallMode = "live"
	CallModeShadow  CallMode = "shadow"
	CallModeExplain CallMode = "explain"
)

// CallContext identifies a single stage invocation.
type CallContext struct {
	MountID            string
	PlanRevision       string
	PluginVersionID    string
	CarrierVersionID   string
	ConfigVersionID    string
	EnvironmentVersion string
	RequestID          string
	AttemptID          string
	CallID             string
	Mode               CallMode
	Deadline           time.Time
}

// WithCall stores CallContext on a context.Context.
func WithCall(ctx context.Context, call CallContext) context.Context {
	return context.WithValue(ctx, callContextKey{}, call)
}

// CallFrom extracts CallContext if present.
func CallFrom(ctx context.Context) (CallContext, bool) {
	v, ok := ctx.Value(callContextKey{}).(CallContext)
	return v, ok
}

type callContextKey struct{}
