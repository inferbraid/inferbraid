package wasmcarrier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync/atomic"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/sys"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Config warms one WASM PluginVersion mount.
type Config struct {
	Manifest         Manifest          `json:"manifest"`
	Artifact         Artifact          `json:"artifact"`
	HostCapabilities map[string]string `json:"hostCapabilities,omitempty"`
	PoolSize         int               `json:"poolSize,omitempty"`
	MaxMemoryBytes   uint32            `json:"maxMemoryBytes,omitempty"`
	// ModuleBytes bypasses Artifact load for embedded fixtures.
	ModuleBytes []byte `json:"-"`
}

// Manifest is the WASM plugin version declaration embedded in carrier config.
type Manifest struct {
	Name                 string   `json:"name"`
	Version              string   `json:"version"`
	ImplementationID     string   `json:"implementationId,omitempty"`
	Category             string   `json:"category"`
	Stages               []string `json:"stages"`
	RequiredCapabilities []string `json:"requiredCapabilities,omitempty"`
	OptionalCapabilities []string `json:"optionalCapabilities,omitempty"`
	ContractVersion      string   `json:"contractVersion,omitempty"`
	CarrierVersion       string   `json:"carrierVersion,omitempty"`
	ConfigSchema         string   `json:"configSchema,omitempty"`
	Permissions          []string `json:"permissions,omitempty"`
	SupportsShadow       bool     `json:"supportsShadow,omitempty"`
	SupportsExplain      bool     `json:"supportsExplain,omitempty"`
}

// Factory constructs sandboxed WASM plugin instances.
type Factory struct {
	cfg Config
}

func NewFactory(cfg Config) (*Factory, error) {
	if cfg.Manifest.Name == "" || cfg.Manifest.Version == "" {
		return nil, fmt.Errorf("wasmcarrier: manifest name/version required")
	}
	category := plugin.Category(cfg.Manifest.Category)
	for _, stage := range cfg.Manifest.Stages {
		if !plugin.CarrierSupportsStage(plugin.RuntimeWASM, category, stage) {
			return nil, fmt.Errorf("wasmcarrier: stage %q unsupported for wasm/%s", stage, category)
		}
	}
	if cfg.MaxMemoryBytes == 0 {
		cfg.MaxMemoryBytes = 4 << 20
	}
	return &Factory{cfg: cfg}, nil
}

func (f *Factory) Manifest() plugin.Manifest {
	m := f.cfg.Manifest
	carrier := m.CarrierVersion
	if carrier == "" {
		carrier = abiVersion
	}
	return plugin.Manifest{
		Name:                 m.Name,
		Version:              m.Version,
		ImplementationID:     m.ImplementationID,
		Category:             plugin.Category(m.Category),
		Runtime:              plugin.RuntimeWASM,
		Stages:               append([]string(nil), m.Stages...),
		RequiredCapabilities: append([]string(nil), m.RequiredCapabilities...),
		OptionalCapabilities: append([]string(nil), m.OptionalCapabilities...),
		ContractVersion:      m.ContractVersion,
		CarrierVersion:       carrier,
		ConfigSchema:         m.ConfigSchema,
		Permissions:          append([]string(nil), m.Permissions...),
		SupportsShadow:       m.SupportsShadow,
		SupportsExplain:      m.SupportsExplain,
	}
}

