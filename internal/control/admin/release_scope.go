package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

var releaseReads = map[string]string{
	"Entry": adminv1.PermissionEntryRead, "ModelRoute": adminv1.PermissionRouteRead,
	"BackendPool": adminv1.PermissionPoolRead, "PluginVersion": adminv1.PermissionPluginRead,
	"credential": adminv1.PermissionCredentialRead,
}

type versions map[store.Key]string

func planVersions(p planv1.Plan) versions {
	v := versions{}
	for _, d := range p.SelectedDeclarations {
		k := selectionKey(adminv1.ResourceSelection(d))
		if k.Kind == "" || k.Name == "" || d.Revision == "" || v[k] != "" && v[k] != d.Revision {
			return nil
		}
		v[k] = d.Revision
	}
	return v
}

// Compiled mounts and targets can cross namespace boundaries even when
// they have no standalone declaration (for example a built-in plugin).
func planAllowed(p planv1.Plan, check func(string, string) bool) bool {
	for _, d := range p.SelectedDeclarations {
		k := selectionKey(adminv1.ResourceSelection(d))
		if !check(k.Namespace, k.Kind) {
			return false
		}
	}
	for _, e := range p.EntryMatches {
		if !check(e.Namespace, "Entry") {
			return false
		}
	}
	for _, r := range p.AuthorizedRoutes {
		if !check(r.RouteNamespace(), "ModelRoute") {
			return false
		}
		for _, t := range r.PoolTargets {
			if !check(t.TargetNamespace(), "BackendPool") {
				return false
			}
		}
	}
	for _, b := range p.Pools {
		if !check(b.PoolNamespace(), "BackendPool") {
			return false
		}
	}
	for _, s := range p.Stages {
		if !check(s.StageNamespace(), "PluginVersion") {
			return false
		}
	}
	for _, v := range p.PluginVersions {
		if !check(v.Namespace, "PluginVersion") {
			return false
		}
	}
	for _, v := range p.CredentialVersions {
		if !check(v.Namespace, "credential") {
			return false
		}
	}
	return true
}

// Read only the durable ledger under the caller's transaction. Never use
// the in-memory coordinator snapshot as proof of replacement authority.
type publicationLedger struct {
	ReleaseGroup, DesiredRevision, DesiredReleaseID, DesiredPlanDigest string
	Releases                                                           map[string]release.ReleaseRecord
	CommitRecords                                                      []release.CommitRecord
}

func (l publicationLedger) committed(ctx context.Context, tx store.Txn, c release.CommitRecord) (planv1.Plan, error) {
	r, ok := l.Releases[c.ReleaseID]
	p, err := planv1.DecodeJSON(r.Plan)
	if !ok || err != nil || r.ReleaseID != c.ReleaseID || r.ReleaseGroup != l.ReleaseGroup ||
		r.CandidateRevision != c.DesiredRevision || r.PlanDigest != c.PlanDigest ||
		p.ReleaseGroup != l.ReleaseGroup || p.Revision != c.DesiredRevision || p.Digest != c.PlanDigest ||
		len(planVersions(p)) == 0 || release.VerifyStoredPlan(ctx, tx, r) != nil {
		return planv1.Plan{}, errScope
	}
	digest, err := p.ComputeDigest()
	if err != nil || digest != c.PlanDigest {
		return planv1.Plan{}, errScope
	}
	return p, nil
}

