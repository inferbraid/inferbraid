package runtime_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type authFactory struct {
	manifest plugin.Manifest
	create   func() plugin.Instance
	closed   *atomic.Int64
}

func (f authFactory) Manifest() plugin.Manifest { return f.manifest }

func (f authFactory) Create(context.Context, []byte) (plugin.Instance, error) {
	if f.create != nil {
		return f.create(), nil
	}
	return &authInstance{closed: f.closed}, nil
}

type authInstance struct {
	closed *atomic.Int64
	block  <-chan struct{}
	err    error
}

func (i *authInstance) Authenticate(context.Context, plugin.AuthInput) (plugin.AuthResult, error) {
	if i.block != nil {
		<-i.block
	}
	if i.err != nil {
		return plugin.AuthResult{}, i.err
	}
	return plugin.AuthResult{Subject: meta.Subject{ID: "subject"}}, nil
}

func (i *authInstance) Close(context.Context) error {
	if i.closed != nil {
		i.closed.Add(1)
	}
	return nil
}

func TestPrepareRejectsManifestPermissionWithoutHostGrant(t *testing.T) {
	t.Parallel()

	var created atomic.Int64
	reg := registry.New()
	reg.MustRegister(authFactory{
		manifest: plugin.Manifest{
			Name: "auth", Version: "v1", Runtime: plugin.RuntimeBuiltin, Category: plugin.CategoryAuth,
			Stages: []string{plugin.StageAuthenticate}, Permissions: []string{"fixture.identity.read"},
		},
		create: func() plugin.Instance {
			created.Add(1)
			return &authInstance{}
		},
	})
	host := pluginruntime.NewHost(reg)
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	prepared, err := host.Prepare(t.Context(), pluginruntime.Plan{
		Revision: "r1",
		Mounts:   []pluginruntime.MountSpec{{ID: "entry-auth", PluginKey: "auth@v1", Stage: plugin.StageAuthenticate}},
		PermissionsByMount: map[string][]string{
			"another-mount": {"fixture.identity.read"},
		},
	})
	if err == nil {
		prepared.Discard()
		t.Fatal("a manifest declaration was treated as a host permission grant")
	}
	if !strings.Contains(err.Error(), "fixture.identity.read") || created.Load() != 0 {
		t.Fatalf("warmup result = %v, created = %d; want permission rejection before Create", err, created.Load())
	}
}

