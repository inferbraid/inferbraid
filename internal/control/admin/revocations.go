package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// RevocationCreator is the authoritative revocation write boundary used by
// the Admin REST route. Implementations must be idempotent by requestId.
type RevocationCreator interface {
	RevokeWithActor(context.Context, controlrev.Request, string) (controlrev.Record, error)
}

// AttachRevocationAudit installs the Admin audit writer on a revocation
// authority. Audit facts are committed in the same transaction as revocations.
func AttachRevocationAudit(authority *controlrev.Authority, st store.Store) {
	if authority == nil || st == nil {
		return
	}
	authority.SetAuditor(revocationAuditWriter(st))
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
	namespace, ok := revocationNamespace(request.VersionID)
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
	if s.Revocations == nil {
		writeAPIError(w, unavailableError("revocation authority is not configured"))
		return
	}
	record, err := s.Revocations.RevokeWithActor(r.Context(), controlrev.Request{
		RequestID:      request.RequestID,
		ReleaseGroup:   request.ReleaseGroup,
		Kind:           kind,
		VersionID:      request.VersionID,
		CancelInFlight: request.CancelInFlight,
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

func revocationNamespace(versionID string) (string, bool) {
	namespace, _, found := strings.Cut(versionID, "/")
	return namespace, found && namespace != ""
}

type revocationAuditRecord struct {
	RequestID      string          `json:"requestId"`
	ReleaseGroup   string          `json:"releaseGroup"`
	Kind           controlrev.Kind `json:"kind"`
	VersionID      string          `json:"versionId"`
	Watermark      uint64          `json:"watermark"`
	Actor          string          `json:"actor"`
	CancelInFlight bool            `json:"cancelInFlight,omitempty"`
	RevokedAt      time.Time       `json:"revokedAt"`
	RecordedAt     time.Time       `json:"recordedAt"`
}

func revocationAuditWriter(_ store.Store) controlrev.AuditWriter {
	return func(ctx context.Context, tx store.Txn, record controlrev.Record, actor string) error {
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
			Actor:          actor,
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

func revocationAuditKey(group, requestID string) store.Key {
	return store.Key{
		Namespace: "_system",
		Kind:      "revocation_audit",
		Name: base64.RawURLEncoding.EncodeToString([]byte(group)) + "." +
			base64.RawURLEncoding.EncodeToString([]byte(requestID)),
	}
}
