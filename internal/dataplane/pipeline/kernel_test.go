package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestMatchEntryPrefersExactHostThenLongestSegmentPrefix(t *testing.T) {
	t.Parallel()
	entries := []planv1.EntryMatch{
		{EntryID: "wild-long", Listener: "data", Host: "*.example.test", PathPrefix: "/v1/chat"},
		{EntryID: "exact-short", Listener: "data", Host: "api.example.test", PathPrefix: "/v1"},
		{EntryID: "wild-short", Listener: "data", Host: "*.example.test", PathPrefix: "/v1"},
	}

	got, ok := pipeline.MatchEntry(entries, "data", "API.EXAMPLE.TEST:443", "/v1/chat/completions")
	if !ok || got.EntryID != "exact-short" {
		t.Fatalf("exact match = %#v, %v", got, ok)
	}
	got, ok = pipeline.MatchEntry(entries, "data", "other.example.test", "/v1/chat/completions")
	if !ok || got.EntryID != "wild-long" {
		t.Fatalf("wildcard match = %#v, %v", got, ok)
	}
	if _, ok := pipeline.MatchEntry(entries[:1], "data", "other.example.test", "/v1/chatty"); ok {
		t.Fatal("path prefix must end on a segment boundary")
	}
}

func TestAuthorizeModelTreatsExplicitEmptyAllowedModelsAsInvisible(t *testing.T) {
	t.Parallel()
	routes := []planv1.AuthorizedRoute{{
		EntryID: "chat", RouteKey: "visible", OperationID: "openai.chat",
	}}
	none := []string{}
	_, err := pipeline.AuthorizeRoute(routes, "chat", "visible", "openai.chat", &none)
	if !errors.Is(err, pipeline.ErrRouteNotFound) {
		t.Fatalf("err = %v", err)
	}
	route, err := pipeline.AuthorizeRoute(routes, "chat", "visible", "openai.chat", nil)
	if err != nil || route.RouteKey != "visible" {
		t.Fatalf("route = %#v, err = %v", route, err)
	}
}

func TestAuthenticateEnforcesEntryAuthMode(t *testing.T) {
	t.Parallel()

	runner := pipeline.New()
	runner.Authenticators = map[string]plugin.Authenticator{
		"auth": allowingAuthenticator{},
	}
	for _, tt := range []struct {
		name    string
		entry   planv1.EntryMatch
		wantErr bool
	}{
		{
			name:    "public cannot silently become anonymous",
			entry:   entryMatchWithAuthMode(t, "public", ""),
			wantErr: true,
		},
		{
			name:    "legacy empty mode cannot silently become anonymous",
			entry:   planv1.EntryMatch{},
			wantErr: true,
		},
		{
			name:  "trusted may be anonymous",
			entry: entryMatchWithAuthMode(t, "trusted", ""),
		},
		{
			name:  "legacy plan may use pinned authenticator",
			entry: planv1.EntryMatch{AuthMountID: "auth"},
		},
		{
			name:  "public invokes mounted authenticator",
			entry: entryMatchWithAuthMode(t, "public", "auth"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := runner.Authenticate(t.Context(), tt.entry, http.Header{}, nil)
			if tt.wantErr && !errors.Is(err, pipeline.ErrUnauthorized) {
				t.Fatalf("err = %v, want unauthorized", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Authenticate() error = %v", err)
			}
		})
	}
}

func TestDecideRunsRequestAdmitOnceAndRejectsIllegalCandidate(t *testing.T) {
	t.Parallel()
	admit := &fakeRequestAdmittor{result: plugin.AdmitResult{
		Lease: &plugin.Lease{ID: "request-lease", Scope: plugin.LeaseScopeRequest},
	}}
	runner := pipeline.New()
	runner.RequestAdmittors = map[string]plugin.RequestAdmittor{"admit": admit}
	runner.L1Selectors = map[string]plugin.L1Selector{
		"select": fakeL1Selector{candidate: "not-authorized"},
	}
	p := decisionPlan()

	_, err := runner.Decide(context.Background(), pipeline.DecisionRequest{
		Plan:  p,
		Entry: p.EntryMatches[0],
		Route: p.AuthorizedRoutes[0],
		Meta:  meta.RequestMeta{OperationID: "openai.chat", RouteKey: "model-a"},
	})
	if !errors.Is(err, pipeline.ErrIllegalCandidate) {
		t.Fatalf("err = %v", err)
	}
	if admit.calls != 1 {
		t.Fatalf("request admit calls = %d", admit.calls)
	}
	if admit.releases != 1 || admit.finishes != 1 {
		t.Fatalf("request lease cleanup releases=%d finishes=%d", admit.releases, admit.finishes)
	}
	if pipeline.StatusCode(err) != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", pipeline.StatusCode(err))
	}
}