func (f *Factory) Create(ctx context.Context, cfg []byte) (plugin.Instance, error) {
	manifest := f.Manifest()
	if _, err := manifest.CheckCapabilities(f.cfg.HostCapabilities); err != nil {
		return nil, fmt.Errorf("wasmcarrier: warmup capability check: %w", err)
	}

	moduleBytes := f.cfg.ModuleBytes
	if len(moduleBytes) == 0 {
		var err error
		moduleBytes, err = f.cfg.Artifact.load()
		if err != nil {
			return nil, err
		}
	} else if f.cfg.Artifact.Digest != "" {
		if DigestOf(moduleBytes) != f.cfg.Artifact.Digest {
			return nil, fmt.Errorf("wasmcarrier: embedded module digest mismatch")
		}
	}

	rt := wazero.NewRuntime(ctx)
	// No WASI, no filesystem, no network imports — guest sees only its linear memory.
	compiled, err := rt.CompileModule(ctx, moduleBytes)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("wasmcarrier: compile: %w", err)
	}

	pool := newPool(rt, compiled, f.cfg.PoolSize, f.cfg.MaxMemoryBytes)
	guest, err := pool.acquire(ctx)
	if err != nil {
		_ = pool.close(ctx)
		_ = compiled.Close(ctx)
		_ = rt.Close(ctx)
		return nil, err
	}
	descRaw, err := guest.callDescribe(ctx)
	if err != nil {
		pool.release(guest, true)
		_ = pool.close(ctx)
		_ = compiled.Close(ctx)
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("wasmcarrier: describe: %w", err)
	}
	var desc struct {
		ABI    string   `json:"abi"`
		Stages []string `json:"stages"`
	}
	if err := json.Unmarshal(descRaw, &desc); err != nil {
		pool.release(guest, true)
		_ = pool.close(ctx)
		_ = compiled.Close(ctx)
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("wasmcarrier: describe decode: %w", err)
	}
	if desc.ABI != "" && desc.ABI != abiVersion {
		pool.release(guest, true)
		_ = pool.close(ctx)
		_ = compiled.Close(ctx)
		_ = rt.Close(ctx)
		return nil, plugin.NewError(plugin.KindUnavailable, "abi_incompatible",
			fmt.Sprintf("guest abi %q rejected by host %s", desc.ABI, abiVersion))
	}
	if _, err := guest.callInit(ctx, cfg); err != nil {
		pool.release(guest, true)
		_ = pool.close(ctx)
		_ = compiled.Close(ctx)
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("wasmcarrier: init: %w", err)
	}
	pool.release(guest, false)

	return &instance{
		manifest: manifest,
		runtime:  rt,
		compiled: compiled,
		pool:     pool,
	}, nil
}

type instance struct {
	manifest plugin.Manifest
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	pool     *Pool
	closed   atomic.Bool
	lateDrop atomic.Uint64
}

func (i *instance) Close(ctx context.Context) error {
	if !i.closed.CompareAndSwap(false, true) {
		return nil
	}
	err := i.pool.close(ctx)
	if i.compiled != nil {
		_ = i.compiled.Close(ctx)
	}
	if i.runtime != nil {
		_ = i.runtime.Close(ctx)
	}
	return err
}

func (i *instance) LateDropped() uint64 { return i.lateDrop.Load() }

func (i *instance) withGuest(ctx context.Context, call plugin.CallContext, _ string, fn func(*guestInstance) (any, error)) (any, error) {
	if i.closed.Load() {
		return nil, plugin.NewError(plugin.KindUnavailable, "carrier_closed", "wasm instance closed")
	}
	if call.Mode == plugin.CallModeShadow && !i.manifest.SupportsShadow {
		return nil, plugin.NewError(plugin.KindUnavailable, "shadow_unsupported", "wasm plugin does not declare shadow")
	}
	if call.Mode == plugin.CallModeExplain && !i.manifest.SupportsExplain {
		return nil, plugin.NewError(plugin.KindUnavailable, "explain_unsupported", "wasm plugin does not declare explain")
	}
	guest, err := i.pool.acquire(ctx)
	if err != nil {
		return nil, plugin.WrapError(plugin.KindUnavailable, "pool_exhausted", err.Error(), err)
	}
	damaged := false
	defer func() { i.pool.release(guest, damaged) }()

	done := make(chan struct {
		v any
		e error
	}, 1)
	go func() {
		v, e := fn(guest)
		done <- struct {
			v any
			e error
		}{v, e}
	}()
	select {
	case res := <-done:
		if res.e != nil {
			var exitErr *sys.ExitError
			if errors.As(res.e, &exitErr) || isTrap(res.e) {
				damaged = true
			}
		}
		return res.v, res.e
	case <-ctx.Done():
		damaged = true
		i.lateDrop.Add(1)
		return nil, plugin.WrapError(plugin.KindTimeout, "plugin_timeout", "wasm stage deadline exceeded", ctx.Err())
	}
}

func isTrap(err error) bool {
	return err != nil && (contains(err.Error(), "wasm") || contains(err.Error(), "trap") || contains(err.Error(), "unaligned"))
}

