package admin

import (
	"errors"
	"net/http"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func (s *Server) callerKeyAuthority() *callerkeys.Authority {
	if s.CallerKeys != nil {
		return s.CallerKeys
	}
	if s.Store == nil {
		return nil
	}
	return callerkeys.NewAuthority(s.Store)
}

func (s *Server) handleListCallerKeys(w http.ResponseWriter, r *http.Request) {
	namespace := normalizedNamespace(r.PathValue("ns"))
	if _, ok := s.authorize(w, r, adminv1.PermissionCallerKeyRead, namespace, ""); !ok {
		return
	}
	auth := s.callerKeyAuthority()
	if auth == nil {
		writeAPIError(w, unavailableError("caller key store is not available"))
		return
	}
	items, err := auth.List(r.Context(), namespace)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetCallerKey(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionCallerKeyRead, namespace, ""); !ok {
		return
	}
	auth := s.callerKeyAuthority()
	if auth == nil {
		writeAPIError(w, unavailableError("caller key store is not available"))
		return
	}
	item, err := auth.Get(r.Context(), namespace, name)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handlePutCallerKey(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	grant, ok := s.authorize(w, r, adminv1.PermissionCallerKeyWrite, namespace, "")
	if !ok {
		return
	}
	auth := s.callerKeyAuthority()
	if auth == nil {
		writeAPIError(w, unavailableError("caller key store is not available"))
		return
	}
	var input adminv1.CallerKeyWrite
	if !decodeJSON(w, r, &input) {
		return
	}
	source := adminv1.Source{Kind: "admin", ExternalID: grant.Subject}
	res, err := auth.Put(r.Context(), namespace, name, input, r.Header.Get("If-Match"), source)
	if err != nil {
		switch {
		case errors.Is(err, callerkeys.ErrInvalidInput):
			writeAPIError(w, invalidArgumentError(err.Error()))
		case errors.Is(err, callerkeys.ErrPreconditionMismatch):
			writeAPIError(w, &adminv1.APIError{
				Code:    adminv1.ErrorPreconditionMismatch,
				Message: "If-Match does not match current resource revision",
				Status:  http.StatusPreconditionFailed,
			})
		default:
			s.writeStoreError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteCallerKey(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionCallerKeyDelete, namespace, ""); !ok {
		return
	}
	auth := s.callerKeyAuthority()
	if auth == nil {
		writeAPIError(w, unavailableError("caller key store is not available"))
		return
	}
	err := auth.Delete(r.Context(), namespace, name, r.Header.Get("If-Match"))
	if err != nil {
		switch {
		case errors.Is(err, callerkeys.ErrPreconditionMismatch):
			writeAPIError(w, &adminv1.APIError{
				Code:    adminv1.ErrorPreconditionMismatch,
				Message: "If-Match does not match current resource revision",
				Status:  http.StatusPreconditionFailed,
			})
		case errors.Is(err, store.ErrNotFound):
			s.writeStoreError(w, err)
		default:
			s.writeStoreError(w, err)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
