package app

import (
	"context"
	"fmt"
	"path"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/gemini"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Durable release records track reported apply/admission, not a pinned
// serving runtime. The control plane must not simulate one from the Store.
const splitExplainUnavailableReason = "explain requires the local applied data-plane runtime; split control-plane release records do not include the pinned runtime or its local routing view"

type appliedPlanProvider struct {
	runtime *mergedRuntime
}

func (p appliedPlanProvider) AppliedPlan(_ context.Context) (planv1.Plan, bool, error) {
	if p.runtime == nil || !p.runtime.dp.IsAdmitted() {
		return planv1.Plan{}, false, nil
	}
	plan, ok := p.runtime.servingPlan.Load()
	return plan, ok, nil
}

type planExplainer struct {
	runtime *mergedRuntime
}

func (e planExplainer) Explain(
	ctx context.Context,
	in adminv1.ExplainRequest,
	plan planv1.Plan,
) (adminv1.ExplainResponse, error) {
	if e.runtime == nil {
		return adminv1.ExplainResponse{}, fmt.Errorf("explain runner unavailable")
	}
	pinned, err := e.runtime.dp.PinForRequest()
	if err != nil {
		return adminv1.ExplainResponse{}, fmt.Errorf("pin explain plan: %w", err)
	}
	defer pinned.Release()
	runtime, ok := pinned.Runtime().(*httpserver.Runtime)
	if !ok || pinned.Identity().Revision != plan.Revision || pinned.Identity().Digest != plan.Digest {
		return adminv1.ExplainResponse{}, fmt.Errorf("applied plan changed before explain")
	}
	plan = pinned.Plan()
	entry, ok := findExplainEntry(plan.EntryMatches, in.Namespace, in.EntryID)
	if !ok {
		return adminv1.ExplainResponse{}, fmt.Errorf("entry %q not found in applied plan", in.EntryID)
	}
	operationID := explainOperation(in.Path)
	routeKey := strings.TrimSpace(in.Model)
	if pos := strings.LastIndex(in.Path, "/v1beta/models/"); pos >= 0 {
		if model, _, ok := gemini.ParsePath(in.Path[pos:]); ok {
			routeKey = model
			operationID = gemini.Operation
		}
	}
	if routeKey == "" && len(plan.AuthorizedRoutes) > 0 {
		for _, route := range plan.AuthorizedRoutes {
			if route.EntryID != entry.EntryID || route.RouteNamespace() != explainNamespace(in.Namespace) {
				continue
			}
			routeKey = route.RouteKey
			if operationID == "" {
				operationID = route.OperationID
			}
			break
		}
	}
	if operationID == "" {
		operationID = "openai.chat"
	}
	route, err := pipeline.AuthorizeRouteInNamespace(plan.AuthorizedRoutes, in.Namespace, entry.EntryID, routeKey, operationID, nil)
	if err != nil {
		return adminv1.ExplainResponse{}, err
	}
	result, err := runtime.Runner.Explain(ctx, pipeline.DecisionRequest{
		Plan: plan, Entry: entry, Route: route,
		Meta: meta.RequestMeta{
			OperationID: operationID, RouteKey: routeKey,
			RequiredCaps: append([]string(nil), route.RequiredCapabilities...),
		},
		Subject:   meta.Subject{ID: "diagnostics"},
		RequestID: "explain",
		Mode:      plugin.CallModeExplain,
	})
	if err != nil {
		return adminv1.ExplainResponse{}, err
	}
	trace, err := pipeline.MarshalTrace(result)
	if err != nil {
		return adminv1.ExplainResponse{}, err
	}
	return adminv1.ExplainResponse{Revision: plan.Revision, Trace: trace}, nil
}

func explainNamespace(namespace string) string {
	if namespace == "" {
		return "default"
	}
	return namespace
}

// findExplainEntry matches namespace and entry identity together. An explicit
// namespace with no matching entry must report not found instead of falling
// back to a same-named entry from another namespace.
func findExplainEntry(entries []planv1.EntryMatch, namespace, entryID string) (planv1.EntryMatch, bool) {
	want := explainNamespace(namespace)
	for _, candidate := range entries {
		if candidate.EntryID == entryID && explainNamespace(candidate.Namespace) == want {
			return candidate, true
		}
	}
	return planv1.EntryMatch{}, false
}

func explainOperation(requestPath string) string {
	cleaned := path.Clean("/" + strings.TrimPrefix(requestPath, "/"))
	switch {
	case strings.HasSuffix(cleaned, "/v1/chat/completions"):
		return "openai.chat"
	case strings.HasSuffix(cleaned, "/v1/rerank"):
		return "rerank.v1"
	case strings.HasSuffix(cleaned, "/v1/embeddings"):
		return "openai.embeddings"
	case strings.HasSuffix(cleaned, "/v1/responses"):
		return "openai.responses"
	case strings.HasSuffix(cleaned, "/v1/messages"):
		return "anthropic.messages"
	default:
		return ""
	}
}
