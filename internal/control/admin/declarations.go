package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

var errPreconditionMismatch = errors.New("admin: precondition mismatch")

func (s *Server) handlePutEntry(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "id")
	grant, ok := s.authorize(w, r, adminv1.PermissionEntryWrite, namespace, "")
	if !ok {
		return
	}
	var spec adminv1.EntrySpec
	if !decodeJSON(w, r, &spec) {
		return
	}
	var result adminv1.Entry
	err := s.saveDeclaration(r.Context(), store.Key{
		Namespace: namespace, Kind: "Entry", Name: name,
	}, r.Header.Get("If-Match"), grant, func(meta adminv1.ResourceMeta) ([]byte, error) {
		result = adminv1.Entry{Meta: meta, Spec: spec}
		return json.Marshal(result)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetEntry(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "id")
	if _, ok := s.authorize(w, r, adminv1.PermissionEntryRead, namespace, ""); !ok {
		return
	}
	var result adminv1.Entry
	if !s.readDeclaration(w, r, store.Key{Namespace: namespace, Kind: "Entry", Name: name}, &result) {
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeleteEntry(w http.ResponseWriter, r *http.Request) {
	s.deleteDeclaration(w, r, adminv1.PermissionEntryDelete, store.Key{
		Namespace: normalizedNamespace(r.PathValue("ns")), Kind: "Entry", Name: r.PathValue("id"),
	})
}

func (s *Server) handlePutRoute(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "key")
	grant, ok := s.authorize(w, r, adminv1.PermissionRouteWrite, namespace, "")
	if !ok {
		return
	}
	var spec adminv1.ModelRouteSpec
	if !decodeJSON(w, r, &spec) {
		return
	}
	var result adminv1.ModelRoute
	err := s.saveDeclaration(r.Context(), store.Key{
		Namespace: namespace, Kind: "ModelRoute", Name: name,
	}, r.Header.Get("If-Match"), grant, func(meta adminv1.ResourceMeta) ([]byte, error) {
		result = adminv1.ModelRoute{Meta: meta, EntryID: r.PathValue("id"), Spec: spec}
		return json.Marshal(result)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetRoute(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "key")
	if _, ok := s.authorize(w, r, adminv1.PermissionRouteRead, namespace, ""); !ok {
		return
	}
	var result adminv1.ModelRoute
	if !s.readDeclaration(w, r, store.Key{Namespace: namespace, Kind: "ModelRoute", Name: name}, &result) {
		return
	}
	if result.EntryID != r.PathValue("id") {
		writeAPIError(w, notFoundError("model route"))
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeleteRoute(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "key")
	if _, ok := s.authorize(w, r, adminv1.PermissionRouteDelete, namespace, ""); !ok {
		return
	}
	var route adminv1.ModelRoute
	key := store.Key{Namespace: namespace, Kind: "ModelRoute", Name: name}
	if !s.readDeclaration(w, r, key, &route) {
		return
	}
	if route.EntryID != r.PathValue("id") {
		writeAPIError(w, notFoundError("model route"))
		return
	}
	s.deleteAuthorizedDeclaration(w, r, key)
}

func (s *Server) handlePutPool(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	grant, ok := s.authorize(w, r, adminv1.PermissionPoolWrite, namespace, "")
	if !ok {
		return
	}
	var spec adminv1.BackendPoolSpec
	if !decodeJSON(w, r, &spec) {
		return
	}
	var result adminv1.BackendPool
	err := s.saveDeclaration(r.Context(), store.Key{
		Namespace: namespace, Kind: "BackendPool", Name: name,
	}, r.Header.Get("If-Match"), grant, func(meta adminv1.ResourceMeta) ([]byte, error) {
		result = adminv1.BackendPool{Meta: meta, Spec: spec}
		return json.Marshal(result)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetPool(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionPoolRead, namespace, ""); !ok {
		return
	}
	var result adminv1.BackendPool
	if !s.readDeclaration(w, r, store.Key{Namespace: namespace, Kind: "BackendPool", Name: name}, &result) {
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeletePool(w http.ResponseWriter, r *http.Request) {
	s.deleteDeclaration(w, r, adminv1.PermissionPoolDelete, store.Key{
		Namespace: normalizedNamespace(r.PathValue("ns")), Kind: "BackendPool", Name: r.PathValue("name"),
	})
}

func (s *Server) handlePutPlugin(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	version := r.PathValue("ver")
	grant, ok := s.authorize(w, r, adminv1.PermissionPluginWrite, namespace, "")
	if !ok {
		return
	}
	var spec adminv1.PluginVersionSpec
	if !decodeJSON(w, r, &spec) {
		return
	}
	if spec.Version != "" && spec.Version != version {
		writeAPIError(w, invalidArgumentError("body version does not match path version"))
		return
	}
	spec.Version = version
	var result adminv1.PluginVersion
	err := s.saveDeclaration(r.Context(), store.Key{
		Namespace: namespace, Kind: "PluginVersion", Name: name + "@" + version,
	}, r.Header.Get("If-Match"), grant, func(meta adminv1.ResourceMeta) ([]byte, error) {
		result = adminv1.PluginVersion{Meta: meta, Spec: spec}
		return json.Marshal(result)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetPlugin(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionPluginRead, namespace, ""); !ok {
		return
	}
	var result adminv1.PluginVersion
	if !s.readDeclaration(w, r, store.Key{
		Namespace: namespace, Kind: "PluginVersion", Name: name + "@" + r.PathValue("ver"),
	}, &result) {
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeletePlugin(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	s.deleteDeclaration(w, r, adminv1.PermissionPluginDelete, store.Key{
		Namespace: namespace, Kind: "PluginVersion", Name: name + "@" + r.PathValue("ver"),
	})
}

func (s *Server) handlePutCredential(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	grant, ok := s.authorize(w, r, adminv1.PermissionCredentialWrite, namespace, "")
	if !ok {
		return
	}
	if s.Credentials == nil {
		writeAPIError(w, unavailableError("credential service is not configured"))
		return
	}
	var input adminv1.CredentialWrite
	if !decodeJSON(w, r, &input) {
		return
	}
	source := adminv1.Source{Kind: "admin", ExternalID: grant.Subject}
	result, err := s.Credentials.PutCredential(
		contextWithSource(r.Context(), source),
		namespace,
		name,
		r.Header.Get("If-Match"),
		input,
	)
	clear(input.Material)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	result.Meta.Source = source
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetCredential(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionCredentialRead, namespace, ""); !ok {
		return
	}
	if s.Credentials == nil {
		writeAPIError(w, unavailableError("credential service is not configured"))
		return
	}
	result, err := s.Credentials.GetCredential(r.Context(), namespace, name)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeleteCredential(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionCredentialDelete, namespace, ""); !ok {
		return
	}
	if s.Credentials == nil {
		writeAPIError(w, unavailableError("credential service is not configured"))
		return
	}
	if r.Header.Get("If-Match") == "" {
		writeAPIError(w, preconditionError("If-Match is required for delete"))
		return
	}
	if err := s.Credentials.DeleteCredential(r.Context(), namespace, name, r.Header.Get("If-Match")); err != nil {
		s.writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) saveDeclaration(
	ctx context.Context,
	key store.Key,
	ifMatch string,
	grant TokenGrant,
	payload func(adminv1.ResourceMeta) ([]byte, error),
) error {
	if s.Store == nil {
		return store.ErrNotSupported
	}
	return s.Store.Txn(ctx, func(tx store.Txn) error {
		current, err := tx.Get(ctx, key)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if ifMatch != "" {
				return errPreconditionMismatch
			}
		case err != nil:
			return err
		default:
			if ifMatch == "" || ifMatch != current.Revision {
				return errPreconditionMismatch
			}
		}
		revision, err := newRevision()
		if err != nil {
			return err
		}
		meta := adminv1.ResourceMeta{
			Namespace: key.Namespace,
			Name:      declarationName(key),
			Revision:  revision,
			Source:    adminv1.Source{Kind: "admin", ExternalID: grant.Subject},
		}
		if key.Kind == "BackendPool" || key.Kind == "Entry" || key.Kind == "ModelRoute" {
			meta.UID = key.Kind + "/" + key.Namespace + "/" + declarationName(key)
		}
		data, err := payload(meta)
		if err != nil {
			return err
		}
		expected := ""
		if current.Revision != "" {
			expected = current.Revision
		}
		return tx.Put(ctx, store.Object{Key: key, Revision: revision, Payload: data}, expected)
	})
}

func (s *Server) readDeclaration(w http.ResponseWriter, r *http.Request, key store.Key, output any) bool {
	if s.Store == nil {
		writeAPIError(w, unavailableError("store is not configured"))
		return false
	}
	object, err := s.Store.Snapshot(r.Context(), key)
	if err != nil {
		s.writeStoreError(w, err)
		return false
	}
	if err := json.Unmarshal(object.Payload, output); err != nil {
		writeAPIError(w, unavailableError("stored declaration is invalid"))
		return false
	}
	return true
}

func (s *Server) deleteDeclaration(
	w http.ResponseWriter,
	r *http.Request,
	permission string,
	key store.Key,
) {
	if _, ok := s.authorize(w, r, permission, key.Namespace, ""); !ok {
		return
	}
	s.deleteAuthorizedDeclaration(w, r, key)
}

func (s *Server) deleteAuthorizedDeclaration(w http.ResponseWriter, r *http.Request, key store.Key) {
	if s.Store == nil {
		writeAPIError(w, unavailableError("store is not configured"))
		return
	}
	ifMatch := r.Header.Get("If-Match")
	if ifMatch == "" {
		writeAPIError(w, preconditionError("If-Match is required for delete"))
		return
	}
	err := s.Store.Txn(r.Context(), func(tx store.Txn) error {
		current, err := tx.Get(r.Context(), key)
		if err != nil {
			return err
		}
		if current.Revision != ifMatch {
			return errPreconditionMismatch
		}
		return tx.Delete(r.Context(), key, ifMatch)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errPreconditionMismatch), errors.Is(err, store.ErrConflict):
		writeAPIError(w, preconditionError("If-Match does not match the current revision"))
	case errors.Is(err, store.ErrNotFound):
		writeAPIError(w, notFoundError("declaration"))
	case errors.Is(err, store.ErrNotSupported):
		writeAPIError(w, unavailableError("store is not configured"))
	default:
		writeAPIError(w, unavailableError(fmt.Sprintf("declaration store failure: %v", err)))
	}
}

func (s *Server) writeServiceError(w http.ResponseWriter, err error) {
	if apiErr, ok := errors.AsType[*adminv1.APIError](err); ok {
		writeAPIError(w, apiErr)
		return
	}
	s.writeStoreError(w, err)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, output any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := decoder.Decode(output); err != nil {
		writeAPIError(w, invalidArgumentError("invalid JSON request body"))
		return false
	}
	return true
}

func namespaceAndName(r *http.Request, nameKey string) (namespace, name string) {
	return normalizedNamespace(r.PathValue("ns")), r.PathValue(nameKey)
}

func normalizedNamespace(namespace string) string {
	if namespace == "" {
		return adminv1.DefaultNamespace
	}
	return namespace
}

func declarationName(key store.Key) string {
	if key.Kind == "PluginVersion" {
		if index := strings.LastIndex(key.Name, "@"); index > 0 {
			return key.Name[:index]
		}
	}
	return key.Name
}

func newRevision() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate revision: %w", err)
	}
	return "rev-" + hex.EncodeToString(value[:]), nil
}

func invalidArgumentError(message string) *adminv1.APIError {
	return &adminv1.APIError{
		Code: adminv1.ErrorInvalidArgument, Message: message, Status: http.StatusBadRequest,
	}
}

func preconditionError(message string) *adminv1.APIError {
	return &adminv1.APIError{
		Code: adminv1.ErrorPreconditionMismatch, Message: message, Status: http.StatusPreconditionFailed,
	}
}

func notFoundError(resource string) *adminv1.APIError {
	return &adminv1.APIError{
		Code: adminv1.ErrorNotFound, Message: resource + " not found", Status: http.StatusNotFound,
	}
}

func unavailableError(message string) *adminv1.APIError {
	return &adminv1.APIError{
		Code: adminv1.ErrorUnavailable, Message: message, Status: http.StatusServiceUnavailable,
	}
}
