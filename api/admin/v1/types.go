// Package adminv1 defines logical Admin API DTOs shared by REST and gRPC
// adapters. These are declarations for the control plane, not data-plane plans.
package adminv1

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

const (
	DefaultNamespace    = "default"
	DefaultReleaseGroup = "default"
)

// Permission names are stable authorization inputs for all Admin transports.
const (
	PermissionCredentialWrite    = "credentials.write"
	PermissionCredentialRead     = "credentials.read"
	PermissionCredentialDelete   = "credentials.delete"
	PermissionCallerKeyWrite     = "callerKeys.write"
	PermissionCallerKeyRead      = "callerKeys.read"
	PermissionCallerKeyDelete    = "callerKeys.delete"
	PermissionPluginWrite        = "plugins.write"
	PermissionPluginRead         = "plugins.read"
	PermissionPluginDelete       = "plugins.delete"
	PermissionPoolWrite          = "pools.write"
	PermissionPoolRead           = "pools.read"
	PermissionPoolDelete         = "pools.delete"
	PermissionDiscoveryRead      = "discovery.read"
	PermissionDiscoveryWrite     = "discovery.write"
	PermissionObservationClaim   = "observations.claim"
	PermissionEntryWrite         = "entries.write"
	PermissionEntryRead          = "entries.read"
	PermissionEntryDelete        = "entries.delete"
	PermissionRouteWrite         = "routes.write"
	PermissionRouteRead          = "routes.read"
	PermissionRouteDelete        = "routes.delete"
	PermissionReleasePreview     = "releases.preview"
	PermissionReleaseCreate      = "releases.create"
	PermissionReleaseRead        = "releases.read"
	PermissionRevocationCreate   = "revocations.create"
	PermissionWithdrawalCreate   = "withdrawals.create"
	PermissionWithdrawalRead     = "withdrawals.read"
	PermissionWithdrawalConfirm  = "withdrawals.confirm"
	PermissionStatusRead         = "status.read"
	PermissionSnapshotRead       = "snapshot.read"
	PermissionDiagnosticsExplain = "diagnostics.explain"
	PermissionDiagnosticsProbe   = "diagnostics.probe"
	PermissionRevocationRead     = "revocations.read"
	PermissionTelemetryLogsRead  = "telemetry.logs.read"
	PermissionTelemetryRead      = "telemetry.read"
)

// ResourceMeta identifies a namespaced declaration and its concurrency token.
type ResourceMeta struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
	Revision  string `json:"revision"`
	Source    Source `json:"source"`
}

// Source is server-authenticated declaration provenance.
const (
	// SourceKindAdmin is recorded for a direct Admin write. ExternalID is the
	// authenticated token subject.
	SourceKindAdmin = "admin"
	// SourceKindCRD is recorded only when the authenticated caller supplies the
	// CRD sync headers below. The request body cannot set source.
	SourceKindCRD = "crd"

	// HeaderSourceKind is X-InferBraid-Source-Kind. The only accepted value is crd.
	HeaderSourceKind = "X-InferBraid-Source-Kind"
	// HeaderSourceExternalID is the Kubernetes object UID for a CRD-sourced write.
	HeaderSourceExternalID = "X-InferBraid-Source-External-Id"
	// HeaderSourceGeneration is the Kubernetes object generation for a CRD-sourced write.
	HeaderSourceGeneration = "X-InferBraid-Source-Generation"
)

type Source struct {
	Kind       string `json:"kind"`
	ExternalID string `json:"externalId,omitempty"`
	Generation string `json:"generation,omitempty"`
}

// PluginMount is a declaration-time plugin reference. The compiler resolves
// @builtin aliases to immutable versions before producing a plan.
type PluginMount struct {
	MountID       string          `json:"mountId,omitempty"`
	Active        string          `json:"active"`
	Carrier       string          `json:"carrier,omitempty"`
	Config        json.RawMessage `json:"config,omitempty"`
	FailurePolicy string          `json:"failurePolicy,omitempty"`
	TimeoutMillis int64           `json:"timeoutMillis,omitempty"`
}

