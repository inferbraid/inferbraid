package admin

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Restart invalidates outstanding previews. Accepted requests remain recoverable
// from the coordinator ledger without this process-local signing key.
var intentKey = func() []byte {
	key := make([]byte, 32)
	rand.Read(key)
	return key
}()

// PublicationScope persists the effective grant, without a bearer or session
// identifier. A renewed session can recover a request under unchanged authority.
func PublicationScope(ctx context.Context) string {
	raw, _ := json.Marshal(requestGrant(ctx))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func intentRef(ctx context.Context, tx store.Txn, g TokenGrant, req adminv1.ReleaseRequest, plan planv1.Plan) (string, error) {
	req.PreviewRef = ""
	mac := hmac.New(sha256.New, intentKey)
	enc := json.NewEncoder(mac)
	if err := enc.Encode([]any{g.identity, g, req, plan.Digest}); err != nil {
		return "", err
	}
	// A selection may become historical between preview and confirmation,
	// even if the caller is independently authorized to roll back.
	for _, sel := range req.Selections {
		obj, err := tx.Get(ctx, selectionKey(sel))
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		if err := enc.Encode(obj.Revision); err != nil {
			return "", err
		}
	}
	var epoch struct{ NextSessionGeneration, NextAdmissionGeneration, RevocationWatermark uint64 }
	obj, err := tx.Get(ctx, store.Key{Namespace: "_system", Kind: "release_group_state", Name: req.ReleaseGroup})
	if err == nil {
		if json.Unmarshal(obj.Payload, &epoch) != nil {
			return "", errScope
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if err := enc.Encode(epoch); err != nil {
		return "", err
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (s *Server) handleInventory(w http.ResponseWriter, r *http.Request) {
	group := r.URL.Query().Get("releaseGroup")
	g, ok := s.authorize(w, r, adminv1.PermissionReleaseCreate, "", group)
	if !ok {
		return
	}
	if !g.AllowCRDSource || group == "" || s.Store == nil {
		denied(w)
		return
	}
	out := adminv1.ReleaseInventory{Objects: []adminv1.ResourceSelection{}}
	ctx := r.Context()
	err := s.Store.Txn(ctx, func(tx store.Txn) error {
		state, err := lockRegistry(ctx, tx)
		if err != nil {
			return err
		}
		o, err := state.check(g, group, "")
		if err != nil || o == nil || len(state.Legacy) != 0 {
			return errScope
		}
		if err := o.checkMembership(ctx, tx, group); err != nil {
			return err
		}
		out.BaseRevision, err = groupHead(ctx, tx, group)
		if err != nil {
			return err
		}
		out.WriterGeneration = o.Generation
		for _, v := range o.Objects {
			if !g.Allows(releaseReads[v.Key.Kind], v.Key.Namespace, group) {
				return errScope
			}
			out.Objects = append(out.Objects, inventorySelection(v))
		}
		return nil
	})
	if err != nil {
		writeReleaseError(w, err)
		return
	}
	sort.Slice(out.Objects, func(i, j int) bool {
		return objectID(selectionKey(out.Objects[i])) < objectID(selectionKey(out.Objects[j]))
	})
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleLookupRelease(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	group, id := q.Get("releaseGroup"), q.Get("requestId")
	g, ok := s.authorize(w, r, adminv1.PermissionReleaseRead, "", group)
	if !ok {
		return
	}
	if group == "" || id == "" || len(q["releaseGroup"]) != 1 || len(q["requestId"]) != 1 {
		writeAPIError(w, invalidArgumentError("releaseGroup and requestId are required"))
		return
	}
	if !g.Allows(adminv1.PermissionReleaseCreate, "", group) || group != s.localGroup() {
		denied(w)
		return
	}
	if s.Store == nil {
		writeAPIError(w, unavailableError("release ledger unavailable"))
		return
	}
	record, err := s.acceptedRequest(r.Context(), group, id)
	if err != nil {
		writeReleaseError(w, err)
		return
	}
	if record == nil {
		writeAPIError(w, notFoundError("release"))
		return
	}
	if values, requested := q["intentDigest"]; requested {
		if len(values) != 1 || record.IntentDigest == "" || values[0] != record.IntentDigest || record.AuthorizationFingerprint == "" || g.AllowCRDSource {
			writeAPIError(w, &adminv1.APIError{Code: adminv1.ErrorConflict, Status: http.StatusConflict, Message: "release request rejected"})
			return
		}
		writeJSON(w, http.StatusOK, struct {
			adminv1.Release
			IntentMatched bool `json:"intentMatched"`
		}{originalRelease(record), true})
		return
	}
	writeJSON(w, http.StatusOK, originalRelease(record))
}

func originalRelease(record *release.ReleaseRecord) adminv1.Release {
	return adminv1.Release{ID: record.ReleaseID, RequestID: record.RequestID, ReleaseGroup: record.ReleaseGroup, BaseRevision: record.BaseRevision, CandidateRevision: record.CandidateRevision, PlanDigest: record.PlanDigest, State: string(record.Status)}
}

// Resolve against the acceptance transaction, even if the HTTP handler never
// got to write its legacy idempotency cache. Check the original baseline too.
func (s *Server) acceptedRequest(ctx context.Context, group, id string) (*release.ReleaseRecord, error) {
	g := requestGrant(ctx)
	var found *release.ReleaseRecord
	done := errors.New("lookup complete")
	err := s.Store.Txn(ctx, func(tx store.Txn) error {
		state, err := lockRegistry(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := state.check(g, group, ""); err != nil || len(state.Legacy) != 0 {
			return errScope
		}
		obj, err := tx.Get(ctx, store.Key{Namespace: "_system", Kind: "release_group_state", Name: group})
		if errors.Is(err, store.ErrNotFound) {
			return done
		}
		if err != nil {
			return err
		}
		var l publicationLedger
		if json.Unmarshal(obj.Payload, &l) != nil || l.ReleaseGroup != group || l.Releases == nil {
			return errScope
		}
		check := func(ns, kind string) bool {
			ns = normalizedNamespace(ns)
			_, err := state.check(g, group, ns)
			return err == nil && g.Allows(releaseReads[kind], ns, group) && g.Allows(adminv1.PermissionReleaseCreate, ns, group) && g.Allows(adminv1.PermissionReleaseRead, ns, group)
		}
		if len(l.CommitRecords) > 0 {
			head := l.CommitRecords[len(l.CommitRecords)-1]
			p, err := l.committed(ctx, tx, head)
			if err != nil || head.ReleaseID != l.DesiredReleaseID || head.DesiredRevision != l.DesiredRevision || head.PlanDigest != l.DesiredPlanDigest || !planAllowed(p, check) {
				return errScope
			}
		} else if l.DesiredRevision != "" || l.DesiredReleaseID != "" || l.DesiredPlanDigest != "" {
			return errScope
		}
		var record release.ReleaseRecord
		for releaseID, r := range l.Releases {
			if r.RequestID != id {
				continue
			}
			if releaseID == "" || r.ReleaseID != releaseID || record.ReleaseID != "" {
				return errScope
			}
			record = r
		}
		if record.ReleaseID == "" {
			return done
		}
		if record.WriterGeneration != PublicationGeneration(ctx) || record.AuthorizationFingerprint != "" && record.AuthorizationFingerprint != PublicationScope(ctx) {
			return errScope
		}
		p, err := l.committed(ctx, tx, release.CommitRecord{ReleaseID: record.ReleaseID, DesiredRevision: record.CandidateRevision, PlanDigest: record.PlanDigest})
		if err != nil || !planAllowed(p, check) {
			return errScope
		}
		if record.BaseRevision != "" {
			valid := false
			for _, c := range l.CommitRecords {
				if c.DesiredRevision == record.BaseRevision {
					base, err := l.committed(ctx, tx, c)
					valid = err == nil && planAllowed(base, check)
					break
				}
			}
			if !valid {
				return errScope
			}
		}
		found = &record
		return done
	})
	if !errors.Is(err, done) {
		return nil, err
	}
	return found, nil
}

func inventorySelection(v receipt) adminv1.ResourceSelection {
	kind := v.Key.Kind
	if kind == "credential" {
		kind = "Credential"
	}
	return adminv1.ResourceSelection{Namespace: v.Key.Namespace, Kind: kind, Name: v.Key.Name, Revision: v.Revision}
}

// ServeWriterStatus exposes the same bounded group proof on both listeners.
func (s *Server) ServeWriterStatus(w http.ResponseWriter, r *http.Request) {
	group := s.localGroup()
	g, ok := s.authorize(w, r, adminv1.PermissionStatusRead, "", group)
	if !ok {
		return
	}
	if !g.AllowCRDSource || s.Coordinator == nil || s.Store == nil {
		denied(w)
		return
	}
	c, err := release.OpenCoordinator(r.Context(), group, s.Store, nil)
	if err != nil {
		writeAPIError(w, unavailableError("release status unavailable"))
		return
	}
	snap := AdmissionView(c.Snapshot(), s.RequiredAdmissionCapability)
	if snap.Error != "" || snap.ReleaseGroup != group || !s.CurrentOperator(r.Context(), g) {
		denied(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"releaseGroup": group, "committedRevision": snap.CommittedRevision, "committedPlanDigest": snap.CommittedPlanDigest,
		"revocationWatermark": snap.RevocationWatermark, "admission": groupAdmission(snap), "memberSummary": GroupProgress(snap),
		"members": map[string]any{}, "releases": map[string]any{}, "commitRecords": []any{}, "planReferences": map[string]any{},
	})
}

func groupAdmission(s release.Snapshot) adminv1.GroupAdmission {
	var counts adminv1.GroupAdmission
	for id, m := range s.Members {
		if m.State != release.MemberReady || m.AdmissionGeneration == "" || m.AdmissionRevision == "" {
			continue
		}
		counts.AdmittedMembers++
		if id != "" && m.InstanceID == id && m.SessionGeneration != "" && !m.AwaitingApply && s.CommittedRevision != "" && s.CommittedPlanDigest != "" && m.AdmissionRevision == s.CommittedRevision && m.AppliedRevision == s.CommittedRevision && m.AppliedPlanDigest == s.CommittedPlanDigest {
			counts.AppliedMembers++
		}
	}
	return counts
}
