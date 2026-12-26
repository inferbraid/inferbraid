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
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/api/configjson"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	var request adminv1.PreviewRequest
	if !decodeReleaseJSON(w, r, &request) {
		return
	}
	request.ReleaseGroup = defaultReleaseGroup(request.ReleaseGroup)
	grant, ok := s.authorize(w, r, adminv1.PermissionReleasePreview, "", request.ReleaseGroup)
	if !ok {
		return
	}
	if coordinator, ok := s.Coordinator.(*release.Coordinator); ok && coordinator.ReleaseGroup != request.ReleaseGroup {
		writeAPIError(w, notFoundError("release group"))
		return
	}
	plan, issues, err := s.compileSelections(
		r.Context(), request.ReleaseGroup, request.BaseRevision, request.Selections, grant,
	)
	if err != nil {
		writeReleaseError(w, err)
		return
	}
	if len(issues) != 0 {
		writeAPIError(w, &adminv1.APIError{
			Code:    adminv1.ErrorDependencyUnsatisfied,
			Message: "candidate declarations failed validation",
			Status:  http.StatusUnprocessableEntity,
			Issues:  safeIssues(issues),
		})
		return
	}
	var ref string
	if s.Store != nil {
		if err := s.previewScope(r.Context(), request, plan, &ref); err != nil {
			writeReleaseError(w, err)
			return
		}
		if _, err := revocations.NewAuthority(s.Store).CheckPlan(r.Context(), request.ReleaseGroup, plan); err != nil {
			writeReleaseError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, struct {
		adminv1.PreviewResponse
		Diff PreviewDiff `json:"diff"`
	}{
		PreviewResponse: adminv1.PreviewResponse{PreviewRef: ref, Plan: previewView(plan)},
		Diff: PreviewDiff{
			BaseRevision:      request.BaseRevision,
			CandidateRevision: plan.Revision,
			Selected:          plan.SelectedDeclarations,
		},
	})
}

