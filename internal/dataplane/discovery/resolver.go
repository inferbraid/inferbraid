package discovery

import (
	"maps"
	"net/url"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

// ViewResolver adapts a local discovery View to the request pipeline's
// endpoint-resolution and pre-send revalidation hooks.
type ViewResolver struct {
	View *View
	Mode ExpiryMode
}

// EndpointsForPool projects the currently authorized dynamic endpoints for a
// pool binding. Any missing, expired, or empty view fails closed.
func (r ViewResolver) EndpointsForPool(
	releaseGroup string,
	pool planv1.BackendPool,
) ([]planv1.StaticEndpoint, error) {
	if r.View == nil || pool.UID == "" || pool.DiscoveryBindingID == "" {
		return nil, ErrUnknown
	}
	scope := syncv1.StreamScope{
		Kind:         syncv1.StreamEndpoints,
		ReleaseGroup: releaseGroup,
		PoolUID:      pool.UID,
		BindingID:    pool.DiscoveryBindingID,
	}
	attempt, err := r.View.ForNewAttempt(scope, r.Mode, nil)
	if err != nil {
		return nil, err
	}
	out := make([]planv1.StaticEndpoint, 0, len(attempt.Endpoints))
	for _, endpoint := range attempt.Endpoints {
		if !validDiscoveredAddress(pool.Kind, endpoint.Address) {
			continue
		}
		out = append(out, planv1.StaticEndpoint{
			ID:           endpoint.ID,
			Generation:   endpoint.Generation,
			Address:      endpoint.Address,
			Selectable:   true,
			Capabilities: maps.Clone(endpoint.Attrs),
		})
	}
	if len(out) == 0 {
		return nil, ErrNoEligibleTarget
	}
	return out, nil
}

// RecheckPoolEndpoint confirms at send time that the chosen endpoint identity,
// generation, and address still belong to the current fresh discovery view.
func (r ViewResolver) RecheckPoolEndpoint(
	releaseGroup string,
	pool planv1.BackendPool,
	endpointID, generation, address string,
) bool {
	endpoints, err := r.EndpointsForPool(releaseGroup, pool)
	if err != nil {
		return false
	}
	for _, endpoint := range endpoints {
		if endpoint.ID == endpointID &&
			endpoint.Generation == generation &&
			endpoint.Address == address &&
			endpoint.Selectable {
			return true
		}
	}
	return false
}

func validDiscoveredAddress(poolKind, raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	if poolKind == "external" {
		return parsed.Scheme == "https"
	}
	return parsed.Scheme == "http" || parsed.Scheme == "https"
}
