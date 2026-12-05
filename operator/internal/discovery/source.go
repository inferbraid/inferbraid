// Package discovery coordinates Ready endpoint inventory and binding writers.
package discovery

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
)

// AddressMode distinguishes dialable replica addresses from aggregated proxies.
const (
	AddressModePerReplica      = "perReplica"
	AddressModeAggregatedProxy = "aggregatedProxy"
)

// SourceKind identifies how Ready endpoints are observed.
const (
	SourceKindStatic   = "static"
	SourceKindSelector = "selector"
	SourceKindService  = "service"
)

// Annotations used until CRD schema grows first-class k8sSelector/k8sService fields.
const (
	AnnotationSource      = "inferbraid.com/discovery-source"
	AnnotationNamespace   = "inferbraid.com/discovery-namespace"
	AnnotationSelector    = "inferbraid.com/discovery-selector"
	AnnotationService     = "inferbraid.com/discovery-service"
	AnnotationPortName    = "inferbraid.com/discovery-port-name"
	AnnotationPortNumber  = "inferbraid.com/discovery-port-number"
	AnnotationAddressMode = "inferbraid.com/discovery-address-mode"
	AnnotationPDGroupKey  = "inferbraid.com/discovery-pd-group-key"
	AnnotationPrefill     = "inferbraid.com/discovery-prefill-labels"
	AnnotationDecode      = "inferbraid.com/discovery-decode-labels"
)

// BindingKey is the immutable discovery partition addressed by Admin APIs.
type BindingKey struct {
	Namespace string
	PoolUID   string
	BindingID string
}

// Source is the Operator-local discovery definition for one binding.
// Old bindings that still have Admin references must keep their Source frozen;
// a newer selector must not refresh those bindings.
type Source struct {
	Kind        string
	Namespace   string
	Selector    map[string]string
	ServiceName string
	PortName    string
	PortNumber  int32
	Scheme      string
	AddressMode string
	PDGroupKey  string
	Prefill     map[string]string
	Decode      map[string]string
	// DefinitionRevision is the immutable revision pinned into Admin DiscoverySpec.
	DefinitionRevision string
}

// ObservedEndpoint is one Ready address imported from Kubernetes or static config.
type ObservedEndpoint struct {
	ID            string
	Generation    string
	Address       string
	Selectable    bool
	AddressMode   string
	Identity      string
	Capabilities  map[string]string
	ExclusionCode string
}

// ParsePoolSource resolves discovery settings from first-class DiscoverySpec
// fields first, falling back to legacy annotations or static endpoints.
func ParsePoolSource(
	namespace string,
	spec adminv1.BackendPoolSpec,
	annotations map[string]string,
) (Source, error) {
	if spec.Discovery != nil {
		if kind := spec.Discovery.EffectiveSource(); kind != "" {
			scheme := spec.Discovery.EffectiveScheme()
			if scheme != "http" && scheme != "https" {
				return Source{}, fmt.Errorf("unsupported discovery scheme %q", scheme)
			}
			addressMode := spec.Discovery.EffectiveAddressMode()
			switch addressMode {
			case AddressModePerReplica, AddressModeAggregatedProxy:
			default:
				return Source{}, fmt.Errorf("unsupported address mode %q", addressMode)
			}
			source := Source{
				Kind:               kind,
				Namespace:          namespace,
				PortName:           strings.TrimSpace(spec.Discovery.PortName),
				PortNumber:         spec.Discovery.Port,
				Scheme:             scheme,
				AddressMode:        addressMode,
				DefinitionRevision: spec.Discovery.EffectiveDefinitionRevision(),
				PDGroupKey:         annotations[AnnotationPDGroupKey],
			}
			switch kind {
			case SourceKindStatic:
				return source, nil
			case SourceKindSelector:
				if len(spec.Discovery.Selector) == 0 {
					return Source{}, fmt.Errorf("discovery selector is required")
				}
				if source.PortNumber <= 0 && source.PortName == "" {
					return Source{}, fmt.Errorf("discovery port or portName is required")
				}
				if source.PortNumber < 0 || source.PortNumber > 65535 {
					return Source{}, fmt.Errorf("discovery port must be between 1 and 65535")
				}
				source.Selector = cloneMap(spec.Discovery.Selector)
				var err error
				source.Prefill, err = parseLabelMap(annotations[AnnotationPrefill])
				if err != nil {
					return Source{}, err
				}
				source.Decode, err = parseLabelMap(annotations[AnnotationDecode])
				if err != nil {
					return Source{}, err
				}
				return source, nil
			case SourceKindService:
				source.ServiceName = strings.TrimSpace(spec.Discovery.ServiceName)
				if source.ServiceName == "" {
					return Source{}, fmt.Errorf("discovery service name is required")
				}
				return source, nil
			default:
				return Source{}, fmt.Errorf("unsupported discovery source %q", kind)
			}
		}
	}
	definitionRevision := ""
	if spec.Discovery != nil {
		definitionRevision = spec.Discovery.EffectiveDefinitionRevision()
	}
	return ParseSource(namespace, spec.StaticEndpoints, annotations, definitionRevision)
}

