package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const telemetryIngestPath = "/internal/telemetry/v1/ingest"

const (
	maxTelemetryIngestBody   = 1 << 20
	maxTelemetryIngestEvents = 500
	telemetryIngestTimeout   = 2 * time.Second
)

type telemetryIngestRequest struct {
	Facts  []api.ExecutionFact `json:"facts,omitempty"`
	Events []plugin.Event      `json:"events"`
}

func handleTelemetryIngest(
	w http.ResponseWriter,
	r *http.Request,
	store telemetry.Store,
	runtime *controlPlaneRuntime,
) {
	if store == nil {
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "telemetry_disabled",
		})
		return
	}
	identity, _, ok := runtime.authenticateRuntime(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxTelemetryIngestBody+1))
	if err != nil {
		writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	if len(body) > maxTelemetryIngestBody {
		writeAppJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
		return
	}
	var request telemetryIngestRequest
	if err := json.Unmarshal(body, &request); err != nil {
		writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}
	if len(request.Events) > maxTelemetryIngestEvents {
		writeAppJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "batch_too_large"})
		return
	}
	if len(request.Facts) > 0 {
		if runtime.evidence == nil || len(request.Facts) > 64 {
			w.WriteHeader(400)
			return
		}
		for _, f := range request.Facts {
			f.ReleaseGroup, f.InstanceID = identity.ReleaseGroup, identity.InstanceID
			if raw, _ := json.Marshal(f); len(raw) <= 8192 {
				runtime.evidence.Append(f)
			}
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	rows := telemetry.RowsFromEvents(request.Events)
	for i := range rows {
		// The mTLS identity is authoritative: a body can never widen or
		// override instanceId or releaseGroup.
		rows[i].InstanceID = identity.InstanceID
		rows[i].ReleaseGroup = identity.ReleaseGroup
	}
	if err := store.InsertBatch(r.Context(), rows); err != nil {
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ingest_failed"})
		return
	}
	writeAppJSON(w, http.StatusAccepted, map[string]any{"accepted": len(rows)})
}

// splitTelemetrySink posts bounded terminal-event batches to the control-plane
// mTLS ingest endpoint. Failures drop the batch and never delay inference.
type splitTelemetrySink struct {
	plane   *splitDataPlane
	dropped atomic.Int64
}

// DroppedCount reports records discarded by an unreachable or timed-out ingest.
func (s *splitTelemetrySink) DroppedCount() int64 { return s.dropped.Load() }

func (s *splitTelemetrySink) WriteBatch(ctx context.Context, events []plugin.Event) error {
	if s.plane == nil || len(events) == 0 {
		return nil
	}
	rows := telemetry.RowsFromEvents(events)
	if len(rows) == 0 {
		return nil
	}
	payload, err := json.Marshal(telemetryIngestRequest{Events: events})
	if err != nil {
		s.dropped.Add(int64(len(rows)))
		return err
	}
	return s.post(ctx, payload, len(rows))
}
func (s *splitTelemetrySink) post(ctx context.Context, payload []byte, count int) error {
	ingestCtx, cancel := context.WithTimeout(ctx, telemetryIngestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(
		ingestCtx,
		http.MethodPost,
		strings.TrimRight(s.plane.controlBaseURL(), "/")+telemetryIngestPath,
		bytes.NewReader(payload),
	)
	if err != nil {
		s.dropped.Add(int64(count))
		return err
	}
	s.plane.addRuntimeHeaders(request)
	client, err := s.plane.newControlHTTPClient()
	if err != nil {
		s.dropped.Add(int64(count))
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		s.dropped.Add(int64(count))
		return fmt.Errorf("telemetry ingest: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		s.dropped.Add(int64(count))
		return fmt.Errorf("telemetry ingest returned %s", response.Status)
	}
	return nil
}
