// Package quota is a replaceable request-scoped quota example that exercises
// the shared lease interface without billing or charging semantics.
package quota

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers request-quota@builtin.
type Factory struct {
	Clock func() time.Time
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "request-quota",
		Version:  "builtin",
		Category: plugin.CategoryL1,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageRequestAdmit},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"maxConcurrent":{"type":"integer","minimum":1},
				"ttlSeconds":{"type":"integer","minimum":1}
			},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	MaxConcurrent int `json:"maxConcurrent"`
	TTLSeconds    int `json:"ttlSeconds"`
}

type leaseRecord struct {
	lease        plugin.Lease
	lastRenewKey string
}

type instance struct {
	cfg    config
	clock  func() time.Time
	mu     sync.Mutex
	byKey  map[string]leaseRecord
	active int
	seq    int
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{MaxConcurrent: 1, TTLSeconds: 30}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid request-quota config", err)
		}
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 1
	}
	if cfg.TTLSeconds <= 0 {
		cfg.TTLSeconds = 30
	}
	clock := f.Clock
	if clock == nil {
		clock = time.Now
	}
	return &instance{
		cfg:   cfg,
		clock: clock,
		byKey: make(map[string]leaseRecord),
	}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// RequestAdmit acquires a once-per-request lease. Identical idempotency keys
// return the same lease without double-charging capacity.
func (i *instance) RequestAdmit(_ context.Context, in plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	if in.IdempotencyKey == "" {
		return plugin.AdmitResult{}, plugin.NewError(plugin.KindInvalidOutput, "bad_request", "idempotency key required")
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.expireLocked()
	if existing, ok := i.byKey[in.IdempotencyKey]; ok {
		cp := existing.lease
		return plugin.AdmitResult{Lease: &cp}, nil
	}
	if i.active >= i.cfg.MaxConcurrent {
		return plugin.AdmitResult{Rejected: true, NoCapacity: true, RejectCode: "quota_exceeded", RejectMessage: "request quota exhausted"}, nil
	}
	i.seq++
	lease := plugin.Lease{
		ID:             "rq-" + itoa(i.seq),
		Scope:          plugin.LeaseScopeRequest,
		ResourceID:     in.Subject.ID,
		ExpiresAt:      i.clock().Add(time.Duration(i.cfg.TTLSeconds) * time.Second),
		IdempotencyKey: in.IdempotencyKey,
	}
	i.byKey[in.IdempotencyKey] = leaseRecord{lease: lease}
	i.active++
	cp := lease
	return plugin.AdmitResult{Lease: &cp}, nil
}

func (i *instance) RenewLease(_ context.Context, lease plugin.Lease, idempotencyKey string) (plugin.Lease, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.expireLocked()
	rec, ok := i.byKey[lease.IdempotencyKey]
	if !ok || rec.lease.ID != lease.ID {
		return plugin.Lease{}, plugin.NewError(plugin.KindBusinessReject, "unknown_lease", "lease not found")
	}
	if rec.lastRenewKey == idempotencyKey {
		return rec.lease, nil
	}
	rec.lease.ExpiresAt = i.clock().Add(time.Duration(i.cfg.TTLSeconds) * time.Second)
	rec.lastRenewKey = idempotencyKey
	i.byKey[lease.IdempotencyKey] = rec
	return rec.lease, nil
}

func (i *instance) ReleaseLease(_ context.Context, lease plugin.Lease, _ string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	rec, ok := i.byKey[lease.IdempotencyKey]
	if !ok {
		return nil
	}
	if rec.lease.ID != lease.ID {
		return plugin.NewError(plugin.KindBusinessReject, "lease_mismatch", "lease id mismatch")
	}
	delete(i.byKey, lease.IdempotencyKey)
	if i.active > 0 {
		i.active--
	}
	return nil
}

func (i *instance) OnFinish(ctx context.Context, lease plugin.Lease, _ plugin.FinishReason) error {
	return i.ReleaseLease(ctx, lease, lease.IdempotencyKey)
}

func (i *instance) expireLocked() {
	now := i.clock()
	for key, rec := range i.byKey {
		if !rec.lease.ExpiresAt.After(now) {
			delete(i.byKey, key)
			if i.active > 0 {
				i.active--
			}
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

var _ plugin.Factory = Factory{}
var _ plugin.RequestAdmittor = (*instance)(nil)
