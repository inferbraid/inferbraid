package gatewayapi

// Declared API versions. These are the only GVKs this package will translate.
const (
	GatewayAPIGroup   = "gateway.networking.k8s.io"
	GatewayAPIVersion = "v1"

	InferenceExtensionGroup   = "inference.networking.x-k8s.io"
	InferenceExtensionVersion = "v1alpha2"

	KindGateway       = "Gateway"
	KindHTTPRoute     = "HTTPRoute"
	KindInferencePool = "InferencePool"
)

// Support status for a field or scenario.
const (
	SupportSupported   = "supported"
	SupportUnsupported = "unsupported"
	SupportIgnored     = "ignored" // optional, no behavioral effect when absent/empty
)

// FieldSupport documents one field path under a GVK.
type FieldSupport struct {
	Path     string
	Status   string
	MapsTo   string // Admin logical target, empty when unsupported/ignored
	Notes    string
	Required bool // when true and Status != supported, blocks Programmed
}

// ScenarioSupport documents an end-to-end translation scenario that may be
// marked Programmed when every required field is supported.
type ScenarioSupport struct {
	ID           string
	Description  string
	Programmable bool
	Notes        string
}

// SupportMatrix is the authoritative compatibility declaration for O-03.
// Keep tests aligned with this table; do not claim fields not listed here.
func SupportMatrix() (fields []FieldSupport, scenarios []ScenarioSupport) {
	fields = []FieldSupport{
		// Gateway
		{Path: "Gateway.metadata.name", Status: SupportSupported, MapsTo: "Entry.meta.name", Required: true},
		{Path: "Gateway.metadata.namespace", Status: SupportSupported, MapsTo: "Entry.meta.namespace", Required: true},
		{Path: "Gateway.spec.listeners[].name", Status: SupportSupported, MapsTo: "Entry.spec.listener", Required: true},
		{Path: "Gateway.spec.listeners[].port", Status: SupportSupported, MapsTo: "Entry.spec.listener (identity only)", Required: true},
		{Path: "Gateway.spec.listeners[].protocol", Status: SupportSupported, MapsTo: "Entry.spec (HTTP only)", Required: true},
		{Path: "Gateway.spec.listeners[].hostname", Status: SupportSupported, MapsTo: "Entry.spec.host", Required: false},
		{Path: "Gateway.spec.listeners[].tls", Status: SupportUnsupported, Required: true, Notes: "TLS termination is not translated"},
		{Path: "Gateway.spec.addresses", Status: SupportUnsupported, Required: true, Notes: "static addresses are not translated"},

		// HTTPRoute
		{Path: "HTTPRoute.metadata.name", Status: SupportSupported, MapsTo: "ModelRoute.meta.name / Entry linkage", Required: true},
		{Path: "HTTPRoute.metadata.namespace", Status: SupportSupported, MapsTo: "ModelRoute.meta.namespace", Required: true},
		{Path: "HTTPRoute.spec.parentRefs[]", Status: SupportSupported, MapsTo: "Entry (Gateway name)", Required: true},
		{Path: "HTTPRoute.spec.hostnames[]", Status: SupportSupported, MapsTo: "Entry.spec.host (single hostname)", Required: false},
		{Path: "HTTPRoute.spec.rules[].matches[].path.type=PathPrefix", Status: SupportSupported, MapsTo: "Entry.spec.pathPrefix", Required: true},
		{Path: "HTTPRoute.spec.rules[].matches[].path.type=Exact", Status: SupportUnsupported, Required: true, Notes: "Exact path match is not translated"},
		{Path: "HTTPRoute.spec.rules[].matches[].headers", Status: SupportUnsupported, Required: true, Notes: "header matches are not translated"},
		{Path: "HTTPRoute.spec.rules[].matches[].queryParams", Status: SupportUnsupported, Required: true, Notes: "query matches are not translated"},
		{Path: "HTTPRoute.spec.rules[].filters", Status: SupportUnsupported, Required: true, Notes: "HTTPRoute filters are not translated"},
		{Path: "HTTPRoute.spec.rules[].backendRefs[] to InferencePool", Status: SupportSupported, MapsTo: "ModelRoute.spec.targets[].pool", Required: true},
		{Path: "HTTPRoute.spec.rules[].backendRefs[] to Service", Status: SupportUnsupported, Required: true, Notes: "Service backends are not InferBraid pools"},
		{Path: "HTTPRoute.spec.rules[].backendRefs[].weight", Status: SupportSupported, MapsTo: "ModelRoute.spec.targets[].weight", Required: false},

		// InferencePool
		{Path: "InferencePool.metadata.name", Status: SupportSupported, MapsTo: "BackendPool.meta.name", Required: true},
		{Path: "InferencePool.metadata.namespace", Status: SupportSupported, MapsTo: "BackendPool.meta.namespace", Required: true},
		{Path: "InferencePool.spec.selector", Status: SupportSupported, MapsTo: "BackendPool.spec.discovery (label selector)", Required: true},
		{Path: "InferencePool.spec.targetPortNumber", Status: SupportSupported, MapsTo: "BackendPool discovery port annotation", Required: true},
		{Path: "InferencePool.spec.extensionRef", Status: SupportUnsupported, Required: true, Notes: "EPP extensionRef is recognized but never programmed; EPP is a dataplane capability, not an Operator promise"},
	}

	scenarios = []ScenarioSupport{
		{
			ID:           "gateway-httproute-inferencepool-no-epp",
			Description:  "HTTP Gateway + HTTPRoute PathPrefix + InferencePool selector (no extensionRef)",
			Programmable: true,
			Notes:        "Maps to Entry + ModelRoute + BackendPool; local L2 remains the dataplane default",
		},
		{
			ID:           "inferencepool-with-extension-ref",
			Description:  "InferencePool that declares extensionRef (EPP)",
			Programmable: false,
			Notes:        "Operator must not mark Programmed; dataplane EPP is owned by internal/dataplane/epp",
		},
		{
			ID:           "httproute-with-filters",
			Description:  "HTTPRoute that declares filters",
			Programmable: false,
			Notes:        "Required filters are rejected with UnsupportedField",
		},
		{
			ID:           "gateway-with-tls-listener",
			Description:  "Gateway listener with TLS",
			Programmable: false,
			Notes:        "TLS listeners are rejected with UnsupportedField",
		},
	}
	return fields, scenarios
}
