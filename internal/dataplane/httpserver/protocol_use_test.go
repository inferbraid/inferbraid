package httpserver_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestGatewayRequiresTheBoundInlineProtocolChecker(t *testing.T) {
	t.Parallel()

	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	t.Cleanup(upstream.Close)

	checkOK := func(context.Context) error { return nil }
	checkDenied := func(context.Context) error { return errors.New("plugin revoked") }
	for _, tt := range []struct {
		name   string
		change func(*planv1.Plan, map[string]func(context.Context) error)
		want   int
	}{
		{"configured", nil, http.StatusOK},
		{"missing entry checker", func(_ *planv1.Plan, checks map[string]func(context.Context) error) {
			delete(checks, "entry-chat-protocol")
		}, http.StatusServiceUnavailable},
		{"missing pool checker", func(_ *planv1.Plan, checks map[string]func(context.Context) error) {
			delete(checks, "pool-a-protocol")
		}, http.StatusServiceUnavailable},
		{"wrong stage", func(p *planv1.Plan, _ map[string]func(context.Context) error) {
			p.Stages[2].Stage = plugin.StageDecode
		}, http.StatusServiceUnavailable},
		{"wrong namespace", func(p *planv1.Plan, _ map[string]func(context.Context) error) {
			p.Stages[2].Namespace = "another"
		}, http.StatusServiceUnavailable},
		{"unbound entry", func(p *planv1.Plan, _ map[string]func(context.Context) error) {
			p.EntryMatches[0].ProtocolMountID = ""
		}, http.StatusServiceUnavailable},
		{"another mount at the same scope does not replace the bound checker", func(p *planv1.Plan, checks map[string]func(context.Context) error) {
			other := p.Stages[2]
			other.MountID = "another-pool-protocol"
			p.Stages = append(p.Stages, other)
			checks[other.MountID], checks[other.Scope] = checkOK, checkOK
			checks[p.Pools[0].ProtocolMountID] = checkDenied
		}, http.StatusServiceUnavailable},
		{"legacy with no configured protocols", func(p *planv1.Plan, checks map[string]func(context.Context) error) {
			p.EntryMatches[0].ProtocolMountID, p.Pools[0].ProtocolMountID = "", ""
			p.Stages = p.Stages[:1]
			clear(checks)
		}, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := readinessServer(t, readinessOptions{upstream: upstream.URL})
			holder := base.Plan
			p, _ := holder.Load()
			p.EntryMatches[0].ProtocolMountID = "entry-chat-protocol"
			p.Pools[0].ProtocolMountID = "pool-a-protocol"
			p.Stages = append(p.Stages,
				planv1.Stage{
					MountID: p.EntryMatches[0].ProtocolMountID, Scope: "entry/chat", Namespace: "default",
					Category: string(plugin.CategoryProtocol), Stage: plugin.StageDecode,
					PluginName: "openai-chat", PluginVersion: "builtin-v1", Carrier: string(plugin.RuntimeBuiltin),
				},
				planv1.Stage{
					MountID: p.Pools[0].ProtocolMountID, Scope: "pool/pool-a", Namespace: "default",
					Category: string(plugin.CategoryProtocol), Stage: plugin.StageEncodeUpstream,
					PluginName: "openai-chat", PluginVersion: "builtin-v1", Carrier: string(plugin.RuntimeBuiltin),
				},
			)
			var boundChecks int
			countCheck := func(context.Context) error {
				boundChecks++
				return nil
			}
			checks := map[string]func(context.Context) error{
				p.EntryMatches[0].ProtocolMountID: countCheck,
				p.Pools[0].ProtocolMountID:        countCheck,
			}
			if tt.change != nil {
				tt.change(&p, checks)
			}
			holder.StoreRuntime(p, &httpserver.Runtime{Runner: base.Pipeline, ProtocolUses: checks}, nil)
			server := httpserver.NewWithOptions(base.Pipeline, httpserver.Options{
				PlanRequired: true, Client: base.Client,
				Pin: func(bool) (*plan.PinnedPlan, func(), error) {
					pinned, ok := holder.PinForRequest()
					if !ok {
						return nil, nil, errors.New("no plan")
					}
					return pinned, pinned.Release, nil
				},
			})
			before := upstreamCalls.Load()
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, chatRequest())
			if rec.Code != tt.want {
				t.Errorf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body.String())
			}
			if tt.want == http.StatusOK {
				if calls := upstreamCalls.Load() - before; calls != 1 {
					t.Errorf("upstream calls = %d, want 1", calls)
				}
				if boundChecks != len(checks) {
					t.Errorf("bound checks called = %d, want %d", boundChecks, len(checks))
				}
			} else {
				if !strings.Contains(rec.Body.String(), "protocol_unavailable") {
					t.Errorf("unexpected response: %s", rec.Body.String())
				}
				if calls := upstreamCalls.Load() - before; calls != 0 {
					t.Errorf("upstream calls = %d, want 0", calls)
				}
			}
		})
	}
}
