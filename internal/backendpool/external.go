// Package backendpool enforces backend topology shared by compilation and execution.
package backendpool

import (
	"fmt"
	"net/url"
	"strings"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const External = "external"

func ValidateExternalEndpointCount(count int) error {
	if count != 1 {
		return fmt.Errorf("external pools require exactly one static endpoint, got %d", count)
	}
	return nil
}

func ValidateExternalAddress(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || strings.Contains(address, "#") {
		return fmt.Errorf("external pools require an absolute HTTPS endpoint without credentials, query, or fragment")
	}
	return nil
}

// ExternalEndpoint validates the topology before returning its only endpoint.
// Selectability is mutable configuration and is checked by the caller.
func ExternalEndpoint(pool planv1.BackendPool) (planv1.StaticEndpoint, error) {
	if pool.DiscoveryBindingID != "" {
		return planv1.StaticEndpoint{}, fmt.Errorf("external pools cannot configure dynamic discovery")
	}
	if err := ValidateExternalEndpointCount(len(pool.StaticEndpoints)); err != nil {
		return planv1.StaticEndpoint{}, err
	}
	endpoint := pool.StaticEndpoints[0]
	if endpoint.ID == "" {
		return planv1.StaticEndpoint{}, fmt.Errorf("endpoint ID is required")
	}
	if err := ValidateExternalAddress(endpoint.Address); err != nil {
		return planv1.StaticEndpoint{}, err
	}
	return endpoint, nil
}

// ValidateExternalPlan also rejects L2 stages and discovery bindings left by
// old compilers, before a local data plane can activate the plan.
func ValidateExternalPlan(plan planv1.Plan) error {
	type poolScope struct{ namespace, scope string }
	externalScopes := make(map[poolScope]string)
	externalUIDs := make(map[string]string)
	for _, pool := range plan.Pools {
		if pool.Kind != External {
			continue
		}
		ns := pool.PoolNamespace()
		if _, err := ExternalEndpoint(pool); err != nil {
			return fmt.Errorf("external pool %s/%s: %w", ns, pool.ID, err)
		}
		scope := "pool/" + pool.ID
		externalScopes[poolScope{ns, scope}] = pool.ID
		if ns != "default" {
			externalScopes[poolScope{ns, ns + "/" + scope}] = pool.ID
		}
		if pool.UID != "" {
			externalUIDs[pool.UID] = ns + "/" + pool.ID
		}
	}
	for _, binding := range plan.DiscoveryBindings {
		if pool, ok := externalUIDs[binding.PoolUID]; ok {
			return fmt.Errorf("external pool %s cannot configure dynamic discovery", pool)
		}
	}
	for _, stage := range plan.Stages {
		ns := stage.StageNamespace()
		if pool, ok := externalScopes[poolScope{ns, stage.Scope}]; ok && stage.Category == string(plugin.CategoryL2) {
			return fmt.Errorf("external pool %s/%s cannot configure L2 stages", ns, pool)
		}
	}
	return nil
}
