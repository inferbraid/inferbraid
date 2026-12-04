// Package admin implements the control-plane Admin HTTP API skeleton.
package admin

import (
	"encoding/json"
	"net/http"
	"reflect"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/internal/version"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Server is the Admin HTTP surface.
type Server struct {
	Store    store.Store
	Registry *registry.Registry
	// Coordinator is retained for foundation wiring compatibility. C-02 should
	// replace it with a narrow status interface during I-01 integration.
	Coordinator         any
	Compiler            DeclarationCompiler
	DeclarationVersions DeclarationVersionReader
	HostCapabilities    map[string]string
	Credentials         CredentialService
	ReleaseSubmitter    ReleaseSubmitter
	// AppliedPlan and Explainer are optional I-03 diagnostics hooks.
	AppliedPlan AppliedPlanProvider
	Explainer   Explainer
	// Withdrawals is the optional R-01 withdrawal authority.
	Withdrawals WithdrawalService
	Tokens      map[string]TokenGrant
	Mux         *http.ServeMux
}

// New constructs an Admin server with baseline routes.
func New(st store.Store, reg *registry.Registry) *Server {
	s := &Server{
		Store:    st,
		Registry: reg,
		Compiler: compiler.New(),
		Tokens: map[string]TokenGrant{
			"test-token": {
				Subject:     "test-user",
				Permissions: allPermissions(),
			},
		},
		Mux: http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.Mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.Mux.HandleFunc("GET /readyz", s.handleReadyz)
	s.Mux.HandleFunc("GET /admin/v1/version", s.handleVersion)
	s.Mux.HandleFunc("GET /admin/v1/plugins", s.handlePlugins)
	s.Mux.HandleFunc("GET /admin/v1/status", s.handleStatus)
	s.Mux.HandleFunc("GET /admin/v1/snapshot", s.handleSnapshot)
	s.Mux.HandleFunc("GET /admin/v1/release-groups/{group}/status", s.handleReleaseGroupStatus)
	s.Mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/entries/{id}", s.handlePutEntry)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/entries/{id}", s.handleGetEntry)
	s.Mux.HandleFunc("DELETE /admin/v1/namespaces/{ns}/entries/{id}", s.handleDeleteEntry)
	s.Mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/entries/{id}/routes/{key}", s.handlePutRoute)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/entries/{id}/routes/{key}", s.handleGetRoute)
	s.Mux.HandleFunc("DELETE /admin/v1/namespaces/{ns}/entries/{id}/routes/{key}", s.handleDeleteRoute)
	s.Mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/pools/{name}", s.handlePutPool)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/pools/{name}", s.handleGetPool)
	s.Mux.HandleFunc("DELETE /admin/v1/namespaces/{ns}/pools/{name}", s.handleDeletePool)
	s.Mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}", s.handlePutPlugin)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}", s.handleGetPlugin)
	s.Mux.HandleFunc("DELETE /admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}", s.handleDeletePlugin)
	s.Mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/credentials/{name}", s.handlePutCredential)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/credentials/{name}", s.handleGetCredential)
	s.Mux.HandleFunc("DELETE /admin/v1/namespaces/{ns}/credentials/{name}", s.handleDeleteCredential)
	s.Mux.HandleFunc("POST /admin/v1/releases/preview", s.handlePreview)
	s.Mux.HandleFunc("POST /admin/v1/releases", s.handleCreateRelease)
	s.Mux.HandleFunc("GET /admin/v1/releases/{id}", s.handleGetRelease)
	s.Mux.HandleFunc("POST /admin/v1/withdrawals", s.handleCreateWithdrawal)
	s.Mux.HandleFunc("GET /admin/v1/withdrawals/{id}", s.handleGetWithdrawal)
	s.Mux.HandleFunc("PUT /admin/v1/withdrawals/{id}/ingress-confirmation", s.handleConfirmIngress)
	s.Mux.HandleFunc("PUT /admin/v1/withdrawals/{id}/termination-confirmation", s.handleConfirmTermination)
	s.Mux.HandleFunc("POST /admin/v1/diagnostics/explain", s.handleExplain)
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	return s.Mux
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	if s.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready", "reason": "store_missing"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"version": version.String(),
		"store":   storeName(s.Store),
	})
}

func (s *Server) handlePlugins(w http.ResponseWriter, _ *http.Request) {
	type item struct {
		Name     string `json:"name"`
		Version  string `json:"version"`
		Category string `json:"category"`
		Runtime  string `json:"runtime"`
		Key      string `json:"key"`
	}
	out := make([]item, 0)
	if s.Registry != nil {
		for _, m := range s.Registry.List() {
			out = append(out, item{
				Name:     m.Name,
				Version:  m.Version,
				Category: string(m.Category),
				Runtime:  string(m.Runtime),
				Key:      m.Key(),
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"plugins": out})
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version":   version.String(),
		"store":     storeName(s.Store),
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"note":      "foundation skeleton: publish/sync state machines are under active development",
	})
}

func (s *Server) handleReleaseGroupStatus(w http.ResponseWriter, r *http.Request) {
	if s.Coordinator == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "coordinator_unconfigured"})
		return
	}
	group := r.PathValue("group")
	value := reflect.ValueOf(s.Coordinator)
	if value.Kind() == reflect.Pointer {
		value = value.Elem()
	}
	field := value.FieldByName("ReleaseGroup")
	if group == "" || !field.IsValid() || field.Kind() != reflect.String || group != field.String() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "release_group_not_found"})
		return
	}
	method := reflect.ValueOf(s.Coordinator).MethodByName("Snapshot")
	if !method.IsValid() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "coordinator_status_unavailable"})
		return
	}
	results := method.Call(nil)
	if len(results) != 1 {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "coordinator_status_invalid"})
		return
	}
	writeJSON(w, http.StatusOK, results[0].Interface())
}

func allPermissions() map[string]bool {
	return map[string]bool{
		adminv1.PermissionCredentialWrite:    true,
		adminv1.PermissionCredentialRead:     true,
		adminv1.PermissionCredentialDelete:   true,
		adminv1.PermissionPluginWrite:        true,
		adminv1.PermissionPluginRead:         true,
		adminv1.PermissionPluginDelete:       true,
		adminv1.PermissionPoolWrite:          true,
		adminv1.PermissionPoolRead:           true,
		adminv1.PermissionPoolDelete:         true,
		adminv1.PermissionEntryWrite:         true,
		adminv1.PermissionEntryRead:          true,
		adminv1.PermissionEntryDelete:        true,
		adminv1.PermissionRouteWrite:         true,
		adminv1.PermissionRouteRead:          true,
		adminv1.PermissionRouteDelete:        true,
		adminv1.PermissionReleasePreview:     true,
		adminv1.PermissionReleaseCreate:      true,
		adminv1.PermissionReleaseRead:        true,
		adminv1.PermissionWithdrawalCreate:   true,
		adminv1.PermissionWithdrawalRead:     true,
		adminv1.PermissionWithdrawalConfirm:  true,
		adminv1.PermissionStatusRead:         true,
		adminv1.PermissionSnapshotRead:       true,
		adminv1.PermissionDiagnosticsExplain: true,
	}
}

func storeName(st store.Store) string {
	if st == nil {
		return ""
	}
	return st.Name()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
