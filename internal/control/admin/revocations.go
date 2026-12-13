package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/revocationref"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// maxRevocationReasonBytes bounds the operator-supplied audit reason so it can
// never turn the audit object into an unbounded payload.
const maxRevocationReasonBytes = 512

// RevocationCreator is the authoritative revocation write boundary used by
// the Admin REST route. Implementations must be idempotent by requestId.
type RevocationCreator interface {
	RevokeWithActor(context.Context, controlrev.Request, string) (controlrev.Record, error)
}

// RevocationReader performs authoritative revocation snapshot reads.
type RevocationReader interface {
	Snapshot(context.Context, string) (controlrev.Snapshot, error)
}

// AttachRevocationAudit installs the Admin audit writer on a revocation
// authority. Audit facts are committed in the same transaction as revocations.
func AttachRevocationAudit(authority *controlrev.Authority, st store.Store) {
	if authority == nil || st == nil {
		return
	}
	authority.SetAuditDetailWriter(revocationAuditWriter(st))
}

func (s *Server) handleCreateRevocation(w http.ResponseWriter, r *http.Request) {
	var request adminv1.RevocationRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	request.ReleaseGroup = defaultReleaseGroup(request.ReleaseGroup)
	if request.RequestID == "" || request.VersionID == "" || request.Kind == "" {
		writeAPIError(w, invalidArgumentError("requestId, kind and versionId are required"))
		return
	}
	namespace, ok := revocationref.Namespace(request.VersionID)
	if !ok {
		writeAPIError(w, invalidArgumentError("versionId must use namespace/name@version"))
		return
	}
	grant, ok := s.authorize(w, r, adminv1.PermissionRevocationCreate, namespace, request.ReleaseGroup)
	if !ok {
		return
	}
	kind, err := parseRevocationKind(request.Kind)
	if err != nil {
		writeAPIError(w, invalidArgumentError(err.Error()))
		return
	}
	reason := strings.TrimSpace(request.Reason)
	if len(reason) > maxRevocationReasonBytes {
		writeAPIError(w, invalidArgumentError(fmt.Sprintf(
			"reason must not exceed %d bytes", maxRevocationReasonBytes)))
		return
	}
	if s.Revocations == nil {
		writeAPIError(w, unavailableError("revocation authority is not configured"))
		return
	}
	// The actor always comes from the authorized token grant; request bodies
	// cannot supply createdBy.
	record, err := s.Revocations.RevokeWithActor(r.Context(), controlrev.Request{
		RequestID:      request.RequestID,
		ReleaseGroup:   request.ReleaseGroup,
		Kind:           kind,
		VersionID:      request.VersionID,
		CancelInFlight: request.CancelInFlight,
		Reason:         reason,
	}, grant.Subject)
	if err != nil {
		s.writeRevocationError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, adminv1.Revocation{
		ID:        record.RequestID,
		Watermark: strconv.FormatUint(record.Watermark, 10),
	})
}

func (s *Server) writeRevocationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrConflict):
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorConflict, Message: err.Error(), Status: http.StatusConflict,
		})
	case errors.Is(err, store.ErrNotSupported):
		writeAPIError(w, unavailableError("authoritative store does not support revocations"))
	default:
		s.writeServiceError(w, err)
	}
}

func (s *Server) handleListRevocations(w http.ResponseWriter, r *http.Request) {
	releaseGroup := defaultReleaseGroup(r.URL.Query().Get("releaseGroup"))
	grant, ok := s.authorize(w, r, adminv1.PermissionRevocationRead, "", releaseGroup)
	if !ok {
		return
	}
	reader := s.revocationReader()
	if reader == nil {
		writeAPIError(w, unavailableError("revocation reader is not configured"))
		return
	}
	snapshot, err := reader.Snapshot(r.Context(), releaseGroup)
	if err != nil {
		s.writeRevocationError(w, err)
		return
	}
	records := make([]adminv1.RevocationRecord, 0, len(snapshot.Records))
	for _, record := range snapshot.Records {
		namespace, ok := revocationref.Namespace(record.VersionID)
		if !ok {
			continue
		}
		if len(grant.Namespaces) != 0 && !grant.Namespaces[namespace] {
			continue
		}
		createdAt := record.RevokedAt.UTC().Format(time.RFC3339)
		createdBy, reason := s.revocationAuditDetail(r.Context(), snapshot.ReleaseGroup, record)
		records = append(records, adminv1.RevocationRecord{
			VersionID:      record.VersionID,
			Kind:           string(record.Kind),
			CancelInFlight: record.CancelInFlight,
			Watermark:      record.Watermark,
			RevokedAt:      createdAt,
			CreatedAt:      createdAt,
			CreatedBy:      createdBy,
			Reason:         reason,
		})
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Watermark != records[j].Watermark {
			return records[i].Watermark > records[j].Watermark
		}
		return records[i].VersionID < records[j].VersionID
	})
	writeJSON(w, http.StatusOK, adminv1.RevocationList{
		ReleaseGroup: snapshot.ReleaseGroup,
		Watermark:    snapshot.Watermark,
		Records:      records,
	})
}

