// Package admin implements the control-plane Admin HTTP API skeleton.
package admin

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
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
	Coordinator any
	// RequiredAdmissionCapability filters legacy member projections in split mode.
	RequiredAdmissionCapability string
	// LiveAdmissions verifies the snapshot against local runtime evidence.
	LiveAdmissions      func(release.Snapshot) bool
	Compiler            DeclarationCompiler
	DeclarationVersions DeclarationVersionReader
	HostCapabilities    map[string]string
	StrictEntryAuth     bool
	Credentials         CredentialService
	// CredentialVersions opens immutable credential versions for diagnostics probes.
	CredentialVersions CredentialVersionOpener
	// ProbeHTTP is the host-controlled outbound client used by probe-upstream.
	ProbeHTTP        *transport.HTTPClient
	Executions       ExecutionReader
	TelemetryStore   telemetry.Store
	ReleaseSubmitter ReleaseSubmitter
	// AppliedPlan and Explainer are optional I-03 diagnostics hooks.
	AppliedPlan AppliedPlanProvider
	Explainer   Explainer
	// ExplainUnavailableReason is reported when this deployment cannot supply
	// the local applied runtime needed by Explain.
	ExplainUnavailableReason string
	// Withdrawals is the optional R-01 withdrawal authority.
	Withdrawals WithdrawalService
	// Revocations is the authoritative revocation writer wired by PR-02.
	Revocations RevocationCreator
	// DiscoveryAuthority is the authoritative discovery state wired by PR-11/12.
	DiscoveryAuthority *discovery.Authority
	// CallerKeys is the authoritative namespace-scoped caller API key store.
	CallerKeys *callerkeys.Authority
	Tokens     map[string]TokenGrant
	Mux        *http.ServeMux
}