// Entry is an Admin declaration.
type Entry struct {
	Meta     ResourceMeta `json:"meta"`
	Spec     EntrySpec    `json:"spec"`
	AuthMode string       `json:"authMode,omitempty"`
}

type EntrySpec struct {
	ReleaseGroup    string        `json:"releaseGroup"`
	Listener        string        `json:"listener"`
	Host            string        `json:"host"`
	PathPrefix      string        `json:"pathPrefix"`
	MatchMode       string        `json:"matchMode"`
	SessionHeader   string        `json:"sessionHeader,omitempty"`
	Protocol        PluginMount   `json:"protocol"`
	PrimaryAuth     *PluginMount  `json:"primaryAuth,omitempty"`
	AuthPipeline    []PluginMount `json:"authPipeline,omitempty"`
	ObserverPlugins []PluginMount `json:"observerPlugins,omitempty"`
}

// ModelRoute is nested under an Entry in both REST identity and authorization.
type ModelRoute struct {
	Meta    ResourceMeta   `json:"meta"`
	EntryID string         `json:"entryId"`
	Spec    ModelRouteSpec `json:"spec"`
}

type ModelRouteSpec struct {
	Model                string        `json:"model,omitempty"`
	RouteKey             string        `json:"routeKey,omitempty"`
	OperationID          string        `json:"operationId"`
	Targets              []RouteTarget `json:"targets"`
	RequestAdmitPipeline []PluginMount `json:"requestAdmitPipeline,omitempty"`
	L1Pipeline           StagePipeline `json:"l1Pipeline"`
	RequiredCapabilities []string      `json:"requiredCapabilities,omitempty"`
}

type RouteTarget struct {
	Pool   string `json:"pool"`
	Weight int32  `json:"weight"`
}

type StagePipeline struct {
	Match        []PluginMount `json:"match,omitempty"`
	Filter       []PluginMount `json:"filter,omitempty"`
	Select       []PluginMount `json:"select,omitempty"`
	Admit        []PluginMount `json:"admit,omitempty"`
	Failover     []PluginMount `json:"failover,omitempty"`
	Score        []PluginMount `json:"score,omitempty"`
	Pick         []PluginMount `json:"pick,omitempty"`
	PostSchedule []PluginMount `json:"postSchedule,omitempty"`
}

type BackendPool struct {
	Meta ResourceMeta    `json:"meta"`
	Spec BackendPoolSpec `json:"spec"`
}

type BackendPoolSpec struct {
	Kind              string            `json:"kind"`
	Protocol          PluginMount       `json:"protocol"`
	UpstreamModel     string            `json:"upstreamModel,omitempty"`
	CredentialRef     string            `json:"credentialRef,omitempty"`
	UpstreamAuth      string            `json:"upstreamAuth,omitempty"`
	Capabilities      map[string]string `json:"capabilities,omitempty"`
	StaticEndpoints   []Endpoint        `json:"staticEndpoints,omitempty"`
	Discovery         *DiscoverySpec    `json:"discovery,omitempty"`
	MetricsCollectors []PluginMount     `json:"metricsCollectors,omitempty"`
	L2Pipeline        StagePipeline     `json:"l2Pipeline"`
}

type Endpoint struct {
	ID            string            `json:"id"`
	Generation    string            `json:"generation"`
	Address       string            `json:"address"`
	Selectable    bool              `json:"selectable"`
	ExclusionCode string            `json:"exclusionCode,omitempty"`
	Capabilities  map[string]string `json:"capabilities,omitempty"`
}

type DiscoverySpec struct {
	BindingID          string            `json:"bindingId,omitempty"`
	DefinitionRevision string            `json:"definitionRevision,omitempty"`
	MaxStalenessMillis int64             `json:"maxStalenessMillis,omitempty"`
	Source             string            `json:"source,omitempty"`
	Selector           map[string]string `json:"selector,omitempty"`
	ServiceName        string            `json:"serviceName,omitempty"`
	Port               int32             `json:"port,omitempty"`
	PortName           string            `json:"portName,omitempty"`
	Scheme             string            `json:"scheme,omitempty"`
	AddressMode        string            `json:"addressMode,omitempty"`
}

