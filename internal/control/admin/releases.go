package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	var request adminv1.PreviewRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	request.ReleaseGroup = defaultReleaseGroup(request.ReleaseGroup)
	grant, ok := s.authorize(w, r, adminv1.PermissionReleasePreview, "", request.ReleaseGroup)
	if !ok {
		return
	}
	plan, issues, err := s.compileSelections(
		r.Context(), request.ReleaseGroup, request.BaseRevision, request.Selections, grant,
	)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	if len(issues) != 0 {
		writeAPIError(w, &adminv1.APIError{
			Code:    adminv1.ErrorDependencyUnsatisfied,
			Message: "candidate declarations failed validation",
			Status:  http.StatusUnprocessableEntity,
			Issues:  issues,
		})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		adminv1.PreviewResponse
		Diff PreviewDiff `json:"diff"`
	}{
		PreviewResponse: adminv1.PreviewResponse{Plan: plan},
		Diff: PreviewDiff{
			BaseRevision:      request.BaseRevision,
			CandidateRevision: plan.Revision,
			Selected:          plan.SelectedDeclarations,
		},
	})
}

func (s *Server) handleCreateRelease(w http.ResponseWriter, r *http.Request) {
	var request adminv1.ReleaseRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	request.ReleaseGroup = defaultReleaseGroup(request.ReleaseGroup)
	grant, ok := s.authorize(w, r, adminv1.PermissionReleaseCreate, "", request.ReleaseGroup)
	if !ok {
		return
	}
	if request.RequestID == "" {
		writeAPIError(w, invalidArgumentError("requestId is required"))
		return
	}
	if s.ReleaseSubmitter == nil {
		writeAPIError(w, unavailableError("release submitter is not configured"))
		return
	}
	plan, issues, err := s.compileSelections(
		r.Context(), request.ReleaseGroup, request.BaseRevision, request.Selections, grant,
	)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	if len(issues) != 0 {
		writeAPIError(w, &adminv1.APIError{
			Code:    adminv1.ErrorDependencyUnsatisfied,
			Message: "candidate declarations failed validation",
			Status:  http.StatusUnprocessableEntity,
			Issues:  issues,
		})
		return
	}
	release, err := s.ReleaseSubmitter.Submit(r.Context(), request, plan)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, release)
}

func (s *Server) handleGetRelease(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorize(w, r, adminv1.PermissionReleaseRead, "", ""); !ok {
		return
	}
	reader, ok := s.ReleaseSubmitter.(ReleaseReader)
	if !ok {
		writeAPIError(w, unavailableError("release reader is not configured"))
		return
	}
	release, err := reader.GetRelease(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, release)
}

