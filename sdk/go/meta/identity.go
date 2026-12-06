// Package meta holds shared identity and request metadata types used by plugins and the kernel.
package meta

// Subject is the trusted caller identity produced by Auth.
type Subject struct {
	// ID is the normalized subject identifier within AuthDomain.
	ID string `json:"id"`
	// AuthDomain scopes the subject (for example issuer + realm).
	AuthDomain string `json:"authDomain"`
}

// Attrs are trusted attributes written only by authorized Auth stages.
type Attrs map[string]string

// RequestMeta is the scheduling/auth view of a request. It never carries full vendor bodies.
type RequestMeta struct {
	OperationID    string           `json:"operationId"`
	RouteKey       string           `json:"routeKey"`
	ResponseMode   string           `json:"responseMode,omitempty"`
	RequiredCaps   []string         `json:"requiredCapabilities,omitempty"`
	EstimatedIn    *int64           `json:"estimatedInputTokens,omitempty"`
	ExplicitBudget map[string]int64 `json:"explicitBudget,omitempty"`
	// Extensions is local adapter metadata. It is not a trusted attribute
	// source or part of the external routing plugin wire contract.
	Extensions map[string]any `json:"extensions,omitempty"`
}
