package runtime

import (
	"context"
	"sync"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// PluginUseGuard is backed by the local revocation view, never by a remote lookup.
type PluginUseGuard interface {
	CheckPlugin(string) error
	TrackPlugin(string, context.CancelCauseFunc) func()
}

type requestUseKey struct{}

type requestPluginUse struct {
	mu      sync.Mutex
	cancel  context.CancelCauseFunc
	untrack map[string]func()
	closed  bool
}

// WithPluginUseTracking links a logical request to the versions it actually
// invokes. Work started outside that context is tracked only for its own call.
func WithPluginUseTracking(parent context.Context) (requestCtx context.Context, release func()) {
	ctx, cancel := context.WithCancelCause(parent)
	state := &requestPluginUse{cancel: cancel, untrack: make(map[string]func())}
	return context.WithValue(ctx, requestUseKey{}, state), func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.closed = true
		for _, untrack := range state.untrack {
			untrack()
		}
		clear(state.untrack)
		cancel(nil)
	}
}

func trackPlugin(ctx context.Context, guard PluginUseGuard, version string) (trackedCtx context.Context, release func()) {
	if state, ok := ctx.Value(requestUseKey{}).(*requestPluginUse); ok {
		state.mu.Lock()
		defer state.mu.Unlock()
		if !state.closed && state.untrack[version] == nil {
			state.untrack[version] = guard.TrackPlugin(version, state.cancel)
		}
		return ctx, func() {}
	}
	tracked, cancel := context.WithCancelCause(ctx)
	untrack := guard.TrackPlugin(version, cancel)
	return tracked, func() {
		untrack()
		cancel(nil)
	}
}

func (r *Ref) checkUse(ctx context.Context) error {
	if r.mount.spec.Revoked {
		return plugin.NewError(plugin.KindUnavailable, "plugin_revoked", "plugin version is revoked")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if guard := r.snapshot.pluginUse; guard != nil && r.mount.spec.VersionID != "" {
		if err := guard.CheckPlugin(r.mount.spec.VersionID); err != nil {
			return plugin.WrapError(plugin.KindUnavailable, "plugin_use_unavailable", "plugin version cannot start new work", err)
		}
	}
	return nil
}

func (r *Ref) beginUse(ctx context.Context) (context.Context, func(), error) {
	if err := r.checkUse(ctx); err != nil {
		return ctx, func() {}, err
	}
	guard, version := r.snapshot.pluginUse, r.mount.spec.VersionID
	if guard == nil || version == "" {
		return ctx, func() {}, nil
	}
	tracked, release := trackPlugin(ctx, guard, version)
	return tracked, release, tracked.Err()
}

// CheckEmbeddedUse gates inline protocol processing on the tracked request.
func (r *Ref) CheckEmbeddedUse(ctx context.Context) error {
	if r == nil || r.mount == nil || r.released.Load() ||
		r.mount.spec.Category != plugin.CategoryProtocol {
		return plugin.NewError(plugin.KindUnavailable, "protocol_mount_unavailable", "protocol mount is unavailable")
	}
	if _, ok := ctx.Value(requestUseKey{}).(*requestPluginUse); !ok {
		return plugin.NewError(plugin.KindUnavailable, "protocol_tracking_unavailable", "protocol mount has no request tracking")
	}
	_, _, err := r.beginUse(ctx)
	return err
}