func (s *Server) handleCreateRelease(w http.ResponseWriter, r *http.Request) {
	var request adminv1.ReleaseRequest
	if !decodeReleaseJSON(w, r, &request) {
		return
	}
	request.ReleaseGroup = defaultReleaseGroup(request.ReleaseGroup)
	grant, ok := s.authorize(w, r, adminv1.PermissionReleaseCreate, "", request.ReleaseGroup)
	if !ok {
		return
	}
	if coordinator, ok := s.Coordinator.(*release.Coordinator); ok && coordinator.ReleaseGroup != request.ReleaseGroup {
		writeAPIError(w, notFoundError("release group"))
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
	for _, sel := range request.Selections {
		ns := normalizedNamespace(sel.Namespace)
		if !grant.Allows(adminv1.PermissionReleaseCreate, ns, request.ReleaseGroup) {
			denied(w)
			return
		}
		if !grant.Allows(PermissionRollback, ns, request.ReleaseGroup) && !s.currentSelection(r.Context(), sel) {
			denied(w)
			return
		}
	}
	fingerprint := ReleaseFingerprint(request)
	if s.Store != nil && s.Coordinator != nil {
		record, err := s.acceptedRequest(r.Context(), request.ReleaseGroup, request.RequestID)
		if err != nil {
			writeReleaseError(w, err)
			return
		}
		if record != nil && record.InputFingerprint != "" {
			if record.InputFingerprint != fingerprint {
				writeAPIError(w, &adminv1.APIError{Code: adminv1.ErrorConflict, Status: 409})
				return
			}
			writeJSON(w, http.StatusAccepted, originalRelease(record))
			return
		}
	}
	if s.Store != nil {
		existing, err := s.readReleaseIdempotency(r.Context(), request)
		if err != nil {
			writeReleaseError(w, err)
			return
		}
		if existing != nil {
			if existing.WriterGeneration != PublicationGeneration(r.Context()) {
				denied(w)
				return
			}
			if existing.Fingerprint != fingerprint {
				writeAPIError(w, &adminv1.APIError{
					Code: adminv1.ErrorConflict, Status: http.StatusConflict,
					Message: "requestId was already used with different release input",
				})
				return
			}
			s.writeIdempotentRelease(w, r, *existing)
			return
		}
	}
	plan, issues, err := s.compileSelections(
		r.Context(), request.ReleaseGroup, request.BaseRevision, request.Selections, grant,
	)
	if err != nil {
		writeReleaseError(w, err)
		return
	}
	if len(issues) != 0 {
		writeAPIError(w, &adminv1.APIError{
			Code:    adminv1.ErrorDependencyUnsatisfied,
			Message: "candidate declarations failed validation",
			Status:  http.StatusUnprocessableEntity,
			Issues:  safeIssues(issues),
		})
		return
	}
	if s.Store != nil {
		if _, err := revocations.NewAuthority(s.Store).CheckPlan(r.Context(), request.ReleaseGroup, plan); err != nil {
			writeReleaseError(w, err)
			return
		}
	}
	if !grant.AllowCRDSource {
		if request.PreviewRef == "" || request.Inventory != nil || !grant.Allows(adminv1.PermissionReleasePreview, "", request.ReleaseGroup) {
			denied(w)
			return
		}
		if s.Store == nil {
			writeAPIError(w, unavailableError("release store unavailable"))
			return
		}
		err := s.Store.Txn(r.Context(), func(tx store.Txn) error {
			ref, err := intentRef(r.Context(), tx, grant, request, plan)
			if err != nil {
				return err
			}
			if ref != request.PreviewRef {
				return &adminv1.APIError{Code: adminv1.ErrorConflict, Status: 409}
			}
			return nil
		})
		if err != nil {
			writeReleaseError(w, err)
			return
		}
	}
	if err := s.ensurePlanDiscoveryBindings(r.Context(), plan); err != nil {
		writeReleaseError(w, err)
		return
	}
	submitted, err := s.ReleaseSubmitter.Submit(r.Context(), request, plan)
	if err != nil {
		writeReleaseError(w, err)
		return
	}
	if s.Store != nil && s.Coordinator == nil {
		record, err := s.writeReleaseIdempotency(r.Context(), request, releaseIdempotency{
			RequestID:    request.RequestID,
			ReleaseGroup: request.ReleaseGroup,
			Fingerprint:  fingerprint, WriterGeneration: PublicationGeneration(r.Context()),
			ReleaseID:         submitted.ID,
			CandidateRevision: submitted.CandidateRevision,
			PlanDigest:        submitted.PlanDigest,
			WarmDeadline:      s.releaseWarmDeadline(submitted.ID),
		})
		if err != nil {
			writeReleaseError(w, err)
			return
		}
		if record.Fingerprint != fingerprint {
			writeAPIError(w, &adminv1.APIError{
				Code: adminv1.ErrorConflict, Status: http.StatusConflict,
				Message: "requestId was already used with different release input",
			})
			return
		}
		if record.ReleaseID != submitted.ID {
			s.writeIdempotentRelease(w, r, record)
			return
		}
	}
	writeJSON(w, http.StatusAccepted, releaseView(submitted))
}

func (s *Server) handleGetRelease(w http.ResponseWriter, r *http.Request) {
	grant, ok := s.authorize(w, r, adminv1.PermissionReleaseRead, "", "")
	if !ok {
		return
	}
	reader, ok := s.ReleaseSubmitter.(ReleaseReader)
	if !ok {
		writeAPIError(w, unavailableError("release reader is not configured"))
		return
	}
	currentRelease, err := reader.GetRelease(r.Context(), r.PathValue("id"))
	if err != nil {
		writeReleaseError(w, err)
		return
	}
	if currentRelease.ID != r.PathValue("id") || currentRelease.ReleaseGroup == "" || !grant.Allows(adminv1.PermissionReleaseRead, "", currentRelease.ReleaseGroup) {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied", Status: http.StatusForbidden,
		})
		return
	}
	currentRelease = releaseView(currentRelease)
	// Coordinator details are optional: deployments without a coordinator keep
	// returning the original release state without an error.
	if coordinator, ok := s.Coordinator.(ReleaseCoordinatorSnapshot); ok {
		snap := coordinator.Snapshot()
		id := currentRelease.ID
		record, found := snap.Releases[id]
		if grant.AllowCRDSource && (!found || record.WriterGeneration != grant.WriterGeneration) {
			denied(w)
			return
		}
		selections, allowed := selectionsForGrant(record, grant)
		if snap.Error != "" || snap.ReleaseGroup != "" && snap.ReleaseGroup != currentRelease.ReleaseGroup ||
			record.ReleaseGroup != "" && record.ReleaseGroup != currentRelease.ReleaseGroup ||
			record.ReleaseID != "" && record.ReleaseID != id || found && !allowed || !found && len(grant.Namespaces) > 0 {
			denied(w)
			return
		}
		if found && !grant.AllowCRDSource {
			currentRelease.Selections = selections
			projectReleaseDetail(&currentRelease, record)
		}
	} else if len(grant.Namespaces) > 0 {
		denied(w)
		return
	}
	writeJSON(w, http.StatusOK, currentRelease)
}

