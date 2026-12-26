package admin

import (
	"net/http"
	"strconv"
	"strings"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
)

type ExecutionReader interface {
	Executions(namespace, group, request, attempt string) api.ExecutionPage
}

func (s *Server) handleExecutions(w http.ResponseWriter, r *http.Request) {
	ns, group, ok := s.authorizeTelemetry(w, r, PermissionLogs)
	if !ok {
		return
	}
	q := r.URL.Query()
	id, at := q.Get("requestId"), q.Get("attemptId")
	for k, v := range q {
		if len(v) != 1 || len(v[0]) > 256 || strings.TrimSpace(v[0]) != v[0] || v[0] == "" || (k != "namespace" && k != "releaseGroup" && k != "requestId" && k != "attemptId") {
			writeAPIError(w, invalidArgumentError("invalid execution selector"))
			return
		}
	}
	if ns == "" || q.Get("releaseGroup") == "" || id == "" || at != "" && !validAttempt(id, at) {
		writeAPIError(w, invalidArgumentError("explicit scope and host request ID required"))
		return
	}
	if s.Executions == nil {
		writeAPIError(w, unavailableError("execution evidence disabled"))
		return
	}
	p := s.Executions.Executions(ns, group, id, at)
	for _, f := range p.Items {
		if f.Namespace != ns || f.ReleaseGroup != group || f.RequestID != id || at != "" && f.AttemptID != at || f.AttemptID != "" && !validAttempt(id, f.AttemptID) {
			denied(w)
			return
		}
	}
	writeJSON(w, 200, p)
}

func validAttempt(id, attempt string) bool {
	suffix, ok := strings.CutPrefix(attempt, id+"/attempt/")
	n, err := strconv.ParseUint(suffix, 10, 32)
	return ok && err == nil && n > 0 && strconv.FormatUint(n, 10) == suffix
}