// ParseSource builds a discovery Source from BackendPool static endpoints and
// optional Operator annotations. Static endpoints map directly when present and
// no explicit non-static source annotation is set.
func ParseSource(namespace string, static []adminv1.Endpoint, annotations map[string]string, definitionRevision string) (Source, error) {
	kind := strings.TrimSpace(annotations[AnnotationSource])
	if kind == "" {
		if len(static) > 0 {
			kind = SourceKindStatic
		} else {
			return Source{}, fmt.Errorf("discovery source is not configured")
		}
	}
	source := Source{
		Kind:               kind,
		Namespace:          firstNonEmpty(annotations[AnnotationNamespace], namespace),
		AddressMode:        firstNonEmpty(annotations[AnnotationAddressMode], AddressModePerReplica),
		DefinitionRevision: definitionRevision,
		PDGroupKey:         annotations[AnnotationPDGroupKey],
	}
	switch source.AddressMode {
	case AddressModePerReplica, AddressModeAggregatedProxy:
	default:
		return Source{}, fmt.Errorf("unsupported address mode %q", source.AddressMode)
	}
	switch kind {
	case SourceKindStatic:
		return source, nil
	case SourceKindSelector:
		selector, err := parseLabelMap(annotations[AnnotationSelector])
		if err != nil {
			return Source{}, err
		}
		if len(selector) == 0 {
			return Source{}, fmt.Errorf("discovery selector is required")
		}
		source.Selector = selector
		source.Prefill, err = parseLabelMap(annotations[AnnotationPrefill])
		if err != nil {
			return Source{}, err
		}
		source.Decode, err = parseLabelMap(annotations[AnnotationDecode])
		if err != nil {
			return Source{}, err
		}
		return source, nil
	case SourceKindService:
		source.ServiceName = strings.TrimSpace(annotations[AnnotationService])
		if source.ServiceName == "" {
			return Source{}, fmt.Errorf("discovery service name is required")
		}
		source.PortName = strings.TrimSpace(annotations[AnnotationPortName])
		if port := strings.TrimSpace(annotations[AnnotationPortNumber]); port != "" {
			value, err := strconv.ParseInt(port, 10, 32)
			if err != nil {
				return Source{}, fmt.Errorf("parse discovery port number: %w", err)
			}
			source.PortNumber = int32(value)
		}
		return source, nil
	default:
		return Source{}, fmt.Errorf("unsupported discovery source %q", kind)
	}
}

// StaticEndpoints maps Admin static endpoint declarations into observed form.
func StaticEndpoints(endpoints []adminv1.Endpoint, addressMode string) []ObservedEndpoint {
	if addressMode == "" {
		addressMode = AddressModePerReplica
	}
	out := make([]ObservedEndpoint, 0, len(endpoints))
	for _, endpoint := range endpoints {
		out = append(out, ObservedEndpoint{
			ID:            endpoint.ID,
			Generation:    endpoint.Generation,
			Address:       endpoint.Address,
			Selectable:    endpoint.Selectable,
			AddressMode:   addressMode,
			Identity:      endpoint.ID,
			Capabilities:  cloneMap(endpoint.Capabilities),
			ExclusionCode: endpoint.ExclusionCode,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ToAdminEndpoints converts observed Ready endpoints into Admin inventory form.
func ToAdminEndpoints(endpoints []ObservedEndpoint) []adminv1.Endpoint {
	out := make([]adminv1.Endpoint, 0, len(endpoints))
	for _, endpoint := range endpoints {
		capabilities := cloneMap(endpoint.Capabilities)
		if capabilities == nil {
			capabilities = map[string]string{}
		}
		capabilities["inferbraid.com/addressMode"] = endpoint.AddressMode
		if endpoint.Identity != "" {
			capabilities["inferbraid.com/identity"] = endpoint.Identity
		}
		out = append(out, adminv1.Endpoint{
			ID:            endpoint.ID,
			Generation:    endpoint.Generation,
			Address:       endpoint.Address,
			Selectable:    endpoint.Selectable,
			ExclusionCode: endpoint.ExclusionCode,
			Capabilities:  capabilities,
		})
	}
	return out
}

func parseLabelMap(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, value, ok := strings.Cut(part, "=")
		if !ok || strings.TrimSpace(key) == "" {
			return nil, fmt.Errorf("invalid label pair %q", part)
		}
		out[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return out, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func cloneMap(input map[string]string) map[string]string {
	if input == nil {
		return nil
	}
	out := make(map[string]string, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}