type PluginVersion struct {
	Meta ResourceMeta      `json:"meta"`
	Spec PluginVersionSpec `json:"spec"`
}

type PluginVersionSpec struct {
	Version              string            `json:"version"`
	Category             string            `json:"category"`
	Carrier              string            `json:"carrier"`
	ImplementationID     string            `json:"implementationId"`
	Stages               []string          `json:"stages"`
	RequiredCapabilities []string          `json:"requiredCapabilities,omitempty"`
	OptionalCapabilities []string          `json:"optionalCapabilities,omitempty"`
	Permissions          []string          `json:"permissions,omitempty"`
	ConfigSchemaVersion  string            `json:"configSchemaVersion,omitempty"`
	CarrierProtocol      string            `json:"carrierProtocol,omitempty"`
	Labels               map[string]string `json:"labels,omitempty"`
}

// CredentialWrite carries write-only material. It must never be returned,
// included in plans, diagnostics, or logs.
type CredentialWrite struct {
	Material []byte            `json:"material"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

type Credential struct {
	Meta     ResourceMeta        `json:"meta"`
	Versions []CredentialVersion `json:"versions"`
}

type CredentialVersion struct {
	Version string            `json:"version"`
	Status  string            `json:"status"`
	Masked  map[string]string `json:"maskedMetadata,omitempty"`
}

// CallerKey is a namespace-scoped caller API key managed independently from
// individual Entry declarations. Changes hot-sync to data planes without
// requiring a configuration release.
type CallerKey struct {
	Meta ResourceMeta  `json:"meta"`
	Spec CallerKeySpec `json:"spec"`
}

// CallerKeySpec holds non-secret caller key metadata and authorization scope.
type CallerKeySpec struct {
	Subject        string            `json:"subject"`
	Attrs          map[string]string `json:"attrs,omitempty"`
	AllowedModels  *[]string         `json:"allowedModels,omitempty"`
	AllowedEntries []string          `json:"allowedEntries,omitempty"`
	KeyPrefix      string            `json:"keyPrefix,omitempty"`
	Enabled        bool              `json:"enabled"`
	ExpiresAt      string            `json:"expiresAt,omitempty"`
	Description    string            `json:"description,omitempty"`
}

// CallerKeyWrite creates, updates, or rotates a CallerKey. Secret is optional:
// when empty on creation (or when Rotate is true), the control plane generates
// a cryptographically random key and returns it once in CallerKeyWriteResponse.
// On updates, omitted fields are preserved. Explicit null for allowedModels
// removes the model restriction; [] denies all models. Use [] for allowedEntries
// to allow every entry in the namespace, {} to clear attrs, and "" to clear
// expiresAt or description or to reset subject to the key name.
type CallerKeyWrite struct {
	Subject        string            `json:"subject,omitempty"`
	Attrs          map[string]string `json:"attrs,omitempty"`
	AllowedModels  *[]string         `json:"allowedModels,omitempty"`
	AllowedEntries []string          `json:"allowedEntries,omitempty"`
	Enabled        *bool             `json:"enabled,omitempty"`
	ExpiresAt      string            `json:"expiresAt,omitempty"`
	Description    string            `json:"description,omitempty"`
	Secret         string            `json:"secret,omitempty"`
	Rotate         bool              `json:"rotate,omitempty"`

	// Set flags let Go callers distinguish explicit zero values from omission.
	SubjectSet       bool `json:"-"`
	AllowedModelsSet bool `json:"-"`
	ExpiresAtSet     bool `json:"-"`
	DescriptionSet   bool `json:"-"`
}

// CallerKeyWriteResponse is returned on PUT /caller-keys/{name}. Secret is only
// populated when a new secret was generated or supplied during this request.
type CallerKeyWriteResponse struct {
	CallerKey
	Secret string `json:"secret,omitempty"`
}

type PreviewRequest struct {
	RequestID    string              `json:"requestId,omitempty"`
	ReleaseGroup string              `json:"releaseGroup"`
	BaseRevision string              `json:"baseRevision"`
	Selections   []ResourceSelection `json:"selections"`
}

type ResourceSelection struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Revision  string `json:"revision"`
}

type PreviewResponse struct {
	PreviewRef string      `json:"previewRef,omitempty"`
	Plan       planv1.Plan `json:"plan"`
	Issues     []Issue     `json:"issues"`
}

// ReleaseInventory enumerates all protected mirror receipts, including retired drafts.
type ReleaseInventory struct {
	WriterGeneration uint64              `json:"writerGeneration"`
	BaseRevision     string              `json:"baseRevision"`
	Objects          []ResourceSelection `json:"objects"`
}

// InventoryReplacement accounts for every receipt omitted from the new plan.
type InventoryReplacement struct {
	WriterGeneration uint64              `json:"writerGeneration"`
	Removed          []ResourceSelection `json:"removed"`
}

type ReleaseRequest struct {
	PreviewRef   string                `json:"previewRef,omitempty"`
	Inventory    *InventoryReplacement `json:"inventory,omitempty"`
	RequestID    string                `json:"requestId"`
	ReleaseGroup string                `json:"releaseGroup"`
	BaseRevision string                `json:"baseRevision"`
	Selections   []ResourceSelection   `json:"selections"`
}

// IntentDigest identifies the exact ordered publication input independently
// of the short-lived preview reference. It conveys no authority to publish.
func (r ReleaseRequest) IntentDigest() string {
	r.PreviewRef = ""
	raw, _ := json.Marshal(r)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

type Release struct {
	ID                string                `json:"id"`
	RequestID         string                `json:"requestId"`
	ReleaseGroup      string                `json:"releaseGroup"`
	BaseRevision      string                `json:"baseRevision"`
	CandidateRevision string                `json:"candidateRevision"`
	PlanDigest        string                `json:"planDigest"`
	State             string                `json:"state"`
	Issues            []Issue               `json:"issues,omitempty"`
	Members           []ReleaseMemberStatus `json:"members,omitempty"`
	// CommittedAt, History and Selections are optional read-only projections of
	// the coordinator release ledger available on GET /admin/v1/releases/{id}.
	// The stored plan bytes are never returned.
	CommittedAt string               `json:"committedAt,omitempty"`
	History     []ReleaseStatusEvent `json:"history,omitempty"`
	Selections  []ResourceSelection  `json:"selections,omitempty"`
}

// ReleaseStatusEvent is a read-only projection of one coordinator status event.
type ReleaseStatusEvent struct {
	Status string `json:"status"`
	At     string `json:"at"`
	Reason string `json:"reason,omitempty"`
}

type ReleaseMemberStatus struct {
	InstanceID        string `json:"instanceId"`
	SessionGeneration string `json:"sessionGeneration"`
	Prepared          bool   `json:"prepared"`
	AppliedRevision   string `json:"appliedRevision,omitempty"`
}

// ReleaseHistoryItem is a release ledger summary without full plan bytes.
type ReleaseHistoryItem struct {
	ID                string              `json:"id"`
	RequestID         string              `json:"requestId,omitempty"`
	ReleaseGroup      string              `json:"releaseGroup"`
	BaseRevision      string              `json:"baseRevision"`
	CandidateRevision string              `json:"candidateRevision"`
	PlanDigest        string              `json:"planDigest"`
	State             string              `json:"state"`
	CommittedAt       string              `json:"committedAt,omitempty"`
	Selections        []ResourceSelection `json:"selections,omitempty"`
}

// ReleaseHistoryList is the paginated coordinator release ledger view.
type ReleaseHistoryList struct {
	ReleaseGroup string               `json:"releaseGroup"`
	Items        []ReleaseHistoryItem `json:"items"`
	NextCursor   string               `json:"nextCursor,omitempty"`
}

// RevocationList is the namespace-scoped revocation snapshot view.
type RevocationList struct {
	ReleaseGroup string             `json:"releaseGroup"`
	Watermark    uint64             `json:"watermark"`
	Records      []RevocationRecord `json:"records"`
}

// RevocationRecord is one revocation fact exposed by Admin read API.
type RevocationRecord struct {
	VersionID      string `json:"versionId"`
	Kind           string `json:"kind"`
	CancelInFlight bool   `json:"cancelInFlight,omitempty"`
	Watermark      uint64 `json:"watermark"`
	RevokedAt      string `json:"revokedAt"`
	// CreatedAt mirrors RevokedAt for older clients; CreatedBy is the authorized
	// subject that created the fact and Reason is its optional audit context.
	CreatedAt string `json:"createdAt,omitempty"`
	CreatedBy string `json:"createdBy,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// TelemetryCallerKeyStat is a per-subject aggregate derived only from redacted
// telemetry request logs. It never reads the caller key authority.
type TelemetryCallerKeyStat struct {
	Subject     string `json:"subject"`
	Requests    int64  `json:"requests"`
	Errors      int64  `json:"errors"`
	TotalTokens int64  `json:"totalTokens"`
	LastSeenAt  string `json:"lastSeenAt,omitempty"`
}

// TelemetryCallerKeyStats is the read-only subject aggregate view.
type TelemetryCallerKeyStats struct {
	Window string                   `json:"window"`
	Items  []TelemetryCallerKeyStat `json:"items"`
}

// ProbeUpstreamRequest probes upstream connectivity from the control plane network.
type ProbeUpstreamRequest struct {
	PoolName      string `json:"poolName,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Endpoint      string `json:"endpoint,omitempty"`
	CredentialRef string `json:"credentialRef,omitempty"`
	UpstreamAuth  string `json:"upstreamAuth,omitempty"`
	ProbePath     string `json:"probePath,omitempty"`
	TimeoutMs     int    `json:"timeoutMs,omitempty"`
	AuthHeader    string `json:"authHeader,omitempty"`
}

// ProbeUpstreamResponse reports probe outcome without echoing secrets.
type ProbeUpstreamResponse struct {
	OK          bool     `json:"ok"`
	ProbeOrigin string   `json:"probeOrigin"`
	StatusCode  int      `json:"statusCode,omitempty"`
	LatencyMs   int64    `json:"latencyMs,omitempty"`
	Models      []string `json:"models,omitempty"`
	ModelCount  int      `json:"modelCount,omitempty"`
	Truncated   bool     `json:"truncated,omitempty"`
	ErrorCode   string   `json:"errorCode,omitempty"`
	Message     string   `json:"message,omitempty"`
}

type Issue struct {
	Code      string `json:"code"`
	Resource  string `json:"resource,omitempty"`
	FieldPath string `json:"fieldPath,omitempty"`
	Stage     string `json:"stage,omitempty"`
	Message   string `json:"message"`
}

type RevocationRequest struct {
	RequestID      string `json:"requestId"`
	ReleaseGroup   string `json:"releaseGroup"`
	Kind           string `json:"kind"`
	VersionID      string `json:"versionId"`
	CancelInFlight bool   `json:"cancelInFlight,omitempty"`
	// Reason is optional bounded audit context. The actor is derived from the
	// authorized token subject, never from the request body.
	Reason string `json:"reason,omitempty"`
}

type Revocation struct {
	ID        string `json:"id"`
	Watermark string `json:"watermark"`
}

type DiscoveryBinding struct {
	Namespace        string `json:"namespace"`
	PoolUID          string `json:"poolUid"`
	BindingID        string `json:"bindingId"`
	WriterGeneration string `json:"writerGeneration"`
}

type SetWriterRequest struct {
	PoolUID            string `json:"poolUid"`
	ExpectedGeneration string `json:"expectedGeneration"`
	WriterID           string `json:"writerId"`
}

type ReplaceEndpointsRequest struct {
	PoolUID            string     `json:"poolUid"`
	WriterGeneration   string     `json:"writerGeneration"`
	InventoryVersion   string     `json:"inventoryVersion"`
	Endpoints          []Endpoint `json:"endpoints"`
	ObservationRoundID string     `json:"observationRoundId,omitempty"`
}

type EndpointInventory struct {
	BindingID        string     `json:"bindingId"`
	WriterGeneration string     `json:"writerGeneration"`
	InventoryVersion string     `json:"inventoryVersion"`
	Endpoints        []Endpoint `json:"endpoints"`
}

type ObservationClaim struct {
	RoundID        string   `json:"roundId"`
	RefreshIDs     []string `json:"refreshIds"`
	CurrentVersion string   `json:"currentVersion"`
}

type ClaimObservationRequest struct {
	PoolUID          string `json:"poolUid"`
	WriterGeneration string `json:"writerGeneration"`
	RequestID        string `json:"requestId"`
}

type WithdrawalRequest struct {
	RequestID           string   `json:"requestId"`
	ReleaseGroup        string   `json:"releaseGroup"`
	InstanceID          string   `json:"instanceId"`
	AdmissionGeneration string   `json:"admissionGeneration"`
	SessionGeneration   string   `json:"sessionGeneration,omitempty"`
	IngressCoverage     []string `json:"ingressCoverage,omitempty"`
	CoverageVersion     string   `json:"coverageVersion,omitempty"`
}

type Withdrawal struct {
	ID                   string `json:"id"`
	ReleaseGroup         string `json:"releaseGroup"`
	InstanceID           string `json:"instanceId"`
	State                string `json:"state"`
	IngressConfirmed     bool   `json:"ingressConfirmed"`
	DataPlaneDraining    bool   `json:"dataPlaneDraining"`
	InstanceDrained      bool   `json:"instanceDrained"`
	TerminationConfirmed bool   `json:"terminationConfirmed"`
	LosslessComplete     bool   `json:"losslessComplete,omitempty"`
	ForceCancelCount     int64  `json:"forceCancelCount,omitempty"`
	CoverageVersion      string `json:"coverageVersion,omitempty"`
	Evidence             string `json:"evidence,omitempty"`
}

type Confirmation struct {
	RequestID          string `json:"requestId"`
	Generation         string `json:"generation"`
	Evidence           string `json:"evidence"`
	IncompleteCoverage bool   `json:"incompleteCoverage,omitempty"`
}

type Status struct {
	ReleaseGroups []ReleaseGroupStatus `json:"releaseGroups"`
}

// GroupAdmission counts ready, admitted members and the subset with
// confirmed application of the current committed revision and digest.
type GroupAdmission struct {
	AdmittedMembers int `json:"admittedMembers"`
	AppliedMembers  int `json:"appliedMembers"`
}

type ReleaseGroupStatus struct {
	ReleaseGroup    string `json:"releaseGroup"`
	DesiredRevision string `json:"desiredRevision"`
	Converged       bool   `json:"converged"`
}

type Snapshot struct {
	Version   string          `json:"version"`
	Redacted  bool            `json:"redacted"`
	Resources json.RawMessage `json:"resources"`
}

type ExplainRequest struct {
	Namespace string `json:"namespace"`
	EntryID   string `json:"entryId"`
	Path      string `json:"path"`
	Model     string `json:"model,omitempty"`
}

type ExplainResponse struct {
	Revision string          `json:"revision"`
	Trace    json.RawMessage `json:"trace"`
}

// Error codes are transport-independent and map to the documented status.
const (
	ErrorUnauthorized          = "unauthorized"
	ErrorForbidden             = "forbidden"
	ErrorInvalidArgument       = "invalid_argument"
	ErrorConflict              = "conflict"
	ErrorPreconditionMismatch  = "precondition_mismatch"
	ErrorDependencyUnsatisfied = "dependency_unsatisfied"
	ErrorUnavailable           = "unavailable"
	ErrorNotFound              = "not_found"
)

type APIError struct {
	Code      string  `json:"code"`
	Message   string  `json:"message"`
	Status    int     `json:"status"`
	Issues    []Issue `json:"issues,omitempty"`
	RequestID string  `json:"requestId,omitempty"`
}

func (e *APIError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.Status, e.Message)
}

// IsCode reports whether err is an Admin API error with the stable code.
func IsCode(err error, code string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// ReleaseLookupClient extends v1 without changing existing Client implementations.
type ReleaseLookupClient interface {
	LookupRelease(ctx context.Context, releaseGroup, requestID string) (Release, error)
}

// InventoryClient is available only to the current exclusive writer.
type InventoryClient interface {
	GetReleaseInventory(ctx context.Context, releaseGroup string) (ReleaseInventory, error)
}

// Client is the generated-client boundary. A future generator may implement
// this interface without changing control-plane consumers.
type Client interface {
	PutCredential(ctx context.Context, namespace, name, ifMatch string, in CredentialWrite) (Credential, error)
	GetCredential(ctx context.Context, namespace, name string) (Credential, error)
	DeleteCredential(ctx context.Context, namespace, name, ifMatch string) error
	PutPluginVersion(ctx context.Context, namespace, name, version, ifMatch string, in PluginVersionSpec) (PluginVersion, error)
	GetPluginVersion(ctx context.Context, namespace, name, version string) (PluginVersion, error)
	DeletePluginVersion(ctx context.Context, namespace, name, version, ifMatch string) error
	PutEntry(ctx context.Context, namespace, id, ifMatch string, in EntrySpec) (Entry, error)
	GetEntry(ctx context.Context, namespace, id string) (Entry, error)
	DeleteEntry(ctx context.Context, namespace, id, ifMatch string) error
	PutRoute(ctx context.Context, namespace, entryID, key, ifMatch string, in ModelRouteSpec) (ModelRoute, error)
	GetRoute(ctx context.Context, namespace, entryID, key string) (ModelRoute, error)
	DeleteRoute(ctx context.Context, namespace, entryID, key, ifMatch string) error
	PutPool(ctx context.Context, namespace, name, ifMatch string, in BackendPoolSpec) (BackendPool, error)
	GetPool(ctx context.Context, namespace, name string) (BackendPool, error)
	DeletePool(ctx context.Context, namespace, name, ifMatch string) error
	PreviewRelease(ctx context.Context, in PreviewRequest) (PreviewResponse, error)
	CreateRelease(ctx context.Context, in ReleaseRequest) (Release, error)
	GetRelease(ctx context.Context, id string) (Release, error)
	CreateRevocation(ctx context.Context, in RevocationRequest) (Revocation, error)
	ListDiscoveryBindings(ctx context.Context, namespace, poolUID, poolName string) ([]DiscoveryBinding, error)
	SetDiscoveryWriter(ctx context.Context, namespace, bindingID string, in SetWriterRequest) (DiscoveryBinding, error)
	ReplaceEndpoints(ctx context.Context, namespace, bindingID string, in ReplaceEndpointsRequest) (EndpointInventory, error)
	ClaimObservation(ctx context.Context, namespace, bindingID string, in ClaimObservationRequest) (ObservationClaim, error)
	CreateWithdrawal(ctx context.Context, in WithdrawalRequest) (Withdrawal, error)
	GetWithdrawal(ctx context.Context, id string) (Withdrawal, error)
	ConfirmIngress(ctx context.Context, id string, in Confirmation) (Withdrawal, error)
	ConfirmTermination(ctx context.Context, id string, in Confirmation) (Withdrawal, error)
	GetStatus(ctx context.Context) (Status, error)
	GetSnapshot(ctx context.Context) (Snapshot, error)
	Explain(ctx context.Context, in ExplainRequest) (ExplainResponse, error)
}
