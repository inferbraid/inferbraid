package admin

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
)

var errTelemetryWindow = errors.New("from must be before to and span at most 30 days")

func (s *Server) handleTelemetryStatus(w http.ResponseWriter, r *http.Request) {
	g, ok := s.authorize(w, r, adminv1.PermissionStatusRead, "", "")
	if !ok {
		return
	}
	if !g.Allows(adminv1.PermissionTelemetryRead, "", "") {
		denied(w)
		return
	}
	if s.TelemetryStore == nil {
		writeJSON(w, http.StatusOK, telemetry.Status{Enabled: false, Reason: "telemetry_disabled"})
		return
	}
	status := s.TelemetryStore.Status()
	if status.Driver != "sqlite" && status.Driver != "postgres" {
		status.Driver = ""
	}
	status.Reason = ""
	if !status.Enabled {
		status.Reason = "telemetry_disabled"
	}
	writeJSON(w, http.StatusOK, status)
}

// authorizeTelemetry applies the namespace and releaseGroup grant scopes. A
// scoped token must name an authorized namespace and releaseGroup explicitly;
// otherwise the SQL WHERE clause would widen the authorized identity scope.
func (s *Server) authorizeTelemetry(w http.ResponseWriter, r *http.Request, action string) (namespace, releaseGroup string, allowed bool) {
	namespace = strings.TrimSpace(r.URL.Query().Get("namespace"))
	releaseGroup = strings.TrimSpace(r.URL.Query().Get("releaseGroup"))
	grant, ok := s.authorize(w, r, action, namespace, releaseGroup)
	if !ok {
		return "", "", false
	}
	if namespace == "" && len(grant.Namespaces) > 0 {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorForbidden, Message: "namespace is required for a scoped token",
			Status: http.StatusForbidden,
		})
		return "", "", false
	}
	if releaseGroup == "" && len(grant.ReleaseGroups) > 0 && !grant.ReleaseGroups[adminv1.DefaultReleaseGroup] {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied",
			Status: http.StatusForbidden,
		})
		return "", "", false
	}
	if releaseGroup == "" && len(grant.ReleaseGroups) > 0 {
		releaseGroup = adminv1.DefaultReleaseGroup
	}
	return namespace, releaseGroup, true
}

func (s *Server) handleTelemetryOverview(w http.ResponseWriter, r *http.Request) {
	namespace, releaseGroup, ok := s.authorizeTelemetry(w, r, adminv1.PermissionTelemetryRead)
	if !ok {
		return
	}
	if s.TelemetryStore == nil {
		writeAPIError(w, unavailableError("built-in telemetry is not enabled"))
		return
	}
	from, to, err := telemetryWindow(r)
	if err != nil {
		writeAPIError(w, invalidArgumentError(err.Error()))
		return
	}
	result, err := s.TelemetryStore.QueryOverview(r.Context(), telemetry.OverviewQuery{
		From: from, To: to, Namespace: namespace, ReleaseGroup: releaseGroup,
	})
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleTelemetryLogs(w http.ResponseWriter, r *http.Request) {
	namespace, releaseGroup, ok := s.authorizeTelemetry(w, r, PermissionLogs)
	if !ok {
		return
	}
	if s.TelemetryStore == nil {
		writeAPIError(w, unavailableError("built-in telemetry is not enabled"))
		return
	}
	if r.URL.Query().Has("requestId") && (namespace == "" || strings.TrimSpace(r.URL.Query().Get("releaseGroup")) == "") {
		writeAPIError(w, invalidArgumentError("explicit request scope required"))
		return
	}
	from, to, err := telemetryWindow(r)
	if err != nil {
		writeAPIError(w, invalidArgumentError(err.Error()))
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			writeAPIError(w, invalidArgumentError("limit must be a positive integer"))
			return
		}
		if parsed > 200 {
			parsed = 200
		}
		limit = parsed
	}
	cursor := int64(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("cursor")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			writeAPIError(w, invalidArgumentError("cursor must be a non-negative integer"))
			return
		}
		cursor = parsed
	}
	page, err := s.TelemetryStore.QueryLogs(r.Context(), telemetry.LogFilter{
		From:         from,
		To:           to,
		Namespace:    namespace,
		RouteKey:     strings.TrimSpace(r.URL.Query().Get("routeKey")),
		PoolID:       strings.TrimSpace(r.URL.Query().Get("poolId")),
		Subject:      strings.TrimSpace(r.URL.Query().Get("subject")),
		OperationID:  strings.TrimSpace(r.URL.Query().Get("operationId")),
		StatusClass:  strings.TrimSpace(r.URL.Query().Get("statusClass")),
		RequestID:    strings.TrimSpace(r.URL.Query().Get("requestId")),
		ReleaseGroup: releaseGroup,
		Limit:        limit,
		Cursor:       cursor,
	})
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("requestId"))
	for _, row := range page.Items {
		if namespace != "" && row.Namespace != namespace || releaseGroup != "" && row.ReleaseGroup != releaseGroup || id != "" && row.RequestID != id {
			denied(w)
			return
		}
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleTelemetryCallerKeyStats(w http.ResponseWriter, r *http.Request) {
	namespace, releaseGroup, ok := s.authorizeTelemetry(w, r, PermissionStats)
	if !ok {
		return
	}
	if s.TelemetryStore == nil {
		writeAPIError(w, unavailableError("built-in telemetry is not enabled"))
		return
	}
	window := strings.TrimSpace(r.URL.Query().Get("window"))
	switch window {
	case "", "24h", "7d", "30d":
	default:
		writeAPIError(w, invalidArgumentError("window must be one of 24h, 7d, 30d"))
		return
	}
	result, err := s.TelemetryStore.QueryCallerKeyStats(r.Context(), telemetry.CallerKeyStatsQuery{
		Namespace: namespace, ReleaseGroup: releaseGroup, Window: window,
	})
	if errors.Is(err, telemetry.ErrUnsupportedCallerKeyStatsWindow) {
		writeAPIError(w, invalidArgumentError("window must be one of 24h, 7d, 30d"))
		return
	}
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	items := make([]adminv1.TelemetryCallerKeyStat, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, adminv1.TelemetryCallerKeyStat{
			Subject: item.Subject, Requests: item.Requests, Errors: item.Errors,
			TotalTokens: item.TotalTokens, LastSeenAt: item.LastSeenAt,
		})
	}
	writeJSON(w, http.StatusOK, adminv1.TelemetryCallerKeyStats{Window: result.Window, Items: items})
}

//nolint:gocritic // unnamedResult: window bounds and validation error are a fixed triple.
func telemetryWindow(r *http.Request) (time.Time, time.Time, error) {
	now := time.Now().UTC()
	to := now
	from := now.Add(-24 * time.Hour)
	if raw := strings.TrimSpace(r.URL.Query().Get("to")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		to = parsed.UTC()
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("from")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		from = parsed.UTC()
	}
	if !from.Before(to) || to.Sub(from) > 30*24*time.Hour {
		return time.Time{}, time.Time{}, errTelemetryWindow
	}
	return from, to, nil
}
