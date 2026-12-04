package gatewayapi

// ObjectMeta is the Kubernetes metadata subset used by translation.
type ObjectMeta struct {
	Name       string
	Namespace  string
	UID        string
	Generation int64
}

// Gateway is the supported Gateway API Gateway subset.
type Gateway struct {
	Meta      ObjectMeta
	Listeners []Listener
}

// Listener is one Gateway listener.
type Listener struct {
	Name     string
	Port     int32
	Protocol string // only "HTTP" is programmable
	Hostname string
	TLS      *ListenerTLS
}

// ListenerTLS marks a TLS-terminated listener (unsupported for Programmed).
type ListenerTLS struct {
	Mode string
}

// HTTPRoute is the supported Gateway API HTTPRoute subset.
type HTTPRoute struct {
	Meta       ObjectMeta
	ParentRefs []ParentRef
	Hostnames  []string
	Rules      []HTTPRouteRule
}

// ParentRef points at a Gateway.
type ParentRef struct {
	Group string
	Kind  string
	Name  string
}

// HTTPRouteRule is one routing rule.
type HTTPRouteRule struct {
	Matches     []HTTPRouteMatch
	Filters     []HTTPRouteFilter
	BackendRefs []HTTPBackendRef
}

// HTTPRouteMatch is a path/header/query match.
type HTTPRouteMatch struct {
	Path        *HTTPPathMatch
	Headers     []HTTPHeaderMatch
	QueryParams []HTTPQueryParamMatch
}

// HTTPPathMatch is a path match.
type HTTPPathMatch struct {
	Type  string // PathPrefix | Exact
	Value string
}

// HTTPHeaderMatch is an unsupported header match marker.
type HTTPHeaderMatch struct {
	Name  string
	Value string
}

// HTTPQueryParamMatch is an unsupported query match marker.
type HTTPQueryParamMatch struct {
	Name  string
	Value string
}

// HTTPRouteFilter marks an unsupported filter.
type HTTPRouteFilter struct {
	Type string
}

// HTTPBackendRef points at a backend (InferencePool or other).
type HTTPBackendRef struct {
	Group  string
	Kind   string
	Name   string
	Weight int32
}

// InferencePool is the supported Inference Extension pool subset.
type InferencePool struct {
	Meta             ObjectMeta
	Selector         map[string]string
	TargetPortNumber int32
	ExtensionRef     *ExtensionRef
}

// ExtensionRef points at an EPP / extension service.
// Presence always blocks Programmed in this package.
type ExtensionRef struct {
	Group string
	Kind  string
	Name  string
}

// Bundle is a coherent set of Gateway API objects to translate together.
type Bundle struct {
	Gateway        *Gateway
	HTTPRoute      *HTTPRoute
	InferencePools []InferencePool
}

// IssueCode is a stable machine-readable translation/status reason.
type IssueCode string

const (
	IssueUnsupportedField   IssueCode = "UnsupportedField"
	IssueMissingField       IssueCode = "MissingField"
	IssueInvalidValue       IssueCode = "InvalidValue"
	IssueUnresolvedRef      IssueCode = "UnresolvedRef"
	IssueEPPNotProgrammable IssueCode = "EPPExtensionRefNotProgrammable"
)

// Issue records one translation or programming problem.
type Issue struct {
	Code      IssueCode
	FieldPath string
	Message   string
}

// LogicalResources are Admin DTOs produced by a successful structural map.
// Presence of resources does not imply Programmed.
type LogicalResources struct {
	Entry        *EntrySpec
	ModelRoute   *ModelRouteSpec
	BackendPools []BackendPoolSpec
}

// EntrySpec is the Admin Entry projection (logical, not the wire DTO).
type EntrySpec struct {
	Namespace    string
	Name         string
	UID          string
	Generation   int64
	ReleaseGroup string
	Listener     string
	Host         string
	PathPrefix   string
	MatchMode    string
}

// ModelRouteSpec is the Admin ModelRoute projection.
type ModelRouteSpec struct {
	Namespace   string
	Name        string
	UID         string
	Generation  int64
	EntryName   string
	RouteKey    string
	Model       string
	OperationID string
	Targets     []RouteTarget
}

// RouteTarget is one weighted pool target.
type RouteTarget struct {
	Pool   string
	Weight int32
}

// BackendPoolSpec is the Admin BackendPool projection.
type BackendPoolSpec struct {
	Namespace        string
	Name             string
	UID              string
	Generation       int64
	Kind             string
	Selector         map[string]string
	TargetPortNumber int32
	// EPPExtensionName is recorded only when extensionRef was present. It is
	// informational: this package never marks such a pool Programmed.
	EPPExtensionName string
}

// Translation is the full result of Translate.
type Translation struct {
	Resources  LogicalResources
	Issues     []Issue
	ScenarioID string
	// Accepted means the bundle was structurally understood enough to emit
	// resources or precise issues. It is not Programmed.
	Accepted bool
}