// New constructs an Admin server with baseline routes.
func New(st store.Store, reg *registry.Registry) *Server {
	s := &Server{
		Store:    st,
		Registry: reg,
		Compiler: compiler.NewWithRegistry(reg),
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
	s.Mux.HandleFunc("GET /admin/v1/capabilities", s.handleCapabilities)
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
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}/impact", s.handleImpact)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}", s.handleGetPlugin)
	s.Mux.HandleFunc("DELETE /admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}", s.handleDeletePlugin)
	s.Mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/credentials/{name}", s.handlePutCredential)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/credentials/{name}", s.handleGetCredential)
	s.Mux.HandleFunc("DELETE /admin/v1/namespaces/{ns}/credentials/{name}", s.handleDeleteCredential)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/caller-keys", s.handleListCallerKeys)
	s.Mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/caller-keys/{name}", s.handlePutCallerKey)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/caller-keys/{name}", s.handleGetCallerKey)
	s.Mux.HandleFunc("DELETE /admin/v1/namespaces/{ns}/caller-keys/{name}", s.handleDeleteCallerKey)
	s.Mux.HandleFunc("POST /admin/v1/releases/preview", s.handlePreview)
	s.Mux.HandleFunc("GET /admin/v1/releases", s.handleListReleases)
	s.Mux.HandleFunc("POST /admin/v1/releases", s.handleCreateRelease)
	s.Mux.HandleFunc("GET /admin/v1/release-requests", s.handleLookupRelease)
	s.Mux.HandleFunc("GET /admin/v1/release-inventory", s.handleInventory)
	s.Mux.HandleFunc("GET /admin/v1/releases/{id}", s.handleGetRelease)
	s.Mux.HandleFunc("GET /admin/v1/revocations", s.handleListRevocations)
	s.Mux.HandleFunc("POST /admin/v1/revocations", s.handleCreateRevocation)
	s.Mux.HandleFunc("GET /admin/v1/namespaces/{ns}/discovery/bindings", func(w http.ResponseWriter, r *http.Request) {
		s.discoveryHandlers().HandleListBindings(w, r)
	})
	s.Mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/writer", func(w http.ResponseWriter, r *http.Request) {
		s.discoveryHandlers().HandleSetWriter(w, r)
	})
	s.Mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/endpoints", func(w http.ResponseWriter, r *http.Request) {
		s.discoveryHandlers().HandleReplaceEndpoints(w, r)
	})
	s.Mux.HandleFunc("POST /admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/observations", func(w http.ResponseWriter, r *http.Request) {
		s.discoveryHandlers().HandleClaimObservation(w, r)
	})
	s.Mux.HandleFunc("POST /admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/observations/ack", func(w http.ResponseWriter, r *http.Request) {
		s.discoveryHandlers().HandleAcknowledgeObservation(w, r)
	})
	s.Mux.HandleFunc("POST /admin/v1/withdrawals", s.handleCreateWithdrawal)
	s.Mux.HandleFunc("GET /admin/v1/withdrawals/{id}", s.handleGetWithdrawal)
	s.Mux.HandleFunc("PUT /admin/v1/withdrawals/{id}/ingress-confirmation", s.handleConfirmIngress)
	s.Mux.HandleFunc("PUT /admin/v1/withdrawals/{id}/termination-confirmation", s.handleConfirmTermination)
	s.Mux.HandleFunc("POST /admin/v1/diagnostics/explain", s.handleExplain)
	s.Mux.HandleFunc("POST /admin/v1/namespaces/{ns}/diagnostics/probe-upstream", s.handleProbeUpstream)
	s.Mux.HandleFunc("GET /admin/v1/telemetry/executions", s.handleExecutions)
	s.Mux.HandleFunc("GET /admin/v1/telemetry/status", s.handleTelemetryStatus)
	s.Mux.HandleFunc("GET /admin/v1/telemetry/overview", s.handleTelemetryOverview)
	s.Mux.HandleFunc("GET /admin/v1/telemetry/logs", s.handleTelemetryLogs)
	s.Mux.HandleFunc("GET /admin/v1/telemetry/caller-keys/stats", s.handleTelemetryCallerKeyStats)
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

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		if _, ok := s.authorize(w, r, PermissionCatalog, "", ""); !ok {
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"version": version.String(),
		"store":   storeName(s.Store),
	})
}

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		if _, ok := s.authorize(w, r, PermissionCatalog, "", ""); !ok {
			return
		}
	}
	type item struct {
		Name             string          `json:"name"`
		Version          string          `json:"version"`
		Category         string          `json:"category"`
		Runtime          string          `json:"runtime"`
		Key              string          `json:"key"`
		Stages           []string        `json:"stages,omitempty"`
		Publishable      bool            `json:"publishable"`
		State            string          `json:"state,omitempty"`
		DisplayName      string          `json:"displayName,omitempty"`
		Description      string          `json:"description,omitempty"`
		Note             string          `json:"note,omitempty"`
		SchemaStatus     string          `json:"schemaStatus"`
		SensitivePolicy  string          `json:"sensitivePolicy"`
		ConfigSchema     json.RawMessage `json:"configSchema,omitempty"`
		ImplementationID string          `json:"implementationId,omitempty"`
		CarrierProtocol  string          `json:"carrierProtocol,omitempty"`
	}
	catalog := compiler.NewWithRegistry(s.Registry).Catalog()
	byKey := make(map[string]compiler.CapabilityEntry, len(catalog.Plugins))
	for _, entry := range catalog.Plugins {
		key := entry.Name + "@" + entry.Version
		if entry.Carrier == "builtin" {
			key = entry.Name + "@builtin"
		}
		byKey[key] = entry
	}
	out := make([]item, 0)
	if s.Registry != nil {
		for _, m := range s.Registry.List() {
			stages := append([]string(nil), m.Stages...)
			state := compiler.CapabilityRegistered
			publishable := false
			note := ""
			if entry, ok := byKey[m.Key()]; ok && entry.Carrier == string(m.Runtime) {
				if len(entry.Stages) != 0 {
					stages = append([]string(nil), entry.Stages...)
				}
				state = entry.State
				publishable = entry.Publishable
				note = entry.Note
			} else if string(m.Category) == "upstream_executor" {
				note = "Host-managed upstream executor selected automatically by execution plan"
			}
			displayName := ""
			description := ""
			if m.Labels != nil {
				displayName = m.Labels["displayName"]
				description = m.Labels["description"]
			}
			var configSchema json.RawMessage
			status, policy := schemaPolicy(m.Key(), m.ConfigSchema)
			if status == "invalid" {
				slog.Warn("admin: invalid plugin config schema, omitting field", "pluginKey", m.Key(), "reason", "invalid schema")
			}
			if status == "approved" {
				configSchema = json.RawMessage(m.ConfigSchema)
			}
			out = append(out, item{SchemaStatus: status, SensitivePolicy: policy,
				Name:             m.Name,
				Version:          m.Version,
				Category:         string(m.Category),
				Runtime:          string(m.Runtime),
				Key:              m.Key(),
				Stages:           stages,
				Publishable:      publishable,
				State:            state,
				DisplayName:      displayName,
				Description:      description,
				Note:             note,
				ConfigSchema:     configSchema,
				ImplementationID: m.ImplementationID,
				CarrierProtocol:  m.CarrierVersion,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"plugins": out})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		if _, ok := s.authorize(w, r, adminv1.PermissionStatusRead, "", ""); !ok {
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":   version.String(),
		"store":     storeName(s.Store),
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"note":      "foundation skeleton: publish/sync state machines are under active development",
	})
}