func (s *Server) compileSelections(
	ctx context.Context,
	releaseGroup, baseRevision string,
	selections []adminv1.ResourceSelection,
	grant TokenGrant,
) (planv1.Plan, []adminv1.Issue, error) {
	if s.Compiler == nil {
		return planv1.Plan{}, nil, unavailableError("compiler is not configured")
	}
	input := compiler.Input{
		ReleaseGroup:     releaseGroup,
		Revision:         candidateRevision(releaseGroup, baseRevision, selections),
		HostCapabilities: cloneStrings(s.HostCapabilities),
	}
	for _, selection := range selections {
		namespace := normalizedNamespace(selection.Namespace)
		if len(grant.Namespaces) != 0 && !grant.Namespaces[namespace] {
			return planv1.Plan{}, nil, &adminv1.APIError{
				Code: adminv1.ErrorForbidden, Message: "selected namespace is outside token scope",
				Status: http.StatusForbidden,
			}
		}
		if selection.Name == "" || selection.Revision == "" {
			return planv1.Plan{}, nil, invalidArgumentError("selection name and revision are required")
		}
		switch strings.ToLower(selection.Kind) {
		case "entry":
			var value adminv1.Entry
			if err := s.loadSelection(ctx, store.Key{
				Namespace: namespace, Kind: "Entry", Name: selection.Name,
			}, selection.Revision, &value); err != nil {
				return planv1.Plan{}, nil, err
			}
			input.Entries = append(input.Entries, value)
		case "modelroute", "model_route", "route":
			var value adminv1.ModelRoute
			if err := s.loadSelection(ctx, store.Key{
				Namespace: namespace, Kind: "ModelRoute", Name: selection.Name,
			}, selection.Revision, &value); err != nil {
				return planv1.Plan{}, nil, err
			}
			input.Routes = append(input.Routes, value)
		case "backendpool", "backend_pool", "pool":
			var value adminv1.BackendPool
			if err := s.loadSelection(ctx, store.Key{
				Namespace: namespace, Kind: "BackendPool", Name: selection.Name,
			}, selection.Revision, &value); err != nil {
				return planv1.Plan{}, nil, err
			}
			input.Pools = append(input.Pools, value)
		case "pluginversion", "plugin_version", "plugin":
			var value adminv1.PluginVersion
			if err := s.loadSelection(ctx, store.Key{
				Namespace: namespace, Kind: "PluginVersion", Name: selection.Name,
			}, selection.Revision, &value); err != nil {
				return planv1.Plan{}, nil, err
			}
			input.Plugins = append(input.Plugins, value)
		case "credential":
			if s.Credentials == nil {
				return planv1.Plan{}, nil, unavailableError("credential service is not configured")
			}
			value, err := s.Credentials.GetCredential(ctx, namespace, selection.Name)
			if err != nil {
				return planv1.Plan{}, nil, err
			}
			if value.Meta.Revision != selection.Revision {
				return planv1.Plan{}, nil, preconditionError("selected credential revision is not current")
			}
			input.Credentials = append(input.Credentials, value)
		default:
			return planv1.Plan{}, nil, invalidArgumentError("unsupported selection kind " + selection.Kind)
		}
	}
	plan, issues := s.Compiler.Compile(ctx, input)
	return plan, issues, nil
}

func (s *Server) loadSelection(
	ctx context.Context,
	key store.Key,
	revision string,
	output any,
) error {
	if s.DeclarationVersions == nil && s.Store == nil {
		return unavailableError("store is not configured")
	}
	var object store.Object
	var err error
	if s.DeclarationVersions != nil {
		object, err = s.DeclarationVersions.ReadDeclarationVersion(ctx, key, revision)
	} else {
		object, err = s.Store.Snapshot(ctx, key)
	}
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &adminv1.APIError{
				Code:    adminv1.ErrorDependencyUnsatisfied,
				Message: fmt.Sprintf("selected %s %q is unavailable", key.Kind, key.Name),
				Status:  http.StatusUnprocessableEntity,
			}
		}
		return err
	}
	if object.Revision != revision {
		return &adminv1.APIError{
			Code:    adminv1.ErrorDependencyUnsatisfied,
			Message: fmt.Sprintf("selected %s %q revision is unavailable", key.Kind, key.Name),
			Status:  http.StatusUnprocessableEntity,
		}
	}
	if err := json.Unmarshal(object.Payload, output); err != nil {
		return fmt.Errorf("decode selected %s %q: %w", key.Kind, key.Name, err)
	}
	return nil
}

func candidateRevision(
	releaseGroup, baseRevision string,
	selections []adminv1.ResourceSelection,
) string {
	ordered := append([]adminv1.ResourceSelection(nil), selections...)
	sort.Slice(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		return left.Namespace+"\x00"+left.Kind+"\x00"+left.Name+"\x00"+left.Revision <
			right.Namespace+"\x00"+right.Kind+"\x00"+right.Name+"\x00"+right.Revision
	})
	payload, _ := json.Marshal(struct {
		ReleaseGroup string                      `json:"releaseGroup"`
		BaseRevision string                      `json:"baseRevision"`
		Selections   []adminv1.ResourceSelection `json:"selections"`
	}{releaseGroup, baseRevision, ordered})
	sum := sha256.Sum256(payload)
	return "candidate-" + hex.EncodeToString(sum[:16])
}

func defaultReleaseGroup(group string) string {
	if group == "" {
		return adminv1.DefaultReleaseGroup
	}
	return group
}

func cloneStrings(input map[string]string) map[string]string {
	output := make(map[string]string, len(input))
	maps.Copy(output, input)
	return output
}
