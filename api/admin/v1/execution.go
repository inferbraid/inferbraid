package adminv1

// ExecutionPage is returned by GET /admin/v1/telemetry/executions.
// namespace, releaseGroup and requestId are required. attemptId is an optional exact filter.
// Errors use unauthorized, forbidden, invalid_argument and unavailable. Empty evidence is 200.
type ExecutionPage struct {
	Items         []ExecutionFact `json:"items"`
	SourceVersion string          `json:"sourceVersion"`
	AsOf          int64           `json:"asOfUnixMs"`
	RetentionMs   int64           `json:"retentionMs"`
	Watermark     *int64          `json:"watermarkUnixMs"`
	Dropped       *uint64         `json:"dropped"`
	Truncated     bool            `json:"truncated"`
	Reason        string          `json:"reason,omitempty"`
}
type ExecutionFact struct {
	Namespace                string `json:"namespace,omitempty"`
	ReleaseGroup             string `json:"releaseGroup,omitempty"`
	RequestID                string `json:"requestId,omitempty"`
	AttemptID                string `json:"attemptId,omitempty"`
	InstanceID               string `json:"instanceId,omitempty"`
	SessionGeneration        string `json:"sessionGeneration,omitempty"`
	Revision                 string `json:"revision,omitempty"`
	Digest                   string `json:"digest,omitempty"`
	MountID                  string `json:"mountId,omitempty"`
	Stage                    string `json:"stage,omitempty"`
	Implementation           string `json:"implementation,omitempty"`
	ImplementationID         string `json:"implementationId,omitempty"`
	Version                  string `json:"version,omitempty"`
	Carrier                  string `json:"carrier,omitempty"`
	FailureKind              string `json:"failureKind,omitempty"`
	EventType                string `json:"eventType,omitempty"`
	Phase                    string `json:"phase,omitempty"`
	Result                   string `json:"result,omitempty"`
	PoolID                   string `json:"poolId,omitempty"`
	EndpointID               string `json:"endpointId,omitempty"`
	Receiver                 string `json:"receiver,omitempty"`
	ReceiverImplementationID string `json:"receiverImplementationId,omitempty"`
	Observed                 int64  `json:"observedUnixMs"`
	DurationUs               *int64 `json:"durationUs"`
}

// PluginImpact is returned by GET .../plugins/{name}/versions/{ver}/impact?releaseGroup=...
// The local draft is compared with the active release. Hidden dependencies return forbidden.
// DELETE of a referenced version returns conflict.
type PluginImpact struct {
	Baseline string        `json:"baseline,omitempty"`
	InUse    bool          `json:"inUse"`
	Items    []MountImpact `json:"items"`
}
type MountImpact struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Path    string `json:"path"`
	Change  string `json:"change"` // added, removed, reordered, permissions, unchanged, unknown
}

// Catalog fields schemaStatus (approved, missing, invalid, unapproved) and
// sensitivePolicy (deny or unknown) are additive. Only approved schemas are writable.