func contains(s, sub string) bool {
	if sub == "" || s == sub {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func (i *instance) Score(ctx context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	call, _ := plugin.CallFrom(ctx)
	value, err := i.withGuest(ctx, call, plugin.StageScore, func(g *guestInstance) (any, error) {
		payload, err := encodeStage(map[string]any{
			"poolId":     in.PoolID,
			"candidates": in.Candidates,
			"meta":       in.Meta,
		})
		if err != nil {
			return nil, err
		}
		raw, err := g.callInvoke(ctx, StageIDScore, payload)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Scores []struct {
				CandidateID string  `json:"candidateId"`
				Score       float64 `json:"score"`
			} `json:"scores"`
		}
		if err := decodeStage(raw, &resp); err != nil {
			// Fixture modules may return JSON describe-style without framing on empty.
			if err2 := json.Unmarshal(raw, &resp); err2 != nil {
				return nil, err
			}
		}
		out := plugin.ScoreResult{}
		allowed := map[string]struct{}{}
		for _, c := range in.Candidates {
			allowed[c.ID] = struct{}{}
		}
		for _, s := range resp.Scores {
			if _, ok := allowed[s.CandidateID]; !ok {
				return nil, plugin.NewError(plugin.KindInvalidOutput, "unknown_candidate", "score for unknown candidate")
			}
			if math.IsNaN(s.Score) || math.IsInf(s.Score, 0) || s.Score < 0 || s.Score > 1 {
				return nil, plugin.NewError(plugin.KindInvalidOutput, "score_out_of_range", "score must be in [0,1]")
			}
			out.Scores = append(out.Scores, plugin.CandidateScore{CandidateID: s.CandidateID, Score: s.Score})
		}
		return out, nil
	})
	if err != nil || value == nil {
		return plugin.ScoreResult{}, err
	}
	return value.(plugin.ScoreResult), nil
}

func (i *instance) Filter(ctx context.Context, in plugin.L2DecisionInput) (plugin.FilterResult, error) {
	call, _ := plugin.CallFrom(ctx)
	value, err := i.withGuest(ctx, call, plugin.StageFilter, func(g *guestInstance) (any, error) {
		payload, err := encodeStage(map[string]any{"candidates": in.Candidates, "poolId": in.PoolID})
		if err != nil {
			return nil, err
		}
		raw, err := g.callInvoke(ctx, StageIDFilter, payload)
		if err != nil {
			return nil, err
		}
		var resp struct {
			CandidateIDs []string `json:"candidateIds"`
		}
		if err := decodeStage(raw, &resp); err != nil {
			return nil, err
		}
		allowed := map[string]struct{}{}
		for _, c := range in.Candidates {
			allowed[c.ID] = struct{}{}
		}
		for _, id := range resp.CandidateIDs {
			if _, ok := allowed[id]; !ok {
				return nil, plugin.NewError(plugin.KindInvalidOutput, "hard_constraint_widened", "filter introduced unknown candidate")
			}
		}
		return plugin.FilterResult{CandidateIDs: resp.CandidateIDs}, nil
	})
	if err != nil || value == nil {
		return plugin.FilterResult{}, err
	}
	return value.(plugin.FilterResult), nil
}

func (i *instance) Match(ctx context.Context, in plugin.L1DecisionInput) (plugin.MatchResult, error) {
	_ = in
	_ = ctx
	return plugin.MatchResult{}, plugin.NewError(plugin.KindUnavailable, "not_implemented", "wasm match requires guest stage support")
}

func (i *instance) Select(ctx context.Context, in plugin.L1DecisionInput) (plugin.SelectResult, error) {
	_ = in
	_ = ctx
	return plugin.SelectResult{}, plugin.NewError(plugin.KindUnavailable, "not_implemented", "wasm select requires guest stage support")
}

func (i *instance) Failover(ctx context.Context, in plugin.FailoverInput) (plugin.FailoverResult, error) {
	_ = in
	_ = ctx
	return plugin.FailoverResult{}, plugin.NewError(plugin.KindUnavailable, "not_implemented", "wasm failover requires guest stage support")
}

func (i *instance) Pick(ctx context.Context, in plugin.L2DecisionInput) (plugin.PickResult, error) {
	_ = in
	_ = ctx
	return plugin.PickResult{}, plugin.NewError(plugin.KindUnavailable, "not_implemented", "wasm pick requires guest stage support")
}

func (i *instance) Transform(ctx context.Context, in plugin.TransformInput) (plugin.TransformResult, error) {
	_ = in
	_ = ctx
	return plugin.TransformResult{}, plugin.NewError(plugin.KindUnavailable, "not_implemented", "wasm transform requires guest stage support")
}

var (
	_ plugin.Factory  = (*Factory)(nil)
	_ plugin.L2Scorer = (*instance)(nil)
)