func TestProjectionReturnsIsolatedHostGrant(t *testing.T) {
	t.Parallel()

	const permission = "fixture.identity.read"
	reg := registry.New()
	reg.MustRegister(authFactory{manifest: plugin.Manifest{
		Name: "auth", Version: "v1", Runtime: plugin.RuntimeBuiltin, Category: plugin.CategoryAuth,
		Stages: []string{plugin.StageAuthenticate}, Permissions: []string{permission},
	}})
	host := pluginruntime.NewHost(reg)
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	prepared, err := host.Prepare(t.Context(), pluginruntime.Plan{
		Revision: "r1",
		Mounts:   []pluginruntime.MountSpec{{ID: "entry-auth", PluginKey: "auth@v1", Stage: plugin.StageAuthenticate}},
		PermissionsByMount: map[string][]string{
			"entry-auth": {permission},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Discard()
	if err := host.Activate(prepared); err != nil {
		t.Fatal(err)
	}
	ref, err := host.Pin("entry-auth")
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	projection, ok := ref.Projection()
	if !ok || projection.MountID != "entry-auth" || len(projection.Permissions) != 1 || projection.Permissions[0] != permission {
		t.Fatalf("unexpected stage projection: %+v", projection)
	}
	projection.Permissions[0] = "changed"
	next, ok := ref.Projection()
	if !ok || next.Permissions[0] != permission {
		t.Fatalf("caller changed the pinned projection: %+v", next)
	}
}

func TestPrepareRejectsInvalidConfigAndRollsBack(t *testing.T) {
	t.Parallel()

	var closed atomic.Int64
	r := registry.New()
	r.MustRegister(authFactory{
		manifest: plugin.Manifest{
			Name:         "auth-a",
			Version:      "v1",
			Category:     plugin.CategoryAuth,
			Runtime:      plugin.RuntimeBuiltin,
			Stages:       []string{plugin.StageAuthenticate},
			ConfigSchema: `{"type":"object","properties":{"key":{"type":"string"}},"required":["key"],"additionalProperties":false}`,
		},
		closed: &closed,
	})
	r.MustRegister(authFactory{
		manifest: plugin.Manifest{
			Name:         "auth-b",
			Version:      "v1",
			Category:     plugin.CategoryAuth,
			Runtime:      plugin.RuntimeBuiltin,
			Stages:       []string{plugin.StageAuthenticate},
			ConfigSchema: `{"type":"object","properties":{"key":{"type":"string"}},"required":["key"],"additionalProperties":false}`,
		},
		closed: &closed,
	})

	host := pluginruntime.NewHost(r)
	_, err := host.Prepare(context.Background(), pluginruntime.Plan{
		Revision: "r1",
		Mounts: []pluginruntime.MountSpec{
			{ID: "first", PluginKey: "auth-a@v1", Stage: plugin.StageAuthenticate, Config: []byte(`{"key":"ok"}`)},
			{ID: "second", PluginKey: "auth-b@v1", Stage: plugin.StageAuthenticate, Config: []byte(`{"unknown":true}`)},
		},
	})
	if err == nil {
		t.Fatal("expected invalid config to fail warmup")
	}
	if closed.Load() != 1 {
		t.Fatalf("created instance close count = %d, want 1", closed.Load())
	}
}

func TestActiveSnapshotKeepsOldVersionUntilLastReference(t *testing.T) {
	t.Parallel()

	var oldClosed, newClosed atomic.Int64
	r := registry.New()
	for _, tc := range []struct {
		version string
		closed  *atomic.Int64
	}{
		{version: "v1", closed: &oldClosed},
		{version: "v2", closed: &newClosed},
	} {
		r.MustRegister(authFactory{
			manifest: plugin.Manifest{
				Name:     "auth",
				Version:  tc.version,
				Category: plugin.CategoryAuth,
				Runtime:  plugin.RuntimeBuiltin,
				Stages:   []string{plugin.StageAuthenticate},
			},
			closed: tc.closed,
		})
	}

	host := pluginruntime.NewHost(r)
	first, err := host.Prepare(context.Background(), pluginruntime.Plan{
		Revision: "r1",
		Mounts:   []pluginruntime.MountSpec{{ID: "auth", PluginKey: "auth@v1", Stage: plugin.StageAuthenticate}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Activate(first); err != nil {
		t.Fatal(err)
	}
	ref, err := host.Pin("auth")
	if err != nil {
		t.Fatal(err)
	}

	second, err := host.Prepare(context.Background(), pluginruntime.Plan{
		Revision: "r2",
		Mounts:   []pluginruntime.MountSpec{{ID: "auth", PluginKey: "auth@v2", Stage: plugin.StageAuthenticate}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Activate(second); err != nil {
		t.Fatal(err)
	}
	if oldClosed.Load() != 0 {
		t.Fatal("old version closed while a request still held a reference")
	}
	ref.Release()
	if oldClosed.Load() != 1 {
		t.Fatalf("old version close count = %d, want 1", oldClosed.Load())
	}
	if err := host.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if newClosed.Load() != 1 {
		t.Fatalf("new version close count = %d, want 1", newClosed.Load())
	}
}

func TestTimeoutDropsLateResultAndBoundsInflightCalls(t *testing.T) {
	t.Parallel()

	block := make(chan struct{})
	r := registry.New()
	r.MustRegister(authFactory{
		manifest: plugin.Manifest{
			Name:     "slow",
			Version:  "v1",
			Category: plugin.CategoryAuth,
			Runtime:  plugin.RuntimeBuiltin,
			Stages:   []string{plugin.StageAuthenticate},
		},
		create: func() plugin.Instance { return &authInstance{block: block} },
	})
	host := pluginruntime.NewHost(r)
	prepared, err := host.Prepare(context.Background(), pluginruntime.Plan{
		Revision: "r1",
		Mounts: []pluginruntime.MountSpec{{
			ID:        "auth",
			PluginKey: "slow@v1",
			Stage:     plugin.StageAuthenticate,
			Required:  true,
			Limits: pluginruntime.Limits{
				MaxConcurrency: 1,
				QueueSize:      0,
				Deadline:       10 * time.Millisecond,
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Activate(prepared); err != nil {
		t.Fatal(err)
	}
	ref, err := host.Pin("auth")
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()

	facts := attribution.New(4)
	trace := &attribution.Trace{Buffer: facts}
	ctx := trace.Context(t.Context(), 0, "", "", "")
	_, err = ref.Authenticate(ctx, plugin.CallContext{}, plugin.AuthInput{})
	var timeoutErr *plugin.Error
	if !errors.As(err, &timeoutErr) || timeoutErr.Kind != plugin.KindTimeout {
		t.Fatalf("first call error = %#v, want timeout", err)
	}
	_, err = ref.Authenticate(ctx, plugin.CallContext{}, plugin.AuthInput{})
	var unavailableErr *plugin.Error
	if !errors.As(err, &unavailableErr) || unavailableErr.Kind != plugin.KindUnavailable {
		t.Fatalf("second call error = %#v, want bounded overload", err)
	}
	if len(facts.Records()) != 1 {
		close(block)
		t.Fatal("overload or timeout manufactured execution evidence")
	}
	called := <-facts.Records()
	close(block)
	if called.Phase != "called" || called.Implementation != "slow" || called.Version != "v1" {
		t.Fatalf("called: %+v", called)
	}
	select {
	case result := <-facts.Records():
		if result.Phase != "returned" {
			t.Fatalf("late return: %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("missing actual return")
	}

}

func TestFailureIsClosedUnlessSkipFallbackWasDeclared(t *testing.T) {
	t.Parallel()

	r := registry.New()
	r.MustRegister(authFactory{
		manifest: plugin.Manifest{
			Name:     "failing",
			Version:  "v1",
			Category: plugin.CategoryAuth,
			Runtime:  plugin.RuntimeBuiltin,
			Stages:   []string{plugin.StageAuthenticate},
		},
		create: func() plugin.Instance {
			return &authInstance{err: plugin.NewError(plugin.KindUnavailable, "down", "dependency unavailable")}
		},
	})
	host := pluginruntime.NewHost(r)
	prepared, err := host.Prepare(context.Background(), pluginruntime.Plan{
		Revision: "r1",
		Mounts: []pluginruntime.MountSpec{
			{ID: "required", PluginKey: "failing@v1", Stage: plugin.StageAuthenticate, Required: true},
			{ID: "optional", PluginKey: "failing@v1", Stage: plugin.StageAuthenticate, Fallback: pluginruntime.FallbackSkip},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Activate(prepared); err != nil {
		t.Fatal(err)
	}

	required, err := host.Pin("required")
	if err != nil {
		t.Fatal(err)
	}
	defer required.Release()
	if _, err := required.Authenticate(context.Background(), plugin.CallContext{}, plugin.AuthInput{}); err == nil {
		t.Fatal("required stage failure must be returned")
	}

	optional, err := host.Pin("optional")
	if err != nil {
		t.Fatal(err)
	}
	defer optional.Release()
	if _, err := optional.Authenticate(context.Background(), plugin.CallContext{}, plugin.AuthInput{}); err != nil {
		t.Fatalf("declared skip fallback returned error: %v", err)
	}
	if optional.DegradedCount() != 1 {
		t.Fatalf("degraded count = %d, want 1", optional.DegradedCount())
	}
}
