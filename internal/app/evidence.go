package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/api/configjson"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
)

func bindRestricted(s *admin.Server, opt ServeOptions) error {
	if opt.AdminGrantsFile == "" {
		return nil
	}
	raw, err := os.ReadFile(opt.AdminGrantsFile)
	if err != nil {
		return errors.New("cannot read Admin grants")
	}
	defer clear(raw)
	var grants []struct {
		Token, Subject                         string
		Namespaces, ReleaseGroups, Permissions []string
	}
	invalid := errors.New("invalid restricted Admin grant")
	if len(raw) > 1<<20 || configjson.ValidateFor(raw, &grants) != nil || json.Unmarshal(raw, &grants) != nil || len(grants) == 0 {
		return invalid
	}
	for _, g := range grants {
		if g.Token == opt.AdminToken || g.Token == opt.operatorToken || strings.TrimSpace(g.Token) != g.Token || g.Token == "" || s.Tokens[g.Token].Subject != "" || strings.TrimSpace(g.Subject) == "" {
			return invalid
		}
		grant := admin.TokenGrant{Subject: g.Subject, AuthorizationVersion: 1, Namespaces: map[string]bool{}, ReleaseGroups: map[string]bool{}, Permissions: map[string]bool{}}
		for _, x := range []struct {
			keys []string
			set  map[string]bool
		}{{g.Namespaces, grant.Namespaces}, {g.ReleaseGroups, grant.ReleaseGroups}, {g.Permissions, grant.Permissions}} {
			if len(x.keys) == 0 {
				return invalid
			}
			for _, k := range x.keys {
				if strings.TrimSpace(k) == "" {
					return invalid
				}
				x.set[k] = true
			}
		}
		s.Tokens[g.Token] = grant
	}
	return nil
}

// startEvidence drains only a host-owned buffer. Injected collectors retain ownership.
func startEvidence(ctx context.Context, opt *ServeOptions, dp *splitDataPlane) *telemetry.ExecutionStore {
	store := &telemetry.ExecutionStore{}
	if opt.Attribution != nil {
		return store
	}
	b := attribution.New(1024)
	opt.Attribution = b
	go func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		sink := splitTelemetrySink{plane: dp}
		batch := make([]api.ExecutionFact, 0, 64)
		flush := func() {
			if len(batch) > 0 {
				raw, _ := json.Marshal(telemetryIngestRequest{Facts: batch})
				_ = sink.post(ctx, raw, len(batch))
				batch = batch[:0]
			}
		}
		type key struct{ request, attempt, mount, stage string }
		starts := map[key]time.Time{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				flush()
			case r := <-b.Records():
				f := api.ExecutionFact{
					Namespace:                r.Namespace,
					ReleaseGroup:             r.ReleaseGroup,
					RequestID:                r.RequestID,
					AttemptID:                r.AttemptID,
					InstanceID:               r.InstanceID,
					SessionGeneration:        r.SessionGeneration,
					Revision:                 r.Revision,
					Digest:                   r.Digest,
					MountID:                  r.MountID,
					Stage:                    r.Stage,
					Implementation:           r.Implementation,
					ImplementationID:         r.ImplementationID,
					Version:                  r.Version,
					Carrier:                  r.Carrier,
					EventType:                r.EventType,
					FailureKind:              r.FailureKind,
					Phase:                    r.Phase,
					Result:                   r.Result,
					PoolID:                   r.PoolID,
					EndpointID:               r.EndpointID,
					Receiver:                 r.Receiver,
					ReceiverImplementationID: r.ReceiverImplementationID,
					Observed:                 r.Observed.UnixMilli(),
				}
				k := key{r.RequestID, r.AttemptID, r.MountID, r.Stage}
				switch r.Phase {
				case "dispatch":
					if len(starts) >= 4096 {
						clear(starts)
					}
					starts[k] = r.Observed
				case "dispatch_result":
					if t, ok := starts[k]; ok {
						d := r.Observed.Sub(t).Microseconds()
						f.DurationUs = &d
						delete(starts, k)
					}
				}
				if dp == nil {
					store.Append(f)
				} else {
					batch = append(batch, f)
					if len(batch) == cap(batch) {
						flush()
					}
				}
			}
		}
	}()
	return store
}