func guardReplacement(ctx context.Context, tx store.Txn, state *registryState, g TokenGrant, req adminv1.ReleaseRequest, candidate *planv1.Plan) error {
	group := req.ReleaseGroup
	action := g.action
	if action == "" {
		action = adminv1.PermissionReleaseCreate
	}
	check := func(ns, kind string) bool {
		ns = normalizedNamespace(ns)
		_, err := state.check(g, group, ns)
		read, known := releaseReads[kind]
		return known && err == nil && g.Allows(action, ns, group) && g.Allows(read, ns, group)
	}
	selected := versions{}
	historical := false
	for _, sel := range req.Selections {
		k := selectionKey(sel)
		if !check(k.Namespace, k.Kind) || selected[k] != "" || sel.Revision == "" {
			return errScope
		}
		selected[k] = sel.Revision
		obj, err := tx.Get(ctx, k)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		historical = historical || obj.Revision != sel.Revision
	}
	if candidate != nil {
		if candidate.ReleaseGroup != group || !planAllowed(*candidate, check) {
			return errScope
		}
		compiled := planVersions(*candidate)
		if compiled == nil || action == adminv1.PermissionReleaseCreate && len(compiled) == 0 {
			return errScope
		}
		for k, rev := range compiled {
			if selected[k] != rev {
				return errScope
			}
		}
	}
	var l publicationLedger
	obj, err := tx.Get(ctx, store.Key{Namespace: "_system", Kind: "release_group_state", Name: group})
	if err == nil {
		if json.Unmarshal(obj.Payload, &l) != nil || l.ReleaseGroup != group || l.Releases == nil {
			return errScope
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if len(l.CommitRecords) > 0 {
		head := l.CommitRecords[len(l.CommitRecords)-1]
		if head.ReleaseID != l.DesiredReleaseID || head.DesiredRevision != l.DesiredRevision || head.PlanDigest != l.DesiredPlanDigest {
			return errScope
		}
		base, err := l.committed(ctx, tx, head)
		if err != nil || !planAllowed(base, check) {
			return errScope
		}
		for k := range planVersions(base) {
			if selected[k] != "" {
				continue
			}
			// A deleted declaration may disappear from a replacement, but its
			// namespace and read permission were still checked above.
			if _, err := tx.Get(ctx, k); err == nil {
				if g.AllowCRDSource && req.Inventory != nil {
					continue
				}
				historical = true
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
	} else if l.DesiredReleaseID != "" || l.DesiredRevision != "" || l.DesiredPlanDigest != "" {
		return errScope
	}
	// Replaying an old key must not bypass the original baseline or
	// dependency scope after the desired pointer has moved.
	if record, ok := l.Releases[req.RequestID]; ok && req.RequestID != "" {
		if action == adminv1.PermissionReleasePreview {
			return &adminv1.APIError{Code: adminv1.ErrorConflict, Status: http.StatusConflict}
		}
		original, err := planv1.DecodeJSON(record.Plan)
		if err != nil || record.ReleaseGroup != group || record.ReleaseID != req.RequestID ||
			record.WriterGeneration != PublicationGeneration(ctx) || !planAllowed(original, check) ||
			release.VerifyStoredPlan(ctx, tx, record) != nil {
			return errScope
		}
		if record.BaseRevision != "" && record.BaseRevision != l.DesiredRevision {
			found := false
			for _, commit := range l.CommitRecords {
				if commit.DesiredRevision != record.BaseRevision {
					continue
				}
				base, err := l.committed(ctx, tx, commit)
				if err != nil || !planAllowed(base, check) {
					return errScope
				}
				found = true
				break
			}
			if !found {
				return errScope
			}
		}
	} else if (action == adminv1.PermissionReleasePreview || candidate != nil) && req.BaseRevision != l.DesiredRevision {
		return &adminv1.APIError{Code: adminv1.ErrorConflict, Status: http.StatusConflict}
	}
	if !historical {
		return nil
	}
	if !g.Allows(PermissionRollback, "", group) {
		return errScope
	}
	for _, commit := range slices.Backward(l.CommitRecords) {
		// Discard non-matching selections before reading the immutable copy.
		raw, ok := l.Releases[commit.ReleaseID]
		if !ok {
			continue
		}
		var index struct{ SelectedDeclarations []planv1.ResourceVersion }
		if json.Unmarshal(raw.Plan, &index) != nil || !maps.Equal(selected, planVersions(planv1.Plan{SelectedDeclarations: index.SelectedDeclarations})) {
			continue
		}
		target, err := l.committed(ctx, tx, commit)
		if err != nil {
			return err
		}
		if !planAllowed(target, check) {
			return errScope
		}
		if candidate != nil {
			restored := *candidate
			restored.Revision = target.Revision
			digest, err := restored.ComputeDigest()
			if err != nil || digest != target.Digest {
				return errScope
			}
		}
		return nil
	}
	return errScope
}

// GuardCandidate repeats authorization against the actual compilation in
// the coordinator transaction, before replay or discovery fencing.
func GuardCandidate(ctx context.Context, tx store.Txn, req adminv1.ReleaseRequest, p planv1.Plan) error {
	return guardPublication(ctx, tx, req, &p)
}

func writeReleaseError(w http.ResponseWriter, err error) {
	if errors.Is(err, revocations.ErrPlanVersionRevoked) {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorDependencyUnsatisfied, Status: http.StatusUnprocessableEntity, Message: "release dependency revoked",
			Issues: []adminv1.Issue{{Code: "dependency_revoked", Message: "release dependency revoked"}},
		})
		return
	}
	api, ok := errors.AsType[*adminv1.APIError](err)
	if !ok {
		api = unavailableError("release unavailable")
	}
	writeAPIError(w, &adminv1.APIError{Code: api.Code, Status: api.Status, Message: "release request rejected"})
}

func (s *Server) previewScope(ctx context.Context, r adminv1.PreviewRequest, p planv1.Plan, ref *string) error {
	done := errors.New("preview complete")
	err := s.Store.Txn(ctx, func(tx store.Txn) error {
		req := adminv1.ReleaseRequest{RequestID: r.RequestID, ReleaseGroup: r.ReleaseGroup, BaseRevision: r.BaseRevision, Selections: r.Selections}
		if err := GuardCandidate(ctx, tx, req, p); err != nil {
			return err
		}
		if r.RequestID != "" {
			var err error
			*ref, err = intentRef(ctx, tx, requestGrant(ctx), req, p)
			if err != nil {
				return err
			}
		}
		return done
	})
	if errors.Is(err, done) {
		return nil
	}
	return err
}

func releaseView(r adminv1.Release, g TokenGrant) adminv1.Release {
	v := adminv1.Release{ID: r.ID, RequestID: r.RequestID, ReleaseGroup: r.ReleaseGroup, BaseRevision: r.BaseRevision, CandidateRevision: r.CandidateRevision, PlanDigest: r.PlanDigest, State: r.State}
	if !g.AllowCRDSource && len(g.Namespaces) == 0 && g.Allows(adminv1.PermissionStatusRead, "", r.ReleaseGroup) {
		v.Members = r.Members
	}
	return v
}

var issueField = regexp.MustCompile(`^spec\.(staticEndpoints(\[[0-9]+\]\.id)?|credentialRef|protocol|primaryAuth|releaseGroup)$`)

func safeIssues(issues []adminv1.Issue) []adminv1.Issue {
	out := make([]adminv1.Issue, len(issues))
	for i, v := range issues {
		out[i] = adminv1.Issue{Code: v.Code, Message: "declaration validation failed"}
		if issueField.MatchString(v.FieldPath) {
			out[i].FieldPath = v.FieldPath
		}
	}
	return out
}

func decodeReleaseJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	w.Header().Set("Cache-Control", "no-store")
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		writeAPIError(w, invalidArgumentError("invalid release request"))
		return false
	}
	return true
}

// Keep the old wire shape, including non-null arrays. The digest identifies
// the internal candidate and cannot be recomputed from this projection.
func previewView(p planv1.Plan) planv1.Plan {
	view := planv1.Plan{SchemaVersion: p.SchemaVersion, PluginContractVersion: p.PluginContractVersion, ReleaseGroup: p.ReleaseGroup, Revision: p.Revision,
		SelectedDeclarations: p.SelectedDeclarations, PluginVersions: p.PluginVersions, CredentialVersions: p.CredentialVersions, RequiredCapabilities: p.RequiredCapabilities}.Normalized()
	for _, route := range p.AuthorizedRoutes {
		view.AuthorizedRoutes = append(view.AuthorizedRoutes, planv1.AuthorizedRoute{Namespace: route.Namespace, EntryID: route.EntryID, RouteKey: route.RouteKey, OperationID: route.OperationID, PoolTargets: []planv1.PoolTarget{}, RequiredCapabilities: []string{}})
	}
	view.Digest = p.Digest
	return view
}
