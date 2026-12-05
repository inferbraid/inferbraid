package plugin

// Category identifies one of the nine plugin classes.
type Category string

const (
	CategoryProtocol         Category = "protocol"
	CategoryAuth             Category = "auth"
	CategoryL1               Category = "l1"
	CategoryL2               Category = "l2"
	CategoryTransform        Category = "transform"
	CategoryObserver         Category = "observer"
	CategoryMetricsCollector Category = "metrics_collector"
	CategoryStore            Category = "store"
	CategoryUpstreamExecutor Category = "upstream_executor"
)

// Runtime identifies a plugin carrier.
type Runtime string

const (
	RuntimeBuiltin Runtime = "builtin"
	RuntimeWASM    Runtime = "wasm"
	RuntimeGRPC    Runtime = "grpc"
	RuntimeCEL     Runtime = "cel"
)

const (
	// WASMHostABIVersion fixes the single-i32-return ABI described by K-01.
	WASMHostABIVersion = "inferbraid.wasm.v1"
	// CELEnvironmentVersion fixes visible names, functions, types, and costs.
	CELEnvironmentVersion = "inferbraid.cel.v1"
)

// Stage names shared across carriers.
const (
	StageIdentify       = "Identify"
	StageDecode         = "Decode"
	StageEncode         = "Encode"
	StageEncodeUpstream = "EncodeUpstream"
	StageDecodeUpstream = "DecodeUpstream"
	StageAuthenticate   = "Authenticate"
	StageVerify         = "Verify"
	StageEnrich         = "Enrich"
	StageRequestAdmit   = "RequestAdmit"
	StageMatch          = "Match"
	StageFilter         = "Filter"
	StageSelect         = "Select"
	StageAdmit          = "Admit"
	StageFailover       = "Failover"
	StageScore          = "Score"
	StagePick           = "Pick"
	StagePostSchedule   = "PostSchedule"
	StagePreRoute       = "PreRoute"
	StageUpstream       = "Upstream"
	StageResponse       = "Response"
	StageCollectSignals = "CollectSignals"
	StageConsumeEvents  = "ConsumeEvents"
	StageExecute        = "Execute"
	StageRenewLease     = "RenewLease"
	StageReleaseLease   = "ReleaseLease"
	StageOnFinish       = "OnFinish"
)

// Manifest declares an immutable PluginVersion artifact.
type Manifest struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	ImplementationID     string            `json:"implementationId,omitempty"`
	Category             Category          `json:"category"`
	Runtime              Runtime           `json:"runtime"`
	Stages               []string          `json:"stages"`
	Capabilities         []string          `json:"capabilities,omitempty"`
	RequiredCapabilities []string          `json:"requiredCapabilities,omitempty"`
	OptionalCapabilities []string          `json:"optionalCapabilities,omitempty"`
	ContractVersion      string            `json:"contractVersion,omitempty"`
	CarrierVersion       string            `json:"carrierVersion,omitempty"`
	ConfigSchema         string            `json:"configSchema,omitempty"`
	Permissions          []string          `json:"permissions,omitempty"`
	SupportsShadow       bool              `json:"supportsShadow,omitempty"`
	SupportsExplain      bool              `json:"supportsExplain,omitempty"`
	Labels               map[string]string `json:"labels,omitempty"`
}

// Key returns the immutable name@version identity.
func (m Manifest) Key() string {
	return m.Name + "@" + m.Version
}

// CapabilitySet is the host capability registry used during preparation.
type CapabilitySet map[string]string

// CheckCapabilities rejects unknown or mismatched required capabilities and
// returns unsupported optional capabilities for observability.
func (m Manifest) CheckCapabilities(host CapabilitySet) (unsupportedOptional []string, err error) {
	for _, required := range m.RequiredCapabilities {
		if _, ok := host[required]; !ok {
			return nil, &CapabilityError{Name: required, Required: true}
		}
	}
	for _, optional := range m.OptionalCapabilities {
		if _, ok := host[optional]; !ok {
			unsupportedOptional = append(unsupportedOptional, optional)
		}
	}
	return unsupportedOptional, nil
}

// CapabilityError reports a capability that cannot be satisfied.
type CapabilityError struct {
	Name     string
	Required bool
}

func (e *CapabilityError) Error() string {
	if e.Required {
		return "unknown required capability: " + e.Name
	}
	return "unknown optional capability: " + e.Name
}

// CarrierSupportsStage reports the frozen per-carrier applicability matrix.
// Only combinations with a real host call site and carrier signature appear
// here. Auth Verify/Enrich and WASM L1 Filter are intentionally closed until
// their request-path wiring is verified.
func CarrierSupportsStage(runtime Runtime, category Category, stage string) bool {
	if category == CategoryAuth && (stage == StageVerify || stage == StageEnrich) {
		return false
	}
	switch runtime {
	case RuntimeBuiltin:
		return true
	case RuntimeGRPC:
		return category == CategoryAuth || category == CategoryL1 ||
			category == CategoryL2 || category == CategoryTransform ||
			category == CategoryObserver || category == CategoryMetricsCollector
	case RuntimeWASM:
		if category == CategoryL1 {
			return stage == StageMatch || stage == StageSelect || stage == StageFailover
		}
		if category == CategoryL2 {
			return stage == StageFilter || stage == StageScore || stage == StagePick
		}
		return category == CategoryTransform
	case RuntimeCEL:
		return (category == CategoryL1 && (stage == StageMatch || stage == StageFilter)) ||
			(category == CategoryL2 && (stage == StageFilter || stage == StageScore))
	default:
		return false
	}
}
