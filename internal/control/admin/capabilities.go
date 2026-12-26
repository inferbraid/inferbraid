package admin

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
)

func enabledNames(values map[string]bool) []string {
	names := []string{}
	for key, enabled := range values {
		if enabled {
			names = append(names, key)
		}
	}
	slices.Sort(names)
	return names
}

// Capabilities describes the authenticated caller only. It does not
// authorize subsequent calls or infer runtime evidence from a catalog.
func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	_, g, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if g.AllowCRDSource || strings.TrimSpace(g.Subject) == "" {
		denied(w)
		return
	}
	now := time.Now().UTC()
	features := map[string]any{}
	ns, groups := enabledNames(g.Namespaces), enabledNames(g.ReleaseGroups)
	for action := range allPermissions() {
		group := ""
		if action == adminv1.PermissionStatusRead || action == adminv1.PermissionSnapshotRead {
			group = s.localGroup()
		}
		if !g.Allows(action, "", group) {
			continue
		}
		key := action
		filters := []string{}
		switch action {
		case adminv1.PermissionTelemetryRead:
			key = "telemetry.overview"
			filters = []string{"namespace", "releaseGroup", "from", "to"}
		case PermissionLogs:
			key = "telemetry.logs"
			filters = []string{"namespace", "releaseGroup", "from", "to", "operationId", "routeKey", "poolId", "subject", "statusClass", "requestId", "cursor", "limit"}
		case PermissionStats:
			key = "telemetry.callerKeyStats"
			filters = []string{"namespace", "releaseGroup", "window"}
		case PermissionExport:
			key = "observer.export"
		}
		f := map[string]any{
			"actions": []string{action}, "namespaces": ns, "releaseGroups": groups,
			"allNamespaces": len(g.Namespaces) == 0, "allReleaseGroups": len(g.ReleaseGroups) == 0,
			"filters": filters, "supported": true, "enabled": nil, "applied": nil, "queryable": nil,
			"sourceVersion": nil, "coverage": nil, "watermark": nil, "dropped": nil, "reason": "evidence_unavailable",
		}
		if len(filters) > 0 {
			enabled := s.TelemetryStore != nil && s.TelemetryStore.Status().Enabled
			f["enabled"], f["queryable"] = enabled, enabled
			if enabled {
				f["sourceVersion"] = "builtin/admin/v1"
			} else {
				f["reason"] = "telemetry_disabled"
			}
		}
		if action == PermissionExport {
			f["queryable"] = false
			if g.Allows(action, "", s.localGroup()) {
				grant, allowed := s.authorize(w, r, action, "", s.localGroup())
				if !allowed {
					return
				}
				s.exportEvidence(r.Context(), grant, f)
				if !grant.live() {
					denied(w)
					return
				}
			}
		}
		features[key] = f
		if action == PermissionLogs {
			x := maps.Clone(f)
			x["filters"] = []string{"namespace", "releaseGroup", "requestId", "attemptId"}
			x["enabled"], x["queryable"] = s.Executions != nil, s.Executions != nil
			x["sourceVersion"] = nil
			x["reason"] = "telemetry_disabled"
			if s.Executions != nil {
				x["sourceVersion"] = "host/attribution/v1"
				x["reason"] = "loss_unknown"
			}
			features["telemetry.executions"] = x
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"asOf": now, "expiresAt": now.Add(30 * time.Second), "features": features})
}
