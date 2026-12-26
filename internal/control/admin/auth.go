package admin

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"net/http"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
)

func (s *Server) authorize(
	w http.ResponseWriter,
	r *http.Request,
	permission, namespace, releaseGroup string,
) (TokenGrant, bool) {
	token, grant, ok := s.authenticate(w, r)
	if !ok {
		return TokenGrant{}, false
	}
	if releaseGroup == "" && (namespace != "" || permission == adminv1.PermissionSnapshotRead) && !strings.Contains(r.Pattern, "/discovery/") && !strings.Contains(r.Pattern, "/telemetry/") {
		releaseGroup = s.localGroup()
	}
	session, _ := r.Context().Value(sessionKey{}).(browserSession)
	grant.identity = sha256.Sum256([]byte(token + "\x00" + session.id))
	grant.Permissions = maps.Clone(grant.Permissions)
	grant.Namespaces = maps.Clone(grant.Namespaces)
	grant.ReleaseGroups = maps.Clone(grant.ReleaseGroups)
	grant.action, grant.group = permission, s.localGroup()
	if !grant.Allows(permission, namespace, releaseGroup) {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied",
			Status: http.StatusForbidden,
		})
		return TokenGrant{}, false
	}
	if grant.AllowCRDSource && strings.Contains(r.Pattern, "/telemetry/") {
		denied(w)
		return TokenGrant{}, false
	}
	grant.live = func() bool {
		current, ok := s.Tokens[token]
		return ok && (session.live == nil || session.live()) && current.Subject == grant.Subject && current.AuthorizationVersion == grant.AuthorizationVersion &&
			current.AllowCRDSource == grant.AllowCRDSource && current.WriterGeneration == grant.WriterGeneration &&
			current.Allows(permission, namespace, releaseGroup) &&
			maps.Equal(current.Namespaces, grant.Namespaces) && maps.Equal(current.ReleaseGroups, grant.ReleaseGroups) &&
			maps.Equal(current.Permissions, grant.Permissions)
	}
	if grant.AllowCRDSource && !s.CurrentOperator(r.Context(), grant) {
		denied(w)
		return TokenGrant{}, false
	}
	*r = *r.WithContext(context.WithValue(r.Context(), grantKey{}, grant))
	return grant, true
}

func writeAPIError(w http.ResponseWriter, apiErr *adminv1.APIError) {
	if apiErr.Status == 0 {
		apiErr.Status = http.StatusInternalServerError
	}
	writeJSON(w, apiErr.Status, apiErr)
}

// The legacy telemetry.read action covers overview only. Export and
// historical publication must never follow from read or create.
const (
	PermissionCatalog  = "catalog.read"
	PermissionLogs     = adminv1.PermissionTelemetryLogsRead
	PermissionStats    = "telemetry.caller-keys.read"
	PermissionExport   = "telemetry.export"
	PermissionRollback = "release.rollback"
)

func (g TokenGrant) Allows(action, namespace, group string) bool {
	if strings.TrimSpace(g.Subject) == "" || !g.Permissions[action] ||
		(namespace != "" && len(g.Namespaces) > 0 && !g.Namespaces[namespace]) ||
		(group != "" && len(g.ReleaseGroups) > 0 && !g.ReleaseGroups[group]) {
		return false
	}
	if g.AllowCRDSource && !OperatorTokenGrant().Permissions[action] {
		return false
	}
	switch action {
	case adminv1.PermissionDiagnosticsExplain:
		return len(g.Namespaces) == 0 && len(g.ReleaseGroups) == 0
	case adminv1.PermissionStatusRead:
		return g.AllowCRDSource || group != "" || len(g.Namespaces)+len(g.ReleaseGroups) == 0
	}
	return true
}

func denied(w http.ResponseWriter) {
	writeAPIError(w, &adminv1.APIError{Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied", Status: http.StatusForbidden})
}

func (s *Server) localGroup() string {
	if c, ok := s.Coordinator.(*release.Coordinator); ok {
		return c.ReleaseGroup
	}
	return adminv1.DefaultReleaseGroup
}

type sessionKey struct{}
type browserSession struct {
	id   string
	live func() bool
}

// WithBrowserSession carries only a middleware-verified session into the transaction.
func WithBrowserSession(ctx context.Context, id string, live func() bool) context.Context {
	return context.WithValue(ctx, sessionKey{}, browserSession{id: id, live: live})
}

type grantKey struct{}

func requestGrant(ctx context.Context) TokenGrant {
	grant, _ := ctx.Value(grantKey{}).(TokenGrant)
	return grant
}

var errScope = &adminv1.APIError{Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied", Status: http.StatusForbidden}

func (g TokenGrant) allowsEntry(group string) bool {
	return len(g.ReleaseGroups) == 0 || g.ReleaseGroups[defaultReleaseGroup(group)]
}

func (g TokenGrant) visible(kind string, payload []byte) bool {
	if kind != "Entry" || len(g.ReleaseGroups) == 0 || len(payload) == 0 {
		return true
	}
	var entry adminv1.Entry
	return json.Unmarshal(payload, &entry) == nil && g.allowsEntry(entry.Spec.ReleaseGroup)
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (string, TokenGrant, bool) {
	w.Header().Set("Cache-Control", "no-store")
	const prefix = "Bearer "
	header := r.Header.Get("Authorization")
	if len(r.Header.Values("Authorization")) != 1 || !strings.HasPrefix(header, prefix) || strings.TrimSpace(strings.TrimPrefix(header, prefix)) == "" {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnauthorized, Message: "bearer token is required",
			Status: http.StatusUnauthorized,
		})
		return "", TokenGrant{}, false
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	grant, ok := s.Tokens[token]
	if !ok {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnauthorized, Message: "bearer token is invalid",
			Status: http.StatusUnauthorized,
		})
		return "", TokenGrant{}, false
	}
	return token, grant, true
}
