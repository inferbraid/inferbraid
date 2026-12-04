// Package failover implements the builtin L1 failover suggester.
// weight:0 pools participate only through this explicit failover path.
package failover

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers failover@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "failover",
		Version:  "builtin",
		Category: plugin.CategoryL1,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageFailover},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"order":{"type":"array","items":{"type":"string","minLength":1}},
				"retryOn":{"type":"array","items":{"type":"string"}},
				"maxAttempts":{"type":"integer","minimum":1}
			},
			"required":["order"],
			"additionalProperties":false
		}`,
	}
}

type config struct {
	Order       []string `json:"order"`
	RetryOn     []string `json:"retryOn"`
	MaxAttempts int      `json:"maxAttempts"`
}

type instance struct {
	cfg config
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{MaxAttempts: 2, RetryOn: []string{"upstream_not_sent"}}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid failover config", err)
		}
	}
	if len(cfg.Order) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "failover order must not be empty")
	}
	for _, id := range cfg.Order {
		if strings.TrimSpace(id) == "" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "failover order entries must be named")
		}
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 2
	}
	if len(cfg.RetryOn) == 0 {
		cfg.RetryOn = []string{"upstream_not_sent"}
	}
	return &instance{cfg: cfg}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Failover proposes the next pool after a failed attempt. It does not re-admit
// request-scoped quota; the host keeps the original request lease.
func (i *instance) Failover(_ context.Context, in plugin.FailoverInput) (plugin.FailoverResult, error) {
	if !retryable(in.FailureKind, i.cfg.RetryOn) {
		return plugin.FailoverResult{}, nil
	}
	idx := indexOf(i.cfg.Order, in.FailedPoolID)
	if idx < 0 {
		// Unknown failure source: start from the first configured fallback.
		idx = -1
	}
	nextIdx := idx + 1
	if nextIdx < 0 || nextIdx >= len(i.cfg.Order) {
		return plugin.FailoverResult{}, nil
	}
	// maxAttempts counts total pool tries including the failed one.
	attempt := nextIdx + 1
	if attempt > i.cfg.MaxAttempts {
		return plugin.FailoverResult{}, nil
	}
	return plugin.FailoverResult{NextPoolID: i.cfg.Order[nextIdx]}, nil
}

func retryable(kind string, allow []string) bool {
	if kind == "" {
		return false
	}
	for _, a := range allow {
		if a == kind || a == "*" {
			return true
		}
	}
	return false
}

func indexOf(items []string, want string) int {
	for i, item := range items {
		if item == want {
			return i
		}
	}
	return -1
}

var _ plugin.Factory = Factory{}
var _ plugin.L1FailOverer = (*instance)(nil)