func (s *Server) revocationReader() RevocationReader {
	if reader, ok := s.Revocations.(RevocationReader); ok {
		return reader
	}
	if s.Store == nil {
		return nil
	}
	return controlrev.NewAuthority(s.Store)
}

// revocationAuditDetail reads the operator context of one already authorized
// revocation fact. It never creates records, never widens the namespace-scoped
// record set, and ignores audit objects whose identity does not match the
// authoritative fact. A missing or unreadable audit fact degrades gracefully.
func (s *Server) revocationAuditDetail(
	ctx context.Context, group string, record controlrev.Record,
) (actor, reason string) {
	if s.Store == nil || record.RequestID == "" {
		return "", ""
	}
	object, err := s.Store.Snapshot(ctx, revocationAuditKey(firstNonEmpty(record.ReleaseGroup, group), record.RequestID))
	if errors.Is(err, store.ErrNotFound) {
		return "", ""
	}
	if err != nil {
		slog.Warn("admin: read revocation audit failed", "requestId", record.RequestID, "error", err)
		return "", ""
	}
	var audit revocationAuditRecord
	if err := json.Unmarshal(object.Payload, &audit); err != nil {
		slog.Warn("admin: decode revocation audit failed", "requestId", record.RequestID, "error", err)
		return "", ""
	}
	if audit.RequestID != record.RequestID || audit.VersionID != record.VersionID ||
		audit.ReleaseGroup != firstNonEmpty(record.ReleaseGroup, group) {
		return "", ""
	}
	return audit.Actor, audit.Reason
}

func parseRevocationKind(value string) (controlrev.Kind, error) {
	switch strings.ToLower(value) {
	case string(controlrev.KindCredential):
		return controlrev.KindCredential, nil
	case string(controlrev.KindPlugin):
		return controlrev.KindPlugin, nil
	default:
		return "", fmt.Errorf("unsupported revocation kind %q", value)
	}
}

type revocationAuditRecord struct {
	RequestID      string          `json:"requestId"`
	ReleaseGroup   string          `json:"releaseGroup"`
	Kind           controlrev.Kind `json:"kind"`
	VersionID      string          `json:"versionId"`
	Watermark      uint64          `json:"watermark"`
	Actor          string          `json:"actor"`
	Reason         string          `json:"reason,omitempty"`
	CancelInFlight bool            `json:"cancelInFlight,omitempty"`
	RevokedAt      time.Time       `json:"revokedAt"`
	RecordedAt     time.Time       `json:"recordedAt"`
}

func revocationAuditWriter(_ store.Store) controlrev.AuditDetailWriter {
	return func(ctx context.Context, tx store.Txn, record controlrev.Record, details controlrev.AuditDetails) error {
		key := revocationAuditKey(record.ReleaseGroup, record.RequestID)
		_, err := tx.Get(ctx, key)
		switch {
		case err == nil:
			// Idempotent replay must not create a second audit fact.
			return nil
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		payload, err := json.Marshal(revocationAuditRecord{
			RequestID:      record.RequestID,
			ReleaseGroup:   record.ReleaseGroup,
			Kind:           record.Kind,
			VersionID:      record.VersionID,
			Watermark:      record.Watermark,
			Actor:          details.Actor,
			Reason:         boundedRevocationReason(details.Reason),
			CancelInFlight: record.CancelInFlight,
			RevokedAt:      record.RevokedAt,
			RecordedAt:     time.Now().UTC(),
		})
		if err != nil {
			return fmt.Errorf("admin: encode revocation audit: %w", err)
		}
		return tx.Put(ctx, store.Object{
			Key:      key,
			Revision: "1",
			Payload:  payload,
		}, "")
	}
}

// boundedRevocationReason keeps audit facts bounded for callers outside the
// Admin request validation path without producing invalid UTF-8.
func boundedRevocationReason(reason string) string {
	if len(reason) <= maxRevocationReasonBytes {
		return reason
	}
	return strings.ToValidUTF8(reason[:maxRevocationReasonBytes], "")
}

func revocationAuditKey(group, requestID string) store.Key {
	return store.Key{
		Namespace: "_system",
		Kind:      "revocation_audit",
		Name: base64.RawURLEncoding.EncodeToString([]byte(group)) + "." +
			base64.RawURLEncoding.EncodeToString([]byte(requestID)),
	}
}
