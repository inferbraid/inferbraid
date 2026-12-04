// Package healthy implements the builtin healthy L2 filter.
package healthy

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/signalutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers healthy@builtin.
type Factory struct {
	Signals signalutil.Reader
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "healthy",
		Version:  "builtin",
		Category: plugin.CategoryL2,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageFilter},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"requireModelReady":{"type":"boolean"},
				"rejectPassiveBreak":{"type":"boolean"}
			},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	RequireModelReady  bool `json:"requireModelReady"`
	RejectPassiveBreak bool `json:"rejectPassiveBreak"`
}

type instance struct {
	cfg     config
	signals signalutil.Reader
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{RequireModelReady: false, RejectPassiveBreak: true}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid healthy config", err)
		}
	}
	return &instance{cfg: cfg, signals: f.Signals}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Filter drops unhealthy endpoints. Attrs remain the baseline; fresh health
// signals refine when a store is injected. Missing signals do not invent health.
func (i *instance) Filter(_ context.Context, in plugin.L2DecisionInput) (plugin.FilterResult, error) {
	ids := make([]string, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		if c.Attrs["healthy"] == "false" {
			continue
		}
		if i.signals != nil {
			if i.cfg.RejectPassiveBreak {
				if sig, ok := i.signals.LookupAnySource(c.ID, c.Generation, signals.SignalHealthPassiveBreak); ok && sig.Value >= 1 {
					continue
				}
			}
			if i.cfg.RequireModelReady {
				sig, ok := i.signals.LookupAnySource(c.ID, c.Generation, signals.SignalHealthModelReady)
				if !ok || sig.Value < 1 {
					continue
				}
			}
		}
		ids = append(ids, c.ID)
	}
	return plugin.FilterResult{CandidateIDs: ids}, nil
}

var _ plugin.Factory = Factory{}
var _ plugin.L2Filterer = (*instance)(nil)