// projectReleaseDetail adds the read-only coordinator ledger fields to one
// release response. It never exposes the stored plan bytes; selections are
// projected from the immutable plan and filtered by the caller's namespace
// scope.
func projectReleaseDetail(detail *adminv1.Release, record release.ReleaseRecord) {
	if record.CommittedAt != nil && !record.CommittedAt.IsZero() {
		detail.CommittedAt = record.CommittedAt.UTC().Format(time.RFC3339)
	}
	if len(record.History) != 0 {
		detail.History = make([]adminv1.ReleaseStatusEvent, 0, len(record.History))
		for _, event := range record.History {
			if event.At.IsZero() {
				continue // A projected event must carry a valid RFC 3339 time.
			}
			detail.History = append(detail.History, adminv1.ReleaseStatusEvent{
				Status: string(event.Status),
				At:     event.At.UTC().Format(time.RFC3339Nano),
			})
		}
	}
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
		StrictEntryAuth:  s.StrictEntryAuth,
		HostCapabilities: maps.Clone(s.HostCapabilities),
	}
	// Authorize the whole batch before reporting historical config errors.
	// Keep the exact Entry bytes checked by the existing group policy.
	entries := make(map[int][]byte)
	for i, selection := range selections {
		key := selectionKey(selection)
		if len(grant.Namespaces) != 0 && !grant.Namespaces[key.Namespace] {
			return planv1.Plan{}, nil, errScope
		}
		if action := releaseReads[key.Kind]; action != "" && !grant.Allows(action, key.Namespace, releaseGroup) {
			return planv1.Plan{}, nil, &adminv1.APIError{
				Code: adminv1.ErrorForbidden, Message: "selected namespace is outside token scope",
				Status: http.StatusForbidden,
			}
		}
		if selection.Name == "" || selection.Revision == "" {
			return planv1.Plan{}, nil, invalidArgumentError("selection name and revision are required")
		}
		if key.Kind == "Entry" {
			raw, err := s.readSelection(ctx, key, selection.Revision)
			if err != nil {
				return planv1.Plan{}, nil, err
			}
			if !grant.visible(key.Kind, raw) {
				return planv1.Plan{}, nil, errScope
			}
			entries[i] = raw
		}
	}
	for i, selection := range selections {
		namespace := normalizedNamespace(selection.Namespace)
		switch strings.ToLower(selection.Kind) {
		case "entry":
			var value adminv1.Entry
			if err := s.decodeSelection(releaseGroup, selectionKey(selection), entries[i], &value); err != nil {
				return planv1.Plan{}, nil, err
			}
			input.Entries = append(input.Entries, value)
		case "modelroute", "model_route", "route":
			var value adminv1.ModelRoute
			if err := s.loadSelection(ctx, releaseGroup, store.Key{
				Namespace: namespace, Kind: "ModelRoute", Name: selection.Name,
			}, selection.Revision, &value); err != nil {
				return planv1.Plan{}, nil, err
			}
			input.Routes = append(input.Routes, value)
		case "backendpool", "backend_pool", "pool":
			var value adminv1.BackendPool
			if err := s.loadSelection(ctx, releaseGroup, store.Key{
				Namespace: namespace, Kind: "BackendPool", Name: selection.Name,
			}, selection.Revision, &value); err != nil {
				return planv1.Plan{}, nil, err
			}
			input.Pools = append(input.Pools, value)
		case "pluginversion", "plugin_version", "plugin":
			var value adminv1.PluginVersion
			if err := s.loadSelection(ctx, releaseGroup, store.Key{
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
	ctx context.Context, group string,
	key store.Key,
	revision string,
	output any,
) error {
	raw, err := s.readSelection(ctx, key, revision)
	if err != nil {
		return err
	}
	return s.decodeSelection(group, key, raw, output)
}

func (s *Server) readSelection(ctx context.Context, key store.Key, revision string) ([]byte, error) {
	if s.DeclarationVersions == nil && s.Store == nil {
		return nil, unavailableError("store is not configured")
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
			return nil, &adminv1.APIError{
				Code:    adminv1.ErrorDependencyUnsatisfied,
				Message: fmt.Sprintf("selected %s %q is unavailable", key.Kind, key.Name),
				Status:  http.StatusUnprocessableEntity,
			}
		}
		return nil, err
	}
	if object.Revision != revision {
		return nil, &adminv1.APIError{
			Code:    adminv1.ErrorDependencyUnsatisfied,
			Message: fmt.Sprintf("selected %s %q revision is unavailable", key.Kind, key.Name),
			Status:  http.StatusUnprocessableEntity,
		}
	}
	return object.Payload, nil
}

func (s *Server) decodeSelection(group string, key store.Key, raw []byte, output any) error {
	// Older immutable revisions may predate validation on PUT.
	switch key.Kind {
	case "Entry", "ModelRoute", "BackendPool":
		if err := configjson.ValidateFor(raw, output); err != nil {
			return invalidArgumentError(err.Error())
		}
	}
	if s.safeDeclaration(key, group, raw) != nil {
		return invalidArgumentError(errConfig.Error())
	}
	if err := json.Unmarshal(raw, output); err != nil {
		return fmt.Errorf("decode selected %s %q: %w", key.Kind, key.Name, err)
	}
	return nil
}

// releaseIdempotency is the authoritative retry record for one Admin
// submission. The Store transaction decides the first writer; the record
// keeps the original release identity, candidate, digest, and deadline.
type releaseIdempotency struct {
	RequestID         string    `json:"requestId"`
	ReleaseGroup      string    `json:"releaseGroup"`
	Fingerprint       string    `json:"fingerprint"`
	WriterGeneration  uint64    `json:"writerGeneration,omitempty"`
	ReleaseID         string    `json:"releaseId"`
	CandidateRevision string    `json:"candidateRevision"`
	PlanDigest        string    `json:"planDigest"`
	WarmDeadline      time.Time `json:"warmDeadline"`
}

// releaseWarmDeadline reads the original deadline from the authoritative
// release coordinator so the retry record never invents a new one.
func (s *Server) releaseWarmDeadline(id string) time.Time {
	reader, ok := s.Coordinator.(interface{ Snapshot() release.Snapshot })
	if !ok || id == "" {
		return time.Time{}
	}
	return reader.Snapshot().Releases[id].WarmDeadline
}

// ReleaseFingerprint binds the accepted request to its exact confirmation or inventory.
func ReleaseFingerprint(request adminv1.ReleaseRequest) string {
	if request.Inventory != nil || request.PreviewRef != "" {
		raw, _ := json.Marshal(request)
		sum := sha256.Sum256(raw)
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	ordered := append([]adminv1.ResourceSelection(nil), request.Selections...)
	sort.Slice(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		return left.Namespace+"\x00"+left.Kind+"\x00"+left.Name+"\x00"+left.Revision <
			right.Namespace+"\x00"+right.Kind+"\x00"+right.Name+"\x00"+right.Revision
	})
	payload, _ := json.Marshal(struct {
		ReleaseGroup string                      `json:"releaseGroup"`
		BaseRevision string                      `json:"baseRevision"`
		Selections   []adminv1.ResourceSelection `json:"selections"`
	}{request.ReleaseGroup, request.BaseRevision, ordered})
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func releaseIdempotencyKey(group, requestID string) store.Key {
	sum := sha256.Sum256([]byte(group + "\x00" + requestID))
	return store.Key{Namespace: "_system", Kind: "release_request", Name: hex.EncodeToString(sum[:16])}
}

func (s *Server) readReleaseIdempotency(
	ctx context.Context, req adminv1.ReleaseRequest,
) (*releaseIdempotency, error) {
	group, requestID := req.ReleaseGroup, req.RequestID
	var object store.Object
	err := s.Store.Txn(ctx, func(tx store.Txn) error {
		if err := GuardPublication(ctx, tx, req); err != nil {
			return err
		}
		var err error
		object, err = tx.Get(ctx, releaseIdempotencyKey(group, requestID))
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record releaseIdempotency
	if err := json.Unmarshal(object.Payload, &record); err != nil {
		return nil, fmt.Errorf("decode release idempotency %q: %w", requestID, err)
	}
	return &record, nil
}

func (s *Server) writeReleaseIdempotency(
	ctx context.Context, req adminv1.ReleaseRequest, incoming releaseIdempotency,
) (releaseIdempotency, error) {
	key := releaseIdempotencyKey(incoming.ReleaseGroup, incoming.RequestID)
	var result releaseIdempotency
	err := s.Store.Txn(ctx, func(tx store.Txn) error {
		if err := GuardPublication(ctx, tx, req); err != nil {
			return err
		}
		object, err := tx.Get(ctx, key)
		revision := ""
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			var existing releaseIdempotency
			if err := json.Unmarshal(object.Payload, &existing); err != nil {
				return fmt.Errorf("decode release idempotency %q: %w", incoming.RequestID, err)
			}
			if existing.WriterGeneration != incoming.WriterGeneration {
				return errScope
			}
			result = existing
			return nil
		}
		payload, err := json.Marshal(incoming)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, store.Object{Key: key, Revision: "1", Payload: payload}, revision); err != nil {
			return err
		}
		result = incoming
		return nil
	})
	return result, err
}

func (s *Server) writeIdempotentRelease(
	w http.ResponseWriter, r *http.Request, record releaseIdempotency,
) {
	reader, ok := s.ReleaseSubmitter.(ReleaseReader)
	if !ok {
		writeAPIError(w, unavailableError("release reader is not configured"))
		return
	}
	current, err := reader.GetRelease(r.Context(), record.ReleaseID)
	if err != nil {
		writeReleaseError(w, err)
		return
	}
	if current.ID == "" {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorConflict, Status: http.StatusConflict,
			Message: "original release for this requestId is unavailable",
		})
		return
	}
	writeJSON(w, http.StatusAccepted, releaseView(current))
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

func selectionKey(sel adminv1.ResourceSelection) store.Key {
	k := store.Key{Namespace: normalizedNamespace(sel.Namespace), Name: sel.Name}
	switch strings.ToLower(sel.Kind) {
	case "entry":
		k.Kind = "Entry"
	case "modelroute", "model_route", "route":
		k.Kind = "ModelRoute"
	case "backendpool", "backend_pool", "pool":
		k.Kind = "BackendPool"
	case "pluginversion", "plugin_version", "plugin":
		k.Kind = "PluginVersion"
	case "credential":
		k.Kind = "credential"
	}
	return k
}

func (s *Server) currentSelection(ctx context.Context, sel adminv1.ResourceSelection) bool {
	k := selectionKey(sel)
	if s.Store == nil || k.Kind == "" || sel.Revision == "" {
		return false
	}
	obj, err := s.Store.Snapshot(ctx, k)
	return err == nil && obj.Revision == sel.Revision
}
