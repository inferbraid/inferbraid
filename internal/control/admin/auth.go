package admin

import (
	"net/http"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
)

func (s *Server) authorize(
	w http.ResponseWriter,
	r *http.Request,
	permission, namespace, releaseGroup string,
) (TokenGrant, bool) {
	const prefix = "Bearer "
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, prefix) || strings.TrimSpace(strings.TrimPrefix(header, prefix)) == "" {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnauthorized, Message: "bearer token is required",
			Status: http.StatusUnauthorized,
		})
		return TokenGrant{}, false
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	grant, ok := s.Tokens[token]
	if !ok {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnauthorized, Message: "bearer token is invalid",
			Status: http.StatusUnauthorized,
		})
		return TokenGrant{}, false
	}
	if !grant.Permissions[permission] ||
		(namespace != "" && len(grant.Namespaces) != 0 && !grant.Namespaces[namespace]) ||
		(releaseGroup != "" && len(grant.ReleaseGroups) != 0 && !grant.ReleaseGroups[releaseGroup]) {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied",
			Status: http.StatusForbidden,
		})
		return TokenGrant{}, false
	}
	return grant, true
}

func writeAPIError(w http.ResponseWriter, apiErr *adminv1.APIError) {
	if apiErr.Status == 0 {
		apiErr.Status = http.StatusInternalServerError
	}
	writeJSON(w, apiErr.Status, apiErr)
}
