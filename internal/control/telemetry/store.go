package telemetry

import (
	"context"
	"time"
)

// RequestLogRow is one redacted completed-request fact for durable storage.
type RequestLogRow struct {
	ID                int64           `json:"id"`
	TSUnixMs          int64           `json:"tsUnixMs"`
	RequestID         string          `json:"requestId"`
	ReleaseGroup      string          `json:"releaseGroup,omitempty"`
	InstanceID        string          `json:"instanceId,omitempty"`
	Namespace         string          `json:"namespace,omitempty"`
	EntryID           string          `json:"entryId,omitempty"`
	RouteKey          string          `json:"routeKey,omitempty"`
	OperationID       string          `json:"operationId,omitempty"`
	PoolID            string          `json:"poolId,omitempty"`
	EndpointID        string          `json:"endpointId,omitempty"`
	Subject           string          `json:"subject,omitempty"`
	Listener          string          `json:"listener,omitempty"`
	StatusCode        int             `json:"statusCode,omitempty"`
	Result            string          `json:"result,omitempty"`
	FailureKind       string          `json:"failureKind,omitempty"`
	Attempts          int             `json:"attempts,omitempty"`
	AttemptFailures   string          `json:"attemptFailures,omitempty"`
	AttemptsSummary   AttemptsSummary `json:"attemptsSummary"`
	Stream            bool            `json:"stream,omitempty"`
	DurationMs        int64           `json:"durationMs,omitempty"`
	TTFTMs            int64           `json:"ttftMs,omitempty"`
	UsageAvailability string          `json:"usageAvailability,omitempty"`
	UsageSemantics    string          `json:"usageSemantics,omitempty"`
	InputTokens       *int64          `json:"inputTokens,omitempty"`
	OutputTokens      *int64          `json:"outputTokens,omitempty"`
	TotalTokens       *int64          `json:"totalTokens,omitempty"`
}

// AttemptsSummary is the bounded failure count and classification of one
// completed request. It never carries raw errors, URLs, or headers.
type AttemptsSummary struct {
	FailureCount int      `json:"failureCount"`
	FailureKinds []string `json:"failureKinds,omitempty"`
}

// LogFilter selects request log pages.
type LogFilter struct {
	From         time.Time
	To           time.Time
	Namespace    string
	RouteKey     string
	PoolID       string
	Subject      string
	OperationID  string
	StatusClass  string
	RequestID    string
	ReleaseGroup string
	Limit        int
	Cursor       int64
}

// LogPage is a paginated log query result.
type LogPage struct {
	Items      []RequestLogRow `json:"items"`
	NextCursor int64           `json:"nextCursor,omitempty"`
}

// OverviewQuery selects dashboard aggregates.
type OverviewQuery struct {
	From         time.Time
	To           time.Time
	Namespace    string
	ReleaseGroup string
}

// OverviewResult is a redacted dashboard summary.
type OverviewResult struct {
	Summary     OverviewSummary    `json:"summary"`
	Latency     *OverviewLatency   `json:"latency,omitempty"`
	Timeseries  []TimeseriesPoint  `json:"timeseries"`
	TopModels   []OverviewTopEntry `json:"topModels"`
	TopSubjects []OverviewTopEntry `json:"topSubjects"`
	TopPools    []OverviewTopEntry `json:"topPools"`
}

// OverviewSummary holds aggregate counters for the selected window.
type OverviewSummary struct {
	TotalRequests      int64 `json:"totalRequests"`
	SuccessRequests    int64 `json:"successRequests"`
	Error4xx           int64 `json:"error4xx"`
	Error5xx           int64 `json:"error5xx"`
	InputTokens        int64 `json:"inputTokens"`
	OutputTokens       int64 `json:"outputTokens"`
	TotalTokens        int64 `json:"totalTokens"`
	ReportedUsageCount int64 `json:"reportedUsageCount"`
	MissingUsageCount  int64 `json:"missingUsageCount"`
	AvgLatencyMs       int64 `json:"avgLatencyMs"`
	AvgTtftMs          int64 `json:"avgTtftMs"`
}

// OverviewLatency reports exact percentiles for a window of at most 24 hours.
// It is omitted for longer windows so sampled values are never labelled exact.
type OverviewLatency struct {
	SampleSize   int64 `json:"sampleSize"`
	P50LatencyMs int64 `json:"p50LatencyMs"`
	P95LatencyMs int64 `json:"p95LatencyMs"`
	P50TtftMs    int64 `json:"p50TtftMs"`
	P95TtftMs    int64 `json:"p95TtftMs"`
	Exact        bool  `json:"exact"`
}

// TimeseriesPoint is one automatically bucketed aggregate.
type TimeseriesPoint struct {
	TS           int64 `json:"ts"`
	Requests     int64 `json:"requests"`
	Errors       int64 `json:"errors"`
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
	AvgLatencyMs int64 `json:"avgLatencyMs"`
	AvgTtftMs    int64 `json:"avgTtftMs"`
}

// OverviewTopEntry is one entry of a Top 10 ranking.
type OverviewTopEntry struct {
	Key          string `json:"key"`
	Requests     int64  `json:"requests"`
	Errors       int64  `json:"errors"`
	TotalTokens  int64  `json:"totalTokens"`
	AvgLatencyMs int64  `json:"avgLatencyMs"`
}

// CallerKeyStatsQuery selects per-subject aggregates over a fixed window.
// Now is optional and defaults to the current UTC time; overriding it keeps
// window boundaries testable.
type CallerKeyStatsQuery struct {
	Namespace    string
	ReleaseGroup string
	Window       string
	Now          time.Time
}

// CallerKeyStat aggregates redacted request facts for one authenticated
// subject. It is deliberately independent of the caller key authority.
type CallerKeyStat struct {
	Subject     string `json:"subject"`
	Requests    int64  `json:"requests"`
	Errors      int64  `json:"errors"`
	TotalTokens int64  `json:"totalTokens"`
	LastSeenAt  string `json:"lastSeenAt,omitempty"`
}

// CallerKeyStatsResult is the per-subject aggregate view.
type CallerKeyStatsResult struct {
	Window string          `json:"window"`
	Items  []CallerKeyStat `json:"items"`
}

// CallerKeyStatsReader is the narrow read boundary for caller key statistics.
// Implementations must only read telemetry_request_logs and must never join
// the authoritative caller key configuration.
type CallerKeyStatsReader interface {
	QueryCallerKeyStats(context.Context, CallerKeyStatsQuery) (CallerKeyStatsResult, error)
}

// Status reports whether built-in telemetry persistence is active.
type Status struct {
	Enabled bool   `json:"enabled"`
	Driver  string `json:"driver,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// Store is the narrow telemetry persistence boundary for control plane readers
// and merged-mode ingestion.
type Store interface {
	Status() Status
	InsertBatch(context.Context, []RequestLogRow) error
	QueryLogs(context.Context, LogFilter) (LogPage, error)
	QueryOverview(context.Context, OverviewQuery) (OverviewResult, error)
	CallerKeyStatsReader
	Prune(context.Context) error
	Close(context.Context) error
}