func TestDecideCapacityIs429(t *testing.T) {
	t.Parallel()
	runner := pipeline.New()
	runner.RequestAdmittors = map[string]plugin.RequestAdmittor{
		"admit": &fakeRequestAdmittor{result: plugin.AdmitResult{NoCapacity: true}},
	}
	p := decisionPlan()
	_, err := runner.Decide(context.Background(), pipeline.DecisionRequest{
		Plan: p, Entry: p.EntryMatches[0], Route: p.AuthorizedRoutes[0],
	})
	if !errors.Is(err, pipeline.ErrCapacity) || pipeline.StatusCode(err) != http.StatusTooManyRequests {
		t.Fatalf("err = %v status = %d", err, pipeline.StatusCode(err))
	}
}

func decisionPlan() planv1.Plan {
	return planv1.Plan{
		EntryMatches: []planv1.EntryMatch{{EntryID: "chat", MatchMode: "by_model"}},
		AuthorizedRoutes: []planv1.AuthorizedRoute{{
			EntryID: "chat", RouteKey: "model-a", OperationID: "openai.chat",
			PoolTargets: []planv1.PoolTarget{{PoolID: "pool-a", Weight: 1}},
		}},
		Pools: []planv1.BackendPool{{
			ID: "pool-a", Kind: "self_hosted",
			StaticEndpoints: []planv1.StaticEndpoint{{
				ID: "endpoint-a", Generation: "generation-a", Address: "https://upstream.example.test",
				Selectable: true,
			}},
		}},
		Stages: []planv1.Stage{
			{MountID: "admit", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageRequestAdmit},
			{MountID: "select", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageSelect},
		},
	}
}

type fakeRequestAdmittor struct {
	calls    int
	releases int
	finishes int
	result   plugin.AdmitResult
}

func (f *fakeRequestAdmittor) Close(context.Context) error { return nil }
func (f *fakeRequestAdmittor) RequestAdmit(context.Context, plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	f.calls++
	return f.result, nil
}
func (f *fakeRequestAdmittor) RenewLease(context.Context, plugin.Lease, string) (plugin.Lease, error) {
	return plugin.Lease{}, nil
}
func (f *fakeRequestAdmittor) ReleaseLease(context.Context, plugin.Lease, string) error {
	f.releases++
	return nil
}
func (f *fakeRequestAdmittor) OnFinish(context.Context, plugin.Lease, plugin.FinishReason) error {
	f.finishes++
	return nil
}

type fakeL1Selector struct{ candidate string }

func (fakeL1Selector) Close(context.Context) error { return nil }
func (f fakeL1Selector) Select(context.Context, plugin.L1DecisionInput) (plugin.SelectResult, error) {
	return plugin.SelectResult{CandidateID: f.candidate}, nil
}

type allowingAuthenticator struct{}

func (allowingAuthenticator) Close(context.Context) error { return nil }
func (allowingAuthenticator) Authenticate(context.Context, plugin.AuthInput) (plugin.AuthResult, error) {
	return plugin.AuthResult{Subject: meta.Subject{ID: "caller"}}, nil
}

func entryMatchWithAuthMode(t *testing.T, mode, mountID string) planv1.EntryMatch {
	t.Helper()
	raw := []byte(`{"authMode":"` + mode + `","authMountId":"` + mountID + `"}`)
	var entry planv1.EntryMatch
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	return entry
}