func (s *Server) handleReleaseGroupStatus(w http.ResponseWriter, r *http.Request) {
	grant, ok := s.authorize(w, r, adminv1.PermissionStatusRead, "", r.PathValue("group"))
	if !ok {
		return
	}
	if s.Coordinator == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "coordinator_unconfigured"})
		return
	}
	group := r.PathValue("group")
	if grant.AllowCRDSource {
		if group != s.localGroup() {
			denied(w)
			return
		}
		s.ServeWriterStatus(w, r)
		return
	}
	reader, ok := s.Coordinator.(ReleaseCoordinatorSnapshot)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "release_group_not_found"})
		return
	}
	snap, err := groupSnapshot(r.Context(), reader)
	snap = AdmissionView(snap, s.RequiredAdmissionCapability)
	if err != nil {
		writeAPIError(w, unavailableError("release status unavailable"))
		return
	}
	if group == "" || snap.ReleaseGroup != group {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "release_group_not_found"})
		return
	}
	if snap.Error != "" {
		writeAPIError(w, unavailableError("release status unavailable"))
		return
	}
	out := map[string]any{
		"releaseGroup": group, "committedRevision": snap.CommittedRevision,
		"committedPlanDigest": snap.CommittedPlanDigest, "revocationWatermark": snap.RevocationWatermark,
		"memberSummary": GroupProgress(snap),
		"releases":      map[string]any{}, "commitRecords": []any{}, "planReferences": map[string]any{},
	}
	if converged, known := s.groupConvergence(snap); known {
		out["converged"] = converged
	}
	writeJSON(w, http.StatusOK, out)
}

func allPermissions() map[string]bool {
	return map[string]bool{
		PermissionCatalog:                    true,
		PermissionLogs:                       true,
		PermissionStats:                      true,
		PermissionExport:                     true,
		PermissionRollback:                   true,
		adminv1.PermissionCredentialWrite:    true,
		adminv1.PermissionCredentialRead:     true,
		adminv1.PermissionCredentialDelete:   true,
		adminv1.PermissionCallerKeyWrite:     true,
		adminv1.PermissionCallerKeyRead:      true,
		adminv1.PermissionCallerKeyDelete:    true,
		adminv1.PermissionPluginWrite:        true,
		adminv1.PermissionPluginRead:         true,
		adminv1.PermissionPluginDelete:       true,
		adminv1.PermissionPoolWrite:          true,
		adminv1.PermissionPoolRead:           true,
		adminv1.PermissionPoolDelete:         true,
		adminv1.PermissionDiscoveryRead:      true,
		adminv1.PermissionDiscoveryWrite:     true,
		adminv1.PermissionObservationClaim:   true,
		adminv1.PermissionEntryWrite:         true,
		adminv1.PermissionEntryRead:          true,
		adminv1.PermissionEntryDelete:        true,
		adminv1.PermissionRouteWrite:         true,
		adminv1.PermissionRouteRead:          true,
		adminv1.PermissionRouteDelete:        true,
		adminv1.PermissionReleasePreview:     true,
		adminv1.PermissionReleaseCreate:      true,
		adminv1.PermissionReleaseRead:        true,
		adminv1.PermissionRevocationCreate:   true,
		adminv1.PermissionWithdrawalCreate:   true,
		adminv1.PermissionWithdrawalRead:     true,
		adminv1.PermissionWithdrawalConfirm:  true,
		adminv1.PermissionStatusRead:         true,
		adminv1.PermissionSnapshotRead:       true,
		adminv1.PermissionDiagnosticsExplain: true,
		adminv1.PermissionDiagnosticsProbe:   true,
		adminv1.PermissionRevocationRead:     true,
		adminv1.PermissionTelemetryRead:      true,
	}
}

func storeName(st store.Store) string {
	if st == nil {
		return ""
	}
	return st.Name()
}

// discoveryHandlers adapts the shared discovery HTTP boundary to this Admin
// server's authoritative state and bearer-token grants. It is built per
// request so late wiring of DiscoveryAuthority is honoured.
func (s *Server) discoveryHandlers() *discovery.AdminHandlers {
	return &discovery.AdminHandlers{
		Authority: s.DiscoveryAuthority,
		Store:     s.Store,
		Authorize: s.authorizeDiscovery,
	}
}

func (s *Server) authorizeDiscovery(w http.ResponseWriter, r *http.Request, permission, namespace string) (discovery.AdminGrant, bool) {
	grant, ok := s.authorize(w, r, permission, namespace, "")
	if !ok {
		return discovery.AdminGrant{}, false
	}
	if s.DiscoveryAuthority == nil {
		writeAPIError(w, unavailableError("discovery authority is not configured"))
		return discovery.AdminGrant{}, false
	}
	return discovery.AdminGrant{
		Subject: grant.Subject, ReleaseGroups: grant.ReleaseGroups, Guard: grant.guardBinding,
		CanAdoptLegacyWriter: len(grant.Namespaces) == 0 && len(grant.ReleaseGroups) == 0,
	}, true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
